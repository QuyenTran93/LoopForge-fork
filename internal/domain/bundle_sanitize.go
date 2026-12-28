package domain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// BundleSecretPlaceholder is the value written in place of a literal MCP
// header/environment credential.
func BundleSecretPlaceholder(ref string) string { return "${bundle-secret:" + ref + "}" }

var bundleSecretPlaceholder = regexp.MustCompile(`\$\{bundle-secret:[A-Za-z0-9_.\-]+\}`)

// bundleSecretRefSafe matches a ref the placeholder pattern accepts.
var bundleSecretRefSafe = regexp.MustCompile(`^[A-Za-z0-9_.\-]+$`)

// bundleSecretRefMaxBytes keeps a generated ref well under the import's
// BundleImportMaxIDBytes.
const bundleSecretRefMaxBytes = 160

// BundleSecretRefFor builds the ref of the secret that replaces the value of
// an MCP header or environment entry: <bundle id>.<field>.<name>. When that
// has a character the placeholder pattern does not accept (a non-ASCII MCP
// ID, an environment name such as A+B) or is too long, each such character
// becomes '-' and a hash of the full ref is appended, so the placeholder is
// always resolvable on import and two entries never share a ref. The
// manifest keeps the real asset ID, field and name.
func BundleSecretRefFor(bundleID, field, name string) string {
	raw := bundleID + "." + field + "." + name
	if len(raw) <= bundleSecretRefMaxBytes && bundleSecretRefSafe.MatchString(raw) {
		return raw
	}
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r < utf8.RuneSelf && bundleSecretRefSafe.MatchString(string(r)):
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	safe := b.String()
	if len(safe) > bundleSecretRefMaxBytes-17 {
		safe = safe[:bundleSecretRefMaxBytes-17]
	}
	sum := sha256.Sum256([]byte(raw))
	return safe + "-" + hex.EncodeToString(sum[:8])
}

// BundleSandboxSecretRefFor builds the ref of the secret that replaces a
// sandbox environment value: sandbox.<bundle id>.environment.<name>. The
// "sandbox." prefix keeps it apart from the refs of MCP servers
// (BundleSecretRefFor), whose bundle IDs are MCP keys without dots, so a
// sandbox and an MCP server sharing an ID and variable name never share a ref.
func BundleSandboxSecretRefFor(bundleID, name string) string {
	return BundleSecretRefFor("sandbox."+bundleID, "environment", name)
}

// SanitizeWorkflowForBundle returns a copy of a LOOP without project, owner,
// sharing, runtime and per-instance fields, plus the requirements for the
// parts that were removed but are needed to run it.
func SanitizeWorkflowForBundle(v WorkflowDefinition) (WorkflowDefinition, []BundleRequirement) {
	return sanitizeWorkflowForBundle(v, nil)
}

// sanitizeWorkflowForBundle is SanitizeWorkflowForBundle that keeps a fixed
// sandbox reference when sandboxInBundle reports the sandbox travels in the
// same bundle (plan D4): the LOOP then points at the bundled sandbox and no
// sandbox requirement is listed.
func sanitizeWorkflowForBundle(v WorkflowDefinition, sandboxInBundle func(string) bool) (WorkflowDefinition, []BundleRequirement) {
	wf := cloneBundleValue(v)
	req := func(kind, detail string) BundleRequirement {
		return BundleRequirement{Kind: kind, AssetType: BundleAssetWorkflow, AssetID: wf.ID, Detail: detail}
	}
	var reqs []BundleRequirement
	bundledSandbox := ""
	if id := strings.TrimSpace(wf.SandboxProfileID); id != "" && !wf.AutoSelectSandbox && sandboxInBundle != nil && sandboxInBundle(id) {
		bundledSandbox = id
	}
	switch {
	case bundledSandbox != "":
	case strings.TrimSpace(wf.SandboxProfileID) != "":
		reqs = append(reqs, req(BundleRequirementSandbox, "source sandbox profile: "+strings.TrimSpace(wf.SandboxProfileID)))
	case wf.AutoSelectSandbox:
		reqs = append(reqs, req(BundleRequirementSandbox, "autoSelectSandbox"))
	}
	if n := len(wf.ProjectCredentialIDs); n > 0 {
		reqs = append(reqs, req(BundleRequirementProjectCredential, fmt.Sprintf("%d project credential(s) bound in the source project", n)))
	}
	if len(wf.Notifications) > 0 {
		reqs = append(reqs, req(BundleRequirementNotifications, "LOOP completion notifications"))
	}
	wf.GroupSOPHandoff, wf.GroupCompletion, wf.GroupMembers = nil, nil, nil
	wf.SOPCheckpoint, wf.GroupHistory, wf.GroupPlan = nil, nil, nil
	wf.CollaborationMode, wf.TaskTitle, wf.Notifications = "", "", nil
	wf.Revision, wf.PublishedRevision = 0, 0
	wf.ProjectID, wf.Shared, wf.Sharing, wf.Owner = "", false, nil, ""
	wf.SandboxProfileID, wf.ProjectCredentialIDs = bundledSandbox, nil
	if bundledSandbox != "" {
		wf.AutoSelectSandbox = false
	}
	wf.Generic = false
	wf.SandboxSnapshot, wf.ExecutorDefaults, wf.RoutingRoleFingerprints = nil, nil, nil
	wf.CreatedAt, wf.UpdatedAt = time.Time{}, time.Time{}
	for i := range wf.Nodes {
		node := &wf.Nodes[i]
		label := node.ID
		if id := strings.TrimSpace(node.ExecutorID); id != "" {
			reqs = append(reqs, req(BundleRequirementExecutor, "node "+label+": executor "+id))
		}
		if len(node.CredentialEnv) > 0 {
			names := make([]string, 0, len(node.CredentialEnv))
			for env, kind := range node.CredentialEnv {
				names = append(names, env+"="+kind)
			}
			sort.Strings(names)
			reqs = append(reqs, req(BundleRequirementCredentialEnv, "node "+label+": "+strings.Join(names, ", ")))
		}
		if node.Approvers != nil && len(node.Approvers.UserIDs) > 0 {
			reqs = append(reqs, req(BundleRequirementApprovers, fmt.Sprintf("node %s: %d designated approver(s) removed", label, len(node.Approvers.UserIDs))))
			node.Approvers.UserIDs = nil
			node.Approvers = NormalizeNodeApprovers(node.Approvers)
		}
		if len(node.KnowledgeRefs) > 0 {
			reqs = append(reqs, req(BundleRequirementKnowledge, fmt.Sprintf("node %s: %d knowledge reference(s) removed", label, len(node.KnowledgeRefs))))
		}
		if len(node.Notifications) > 0 {
			reqs = append(reqs, req(BundleRequirementNotifications, "node "+label+": notifications removed"))
		}
		node.KnowledgeRefs, node.Notifications = nil, nil
		node.ExecutionRunnerID = ""
		node.RequestedBy, node.RequestID, node.ClaimedFiles, node.PlanItemID = "", "", nil, ""
	}
	return wf, reqs
}

// SanitizeAgentForBundle returns a copy of a role without project, sharing
// and machine binding. MCP references are rewritten to bundle MCP IDs.
func SanitizeAgentForBundle(v AgentDefinition, mcpAliases map[string]string) (AgentDefinition, []BundleRequirement) {
	agent := cloneBundleValue(v)
	var reqs []BundleRequirement
	if id := strings.TrimSpace(agent.ExecutorID); id != "" {
		reqs = append(reqs, BundleRequirement{Kind: BundleRequirementExecutor, AssetType: BundleAssetAgent, AssetID: agent.ID, Detail: "executor " + id})
	}
	agent.ProjectID, agent.Shared, agent.ExecutionRunnerID = "", false, ""
	agent.UpdatedAt = time.Time{}
	if len(agent.MCPServers) > 0 {
		out := make([]string, 0, len(agent.MCPServers))
		seen := map[string]bool{}
		for _, raw := range agent.MCPServers {
			ref := strings.TrimSpace(raw)
			if alias, ok := mcpAliases[ref]; ok {
				ref = alias
			}
			if ref == "" || seen[ref] {
				continue
			}
			seen[ref] = true
			out = append(out, ref)
		}
		agent.MCPServers = out
	}
	return agent, reqs
}

// SanitizeRuleForBundle drops project and sharing and keeps only the global
// LOOP bindings to LOOPs inside the bundle.
func SanitizeRuleForBundle(v RuleDefinition, workflowInBundle func(string) bool) RuleDefinition {
	rule := cloneBundleValue(v)
	rule.ProjectID, rule.Shared, rule.UpdatedAt = "", false, time.Time{}
	var ids []string
	for _, id := range rule.WorkflowIDs {
		if workflowInBundle != nil && workflowInBundle(id) {
			ids = append(ids, id)
		}
	}
	rule.WorkflowIDs = ids
	return rule
}

// SanitizeSkillForBundle drops project, sharing and timestamps. File
// contents travel in Bundle.Files.
func SanitizeSkillForBundle(v SkillDefinition) SkillDefinition {
	skill := cloneBundleValue(v)
	skill.ProjectID, skill.Shared, skill.UpdatedAt = "", false, time.Time{}
	for i := range skill.FileRefs {
		skill.FileRefs[i].UpdatedAt = time.Time{}
	}
	return skill
}

// SanitizeMCPForBundle returns a copy of an MCP server keyed by its bundle ID,
// without project/owner/scope. Literal header and environment values become
// ${bundle-secret:<ref>} placeholders (BundleSecretRefFor) listed as secrets;
// ${secret:NAME} platform references stay as they are.
func SanitizeMCPForBundle(v MCPServerDefinition) (MCPServerDefinition, []BundleSecretRef, []BundleRequirement) {
	server := cloneBundleValue(v)
	server.Key = MCPServerKey(v)
	server.ID = BundleMCPID(v)
	server.ProjectID, server.Scope, server.OwnerUserID = "", "", 0
	server.AssetID, server.ProbedTools = "", nil
	server.UpdatedAt = time.Time{}
	for i := range server.FileRefs {
		server.FileRefs[i].UpdatedAt = time.Time{}
	}
	var secrets []BundleSecretRef
	replace := func(field string, values map[string]string) {
		names := make([]string, 0, len(values))
		for name := range values {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			value := values[name]
			if strings.TrimSpace(value) == "" || mcpSecretReference.MatchString(value) {
				continue
			}
			ref := BundleSecretRefFor(server.ID, field, name)
			hint := ""
			if strings.HasPrefix(value, "Bearer ") {
				hint = "Bearer token"
			}
			values[name] = BundleSecretPlaceholder(ref)
			secrets = append(secrets, BundleSecretRef{Ref: ref, AssetType: BundleAssetMCP, AssetID: server.ID, Field: field, Name: name, Hint: hint})
		}
	}
	replace("headers", server.Headers)
	replace("environment", server.Environment)
	var reqs []BundleRequirement
	if auth := strings.TrimSpace(server.AuthType); auth != "" {
		detail := "authType " + auth
		if kind := strings.TrimSpace(server.CredentialKind); kind != "" {
			detail += ", credentialKind " + kind
		}
		reqs = append(reqs, BundleRequirement{Kind: BundleRequirementMCPCredential, AssetType: BundleAssetMCP, AssetID: server.ID, Detail: detail})
	}
	return server, secrets, reqs
}

// bundleSandboxSecretReference matches a sandbox environment value that is a
// ${secret:NAME} platform reference; it is not a literal secret and stays.
var bundleSandboxSecretReference = regexp.MustCompile(`^\$\{secret:[A-Za-z0-9_]+\}$`)

// SanitizeSandboxForBundle returns a copy of a sandbox profile without
// project, sharing and runner-spec fields. A docker sandbox keeps its
// Dockerfile and build-context files (inline strings, scanned for secrets by
// BuildBundle); a native one carries no Dockerfile. Every non-empty
// environment value becomes a ${bundle-secret:<ref>} placeholder listed as a
// secret (field "environment"), whether or not it looks like a credential:
// the bundle never carries a real environment value. ${secret:NAME} platform
// references stay. Privileged mode and resource limits are listed as sandbox
// requirements, since the target runner has to support them.
func SanitizeSandboxForBundle(v SandboxProfile) (SandboxProfile, []BundleSecretRef, []BundleRequirement) {
	profile := cloneBundleValue(v)
	profile.ID = strings.TrimSpace(profile.ID)
	profile.Driver = strings.TrimSpace(profile.Driver)
	profile.ProjectID, profile.Shared, profile.DockerfileID = "", false, ""
	if profile.Driver != SandboxDriverDocker {
		profile.Dockerfile = nil
	}
	var secrets []BundleSecretRef
	names := make([]string, 0, len(profile.Environment))
	for name := range profile.Environment {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		value := profile.Environment[name]
		if value == "" || bundleSandboxSecretReference.MatchString(value) {
			continue
		}
		ref := BundleSandboxSecretRefFor(profile.ID, name)
		profile.Environment[name] = BundleSecretPlaceholder(ref)
		secrets = append(secrets, BundleSecretRef{Ref: ref, AssetType: BundleAssetSandbox, AssetID: profile.ID, Field: "environment", Name: name})
	}
	return profile, secrets, bundleSandboxRequirements(profile)
}

// bundleSandboxRequirements lists what a sandbox needs from the target
// runner: privileged mode and resource limits.
func bundleSandboxRequirements(profile SandboxProfile) []BundleRequirement {
	var reqs []BundleRequirement
	req := func(detail string) {
		reqs = append(reqs, BundleRequirement{Kind: BundleRequirementSandbox, AssetType: BundleAssetSandbox, AssetID: profile.ID, Detail: detail})
	}
	if profile.Privileged {
		req("privileged Docker sandbox: the target runner must allow privileged sandboxes")
	}
	if profile.HasResourceLimits() {
		req(fmt.Sprintf("Docker resource limits (cpuMillicores %d, memoryMiB %d, storageMiB %d): the target runner must support sandbox limits",
			profile.CPUMillicores, profile.MemoryMiB, profile.StorageMiB))
	}
	return reqs
}

// BundleSecretFinding locates a literal secret found in free text.
type BundleSecretFinding struct {
	AssetType string `json:"assetType"`
	AssetID   string `json:"assetId"`
	Field     string `json:"field"`
	Line      int    `json:"line,omitempty"`
	Kind      string `json:"kind"`
}

type bundleSecretPattern struct {
	kind string
	re   *regexp.Regexp
}

var bundleSecretPatterns = []bundleSecretPattern{
	{"private-key", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)},
	{"github-token", regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})`)},
	{"gitlab-token", regexp.MustCompile(`\bglpat-[A-Za-z0-9_\-]{20,}`)},
	{"api-key", regexp.MustCompile(`\bsk-(?:ant-)?[A-Za-z0-9_\-]{20,}`)},
	{"aws-access-key", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)},
	{"slack-token", regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9\-]{10,}`)},
	{"bearer-token", regexp.MustCompile(`\bBearer\s+[A-Za-z0-9\-._~+/]{20,}=*`)},
	// A password in URL userinfo: scheme://user:password@host.
	{"url-credentials", regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.\-]*://[^\s/:@]*:([^\s/@]{3,})@`)},
	bundleCredentialAssignment,
}

// bundleCredentialAssignment matches NAME=value / NAME: value credentials.
// Keys may carry a prefix: access_token=, --client_secret=, auth_token:,
// "apiKey": "...", and a _KEY/_TOKEN suffix: SECRET_KEY=, PASSWORD_TOKEN=.
var bundleCredentialAssignment = bundleSecretPattern{"credential-assignment",
	regexp.MustCompile(`(?i)` + bundleCredentialName + `["']?\s*[=:]\s*["']?([^\s"'$<{}\[\]()&,;]{8,})`)}

// bundleCredentialName matches the credential word of a key name and an
// optional key/token suffix (SECRET_KEY, client_secret, PASSWORD).
const bundleCredentialName = `(?:password|passwd|pwd|token|secret|api[_-]?key|access[_-]?key)(?:[_.\-]?(?:key|token))?`

// bundleDockerfileEnvSecret matches Docker's legacy space-separated form,
// ENV API_TOKEN value, on one logical Dockerfile instruction (continuation
// lines joined). The variable name must end with a credential word, so
// ENV PASSWORD_MIN_LENGTH 12 is not a secret, and a $ reference
// (ENV TOKEN $TOKEN) is not a literal. It only runs on Dockerfiles: in other
// text the same words are prose or code, not a Docker instruction.
var bundleDockerfileEnvSecret = bundleSecretPattern{"credential-assignment",
	regexp.MustCompile(`(?i)^\s*(?:ONBUILD\s+)?ENV\s+[A-Za-z0-9_.\-]*` + bundleCredentialName + `\s+["']?([^\s"'$<{}\[\]()&,;]{8,})`)}

// ScanBundleSecrets looks for literal credentials in every string of the
// sanitized assets and in the text files. Generated ${bundle-secret:...}
// placeholders are ignored. files are the raw file contents by asset.
func ScanBundleSecrets(b Bundle, files map[BundleItemRef]map[string][]byte) []BundleSecretFinding {
	out, _ := scanBundleSecrets(context.Background(), b, files, 0)
	return out
}

// scanBundleSecrets is ScanBundleSecrets that stops once it has limit
// findings (0: no limit) and returns ctx.Err() when ctx ends between assets
// or files.
func scanBundleSecrets(ctx context.Context, b Bundle, files map[BundleItemRef]map[string][]byte, limit int) ([]BundleSecretFinding, error) {
	var out []BundleSecretFinding
	full := func() bool { return limit > 0 && len(out) >= limit }
	index := bundleAssetIndex(b.Assets)
	for _, ref := range sortedBundleRefs(index) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if full() {
			return out[:limit], nil
		}
		asset := index[ref]
		raw, err := json.Marshal(asset)
		if err != nil {
			continue
		}
		var tree any
		if json.Unmarshal(raw, &tree) != nil {
			continue
		}
		walkBundleStrings(tree, "", func(field, value string) {
			if !full() && ctx.Err() == nil {
				out = append(out, scanBundleTextMode(ctx, ref, field, value, bundleScanRoom(limit, len(out)), bundleDockerfileField(ref, field))...)
			}
			if !full() && ctx.Err() == nil && bundleDockerfileField(ref, field) {
				out = append(out, scanBundleDockerfileEnv(ctx, ref, field, value, out, bundleScanRoom(limit, len(out)))...)
			}
		})
	}
	for _, f := range b.Manifest.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if full() {
			break
		}
		raw := files[BundleItemRef{f.AssetType, f.AssetID}][f.Path]
		if !utf8.Valid(raw) {
			continue
		}
		out = append(out, scanBundleTextLimit(ctx, BundleItemRef{f.AssetType, f.AssetID}, "files/"+f.Path, string(raw), bundleScanRoom(limit, len(out)))...)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if full() {
		out = out[:limit]
	}
	return out, nil
}

func walkBundleStrings(node any, path string, visit func(field, value string)) {
	switch v := node.(type) {
	case string:
		visit(path, v)
	case []any:
		for i, item := range v {
			walkBundleStrings(item, path+"["+strconv.Itoa(i)+"]", visit)
		}
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			next := k
			if path != "" {
				next = path + "." + k
			}
			walkBundleStrings(v[k], next, visit)
		}
	}
}

// bundleScanRoom is how many more findings a scan with limit (0: none) and
// found findings may add (0: no limit).
func bundleScanRoom(limit, found int) int {
	if limit <= 0 {
		return 0
	}
	return max(limit-found, 1)
}

// bundleScanCheckBytes is how much text (bytes of lines scanned) the scan
// reads between two checks of ctx, so the time between checks stays bounded
// whatever the line lengths are.
const bundleScanCheckBytes = 256 << 10

// bundleDockerfileField reports whether field of the asset ref holds a
// Dockerfile: a sandbox's dockerfile.content, or a build-context file named
// Dockerfile*, *.dockerfile or Containerfile*.
func bundleDockerfileField(ref BundleItemRef, field string) bool {
	if ref.Type != BundleAssetSandbox {
		return false
	}
	if field == "dockerfile.content" {
		return true
	}
	name, ok := strings.CutPrefix(field, "dockerfile.files.")
	if !ok {
		return false
	}
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.ToLower(name)
	return strings.HasPrefix(name, "dockerfile") || strings.HasPrefix(name, "containerfile") || strings.HasSuffix(name, ".dockerfile")
}

// scanBundleDockerfileEnv looks for ENV NAME value and NAME=value
// credentials in a Dockerfile, reading each instruction with its backslash continuation lines
// joined, so ENV \ on one line and API_TOKEN value on the next is found. A
// finding carries the instruction's first line; an instruction with a
// finding already in found (same asset and field, on any of its lines) is
// not reported again. It returns at most limit findings
// (0: no limit) and stops when ctx ends.
func scanBundleDockerfileEnv(ctx context.Context, ref BundleItemRef, field, text string, found []BundleSecretFinding, limit int) []BundleSecretFinding {
	text = bundleSecretPlaceholder.ReplaceAllString(text, "")
	multiline := strings.Contains(text, "\n")
	seen := map[int]bool{}
	for _, f := range found {
		if f.AssetType == ref.Type && f.AssetID == ref.ID && f.Field == field {
			seen[f.Line] = true
		}
	}
	var out []BundleSecretFinding
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); i++ {
		if ctx.Err() != nil || (limit > 0 && len(out) >= limit) {
			break
		}
		start := i
		var logical strings.Builder
		for {
			line := strings.TrimRight(lines[i], " \t\r")
			trimmed := strings.TrimSpace(line)
			comment := strings.HasPrefix(trimmed, "#")
			if i == start && comment {
				// A comment line is not an instruction and never continues
				// onto the next line, even when it ends in a backslash.
				break
			}
			skip := i > start && (trimmed == "" || comment)
			cont := !skip && strings.HasSuffix(line, "\\")
			switch {
			case skip:
				// Docker drops comment and empty lines inside a continued
				// instruction (a trailing backslash on them is ignored), and
				// the instruction goes on with the next line.
			case cont:
				// Docker joins a continued line to the next one with
				// nothing in between: API_TOKEN=abc\ then def123 sets
				// abcdef123, so no space is added here.
				logical.WriteString(strings.TrimSuffix(line, "\\"))
			default:
				logical.WriteString(line)
			}
			if !(cont || skip) || i+1 >= len(lines) {
				break
			}
			i++
		}
		// The joined instruction is checked for both the space form
		// (ENV API_TOKEN value) and NAME=value, so a value continued after
		// NAME=\ on the next line is found too; the line-by-line scan only
		// sees NAME= with nothing after it.
		joined := logical.String()
		env, cancelled := bundleScanTextMatchCtx(ctx, bundleDockerfileEnvSecret, joined, true)
		if cancelled {
			break
		}
		if !env {
			assign, cancelled := bundleScanTextMatchCtx(ctx, bundleCredentialAssignment, joined, true)
			if cancelled {
				break
			}
			if !assign {
				continue
			}
		}
		line := 0
		if multiline {
			line = start + 1
		}
		// A finding already on any line of this instruction covers it.
		dup := false
		for l := start + 1; l <= i+1 && multiline; l++ {
			dup = dup || seen[l]
		}
		if dup || seen[line] {
			continue
		}
		seen[line] = true
		out = append(out, BundleSecretFinding{AssetType: ref.Type, AssetID: ref.ID, Field: field, Line: line, Kind: bundleDockerfileEnvSecret.kind})
	}
	return out
}

func scanBundleText(ref BundleItemRef, field, text string) []BundleSecretFinding {
	return scanBundleTextLimit(context.Background(), ref, field, text, 0)
}

// scanBundleTextLimit scans text that is not a Dockerfile line by line. It
// stops after limit findings (0: no limit) or when ctx ends.
func scanBundleTextLimit(ctx context.Context, ref BundleItemRef, field, text string, limit int) []BundleSecretFinding {
	return scanBundleTextMode(ctx, ref, field, text, limit, false)
}

// scanBundleTextMode is scanBundleTextLimit; dockerfile tells that text is a
// Dockerfile, where NAME= followed by whitespace is an empty ENV/ARG value
// (see bundleEmptyAssignment). Other text keeps every NAME= match as is.
func scanBundleTextMode(ctx context.Context, ref BundleItemRef, field, text string, limit int, dockerfile bool) []BundleSecretFinding {
	text = bundleSecretPlaceholder.ReplaceAllString(text, "")
	multiline := strings.Contains(text, "\n")
	var out []BundleSecretFinding
	scanned := 0 // bytes scanned since the last ctx check
	i := -1
	for line := range strings.SplitSeq(text, "\n") {
		i++
		if limit > 0 && len(out) >= limit {
			break
		}
		if scanned += (len(line) + 1) * len(bundleSecretPatterns); scanned >= bundleScanCheckBytes {
			scanned = 0
			if ctx.Err() != nil {
				break
			}
		}
		kind, cancelled := bundleScanLine(ctx, line, dockerfile)
		if cancelled {
			break
		}
		if kind == "" {
			continue
		}
		finding := BundleSecretFinding{AssetType: ref.Type, AssetID: ref.ID, Field: field, Kind: kind}
		if multiline {
			finding.Line = i + 1
		}
		out = append(out, finding)
	}
	return out
}

// bundleScanLongLine is the line length above which a pattern reads the line
// through bundleScanReader, which checks ctx as it goes: one regexp call on a
// long line would otherwise run to its end after a cancel.
const bundleScanLongLine = 1 << 20

// bundleScanLine returns the kind of the first pattern with a match on line
// that is a literal credential, or "" when none has one. Every match of a
// pattern is checked, not only the leftmost: a rejected match (a value with
// no digit, a ${...} reference) does not hide a later credential on the same
// line. A long line is matched through a reader that checks ctx every
// bundleScanCheckBytes; after a rejected match the search goes on from the
// end of that match.
func bundleScanLine(ctx context.Context, line string, dockerfile bool) (kind string, cancelled bool) {
	long := len(line) > bundleScanLongLine
	for _, p := range bundleSecretPatterns {
		if !long {
			found, cancelled := bundleScanTextMatchCtx(ctx, p, line, dockerfile)
			if cancelled {
				return "", true
			}
			if found {
				return p.kind, false
			}
			continue
		}
		for offset := 0; offset <= len(line); {
			if ctx.Err() != nil {
				return "", true
			}
			rest := line[offset:]
			r := &bundleScanReader{ctx: ctx, r: strings.NewReader(rest)}
			loc := p.re.FindReaderSubmatchIndex(r)
			if r.cancelled {
				return "", true
			}
			if loc == nil {
				break
			}
			next := loc[1]
			switch bundleScanMatchVerdict(p, rest, loc, dockerfile) {
			case bundleScanAccept:
				return p.kind, false
			case bundleScanEmpty:
				// NAME= is empty: the next assignment starts at the
				// captured value, inside this match.
				next = loc[2]
			}
			if next <= loc[0] {
				next = loc[0] + 1 // empty match: step past it
			}
			offset += next
		}
	}
	return "", false
}

// bundleScanTextMatch reports whether any match of p in text (not a
// Dockerfile) is a literal credential.
func bundleScanTextMatch(p bundleSecretPattern, text string) bool {
	found, _ := bundleScanTextMatchCtx(context.Background(), p, text, false)
	return found
}

// bundleScanTextMatchCtx is bundleScanTextMatch for Dockerfile text when
// dockerfile is set; it stops (cancelled) when ctx ends while it follows a
// run of empty NAME= assignments.
func bundleScanTextMatchCtx(ctx context.Context, p bundleSecretPattern, text string, dockerfile bool) (found, cancelled bool) {
	for _, loc := range p.re.FindAllStringSubmatchIndex(text, -1) {
		switch bundleScanMatchVerdict(p, text, loc, dockerfile) {
		case bundleScanAccept:
			return true, false
		case bundleScanEmpty:
			// The scan from the captured value covers every later match
			// too, so it decides for the rest of the text.
			return bundleScanAssignmentsFrom(ctx, text, loc[2])
		}
	}
	return false, false
}

// bundleScanAssignmentsFrom looks for a literal credential assignment in
// text from offset on. After an empty NAME= it goes on from that match's
// captured value (the next assignment) and after a rejected match from its
// end, so each step moves forward and the scan stays linear in the text
// however many empty assignments it has. It checks ctx as it goes. It is only
// reached for Dockerfile text (an empty NAME= is a Dockerfile rule).
func bundleScanAssignmentsFrom(ctx context.Context, text string, offset int) (found, cancelled bool) {
	p := bundleCredentialAssignment
	for steps := 0; offset < len(text); steps++ {
		if steps%64 == 0 && ctx.Err() != nil {
			return false, true
		}
		rest := text[offset:]
		loc := p.re.FindStringSubmatchIndex(rest)
		if loc == nil {
			return false, false
		}
		next := loc[1]
		switch bundleScanMatchVerdict(p, rest, loc, true) {
		case bundleScanAccept:
			return true, false
		case bundleScanEmpty:
			next = loc[2]
		}
		if next <= 0 {
			next = 1
		}
		offset += next
	}
	return false, false
}

// bundleScanSubmatches turns the indexes of FindReaderSubmatchIndex into the
// strings FindStringSubmatch returns.
func bundleScanSubmatches(line string, loc []int) []string {
	if loc == nil {
		return nil
	}
	m := make([]string, len(loc)/2)
	for i := range m {
		if start, end := loc[2*i], loc[2*i+1]; start >= 0 {
			m[i] = line[start:end]
		}
	}
	return m
}

// bundleScanReader reads a line rune by rune for a regexp and ends the input
// once ctx is done, checking it every bundleScanCheckBytes bytes read.
type bundleScanReader struct {
	ctx       context.Context
	r         *strings.Reader
	read      int
	cancelled bool
}

func (r *bundleScanReader) ReadRune() (rune, int, error) {
	if r.cancelled {
		return 0, 0, io.EOF
	}
	if r.read >= bundleScanCheckBytes {
		r.read = 0
		if r.ctx.Err() != nil {
			r.cancelled = true
			return 0, 0, io.EOF
		}
	}
	c, size, err := r.r.ReadRune()
	r.read += size
	return c, size, err
}

// bundleScanVerdict is what a pattern match is: a literal credential, not
// one, or an empty NAME= whose captured text is the next assignment.
type bundleScanVerdict int

const (
	bundleScanReject bundleScanVerdict = iota
	bundleScanAccept
	// bundleScanEmpty: NAME= followed by whitespace and another assignment
	// (Docker ENV/ARG, shell) is an empty value; the scan goes on from the
	// captured text (loc[2]), so a credential in that next assignment
	// (quoted or not) is still found.
	bundleScanEmpty
)

// bundleScanMatchVerdict tells what the match of p at loc (the indexes of
// FindStringSubmatchIndex on text; nil: no match) is. It never scans past
// the match and the assignment after it, so callers stay linear. The empty
// NAME= rule only applies when dockerfile is set: it is Dockerfile ENV/ARG
// syntax, and in other text NAME= followed by a space and a=b is read as a
// value, as before the rule.
func bundleScanMatchVerdict(p bundleSecretPattern, text string, loc []int, dockerfile bool) bundleScanVerdict {
	m := bundleScanSubmatches(text, loc)
	switch {
	case m == nil:
		return bundleScanReject
	case dockerfile && p.kind == "credential-assignment" && bundleEmptyAssignment(m, text[loc[2]:]):
		return bundleScanEmpty
	case p.kind == "credential-assignment" && !strings.ContainsAny(m[1], "0123456789"):
		return bundleScanReject // "token: required" style prose, not a literal value
	case p.kind == "url-credentials" && strings.HasPrefix(m[1], "${"):
		return bundleScanReject // a ${VAR} reference, not a literal password
	}
	return bundleScanAccept
}

// bundleAssignmentName matches a value that is itself an environment-style
// assignment: NAME=value with a non-empty value, or an empty NAME= followed
// by whitespace and the next NAME= (ENV A= B= C=x) or a Dockerfile line
// continuation (ENV A= B= \ at the end of a line). A value whose first =
// is followed by another = or ends the text (padded base64 such as
// dGVzdA== or YWJjZA=) is not one: it is a literal value. Only the next
// assignment is looked at, never a whole run of them. An empty last
// variable (ENV API_TOKEN= OTHER_VAR=, nothing after the last =) is one too
// when its name has no lowercase letter, as environment variable names do:
// a padded base64 value ending in a single = has lowercase letters
// (YWJjZA1=), so it is still read as a literal value.
var bundleAssignmentName = regexp.MustCompile(`^(?:[A-Za-z_][A-Za-z0-9_.\-]*=(?:[^=\s]|\s+(?:[A-Za-z_][A-Za-z0-9_.\-]*=|\\\s*$))|[A-Z_][A-Z0-9_.\-]*=\s*$)`)

// bundleEmptyAssignment reports whether the credential-assignment match m
// is NAME= (the = right after the name, whitespace after it) with a value
// that is another NAME=value (checked on rest, the text from the start of
// the captured value, which may stop before a quoted value): ENV API_TOKEN= OTHER=value sets API_TOKEN to
// "" and OTHER to value, so the captured text is not API_TOKEN's value.
// KEY = value (whitespace before the =) is a plain assignment of value.
func bundleEmptyAssignment(m []string, rest string) bool {
	if len(m) < 2 || !bundleAssignmentName.MatchString(rest) {
		return false
	}
	prefix := strings.TrimSuffix(m[0], m[1])
	if strings.HasSuffix(prefix, `"`) || strings.HasSuffix(prefix, "'") {
		// NAME= "a=b": a quoted value is this NAME's value, whatever it
		// holds, not the next assignment.
		return false
	}
	trimmed := strings.TrimRight(prefix, " \t\r\n")
	if trimmed == prefix || !strings.HasSuffix(trimmed, "=") {
		return false
	}
	name := strings.TrimSuffix(trimmed, "=")
	if name == "" {
		return false
	}
	c := name[len(name)-1]
	return c == '_' || c == '.' || c == '-' || ('0' <= c && c <= '9') || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}
