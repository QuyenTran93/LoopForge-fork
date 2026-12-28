package domain

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Field size bounds of an imported bundle and request. They bound every
// string the import preview, its errors and its requirements repeat, so an
// import response has a known maximum size. Each fits whatever a normal save
// accepts (a resource ID has at most 64 runes, a stored name 255).
const (
	// BundleImportMaxIDBytes caps asset IDs, reference IDs, LOOP node IDs,
	// executor IDs, secret refs and decision newIds.
	BundleImportMaxIDBytes = 256
	// BundleImportMaxNameBytes caps asset and LOOP node names and secret hints.
	BundleImportMaxNameBytes = 1024
	// BundleImportMaxPathBytes caps file paths (manifest and inline skill files).
	BundleImportMaxPathBytes = 1024
	// BundleImportMaxStoredNameRunes caps the name of an imported role, rule,
	// skill, LOOP or MCP server: the name columns hold 255 characters.
	BundleImportMaxStoredNameRunes = 255
	// BundleImportMaxStoredPathRunes caps an imported skill or MCP file path:
	// the path columns of skill_files and mcp_files hold 512 characters.
	BundleImportMaxStoredPathRunes = 512
	// BundleImportMaxDetailBytes caps a manifest requirement's detail.
	BundleImportMaxDetailBytes = 4096
	// BundleImportMaxMCPKeyBytes caps an MCP header or environment name (and
	// the field/name of a manifest secret).
	BundleImportMaxMCPKeyBytes = 256
	// BundleImportMaxMCPValueBytes caps an MCP header or environment value,
	// both as imported (before the secret scan) and after the provided
	// secrets are filled in.
	BundleImportMaxMCPValueBytes = 16 << 10
	// BundleImportMaxMCPFieldsBytes caps the names and values of all headers
	// and environment entries of one MCP server, before and after secrets
	// are filled in.
	BundleImportMaxMCPFieldsBytes = 64 << 10
	// BundleImportMaxSecretBytes caps one provided secret value.
	BundleImportMaxSecretBytes = 16 << 10
	// BundleImportMaxMessageBytes caps one plan reason or requirement detail.
	BundleImportMaxMessageBytes = 2048
	// BundleImportMaxPlanTextBytes caps the total bytes of the reasons,
	// requirements and warnings of one plan; what is over it is replaced by
	// one line saying how many were left out.
	BundleImportMaxPlanTextBytes = 1 << 20
	// BundleImportMaxCredentialTextBytes caps the MCP credential lines of a
	// plan; over it each MCP server keeps only its first line (with the
	// destination) and a count. They do not use BundleImportMaxPlanTextBytes.
	BundleImportMaxCredentialTextBytes = 1 << 20
	// BundleImportMaxMCPAuthBytes caps an imported MCP server's authType and
	// credentialKind, which the credential lines quote.
	BundleImportMaxMCPAuthBytes = 128
	// BundleImportMaxSettingBytes caps the short settings the runner check
	// and the preview step trim again on every (nested) visit: a role's
	// model, effort and runner binding, a LOOP node's runner binding, a LOOP
	// preview contract's kind, executor ID and model, and an edge's when,
	// condition type and condition artifact.
	BundleImportMaxSettingBytes = 256
	// BundleImportMaxConditionValueBytes caps one edge condition value and
	// the edge condition's JSON pointer and equals value.
	BundleImportMaxConditionValueBytes = 4096
	// BundleImportMaxHookMatcherBytes caps a role hook's matcher, which the
	// MCP rename rewrites and the preview scans for renamed keys.
	BundleImportMaxHookMatcherBytes = 4096
	// bundlePlanEntryOverhead is counted per reason/requirement/warning on
	// top of its text, for the JSON around it.
	bundlePlanEntryOverhead = 64
	// bundleMessageIDRunes truncates an ID or name quoted in an error.
	bundleMessageIDRunes = 80
)

// BundleErrNotImportable: export built a bundle an import would reject (a
// field over an import bound, an ID with surrounding spaces); 422.
const BundleErrNotImportable = "bundle_not_importable"

// BundleErrLimitExceeded: an export or import preview is over a field, count
// or response bound other than the 64 MiB bundle size (which stays
// bundle_too_large); the message names the bound; 413.
const BundleErrLimitExceeded = "bundle_limit_exceeded"

// BundleImportMaxPlanResponseBytes caps the encoded import plan (the preview
// response, and the plan a blocked commit returns). The commit result lists
// a subset of it. A larger plan is refused before anything is written.
const BundleImportMaxPlanResponseBytes = 4 << 20

// bundleQuote quotes s for an error message, truncated so a rejected
// over-long value is not echoed back whole.
func bundleQuote(s string) string {
	return strconv.Quote(bundleTruncateRunes(s, bundleMessageIDRunes))
}

// BundleFieldSizeError rejects a bundle with an ID, name, path, secret
// declaration, requirement or MCP header/environment entry over the import
// field bounds. It runs before any other check that quotes these fields.
func BundleFieldSizeError(b Bundle) string {
	over := func(what, value string, limit int) string {
		if len(value) > limit {
			return fmt.Sprintf("%s %s exceeds %d bytes", what, bundleQuote(value), limit)
		}
		return ""
	}
	// Stored names and paths are also bounded by their column size, in
	// characters as MySQL counts them.
	overRunes := func(what, value string, limit int) string {
		if utf8.RuneCountInString(value) > limit {
			return fmt.Sprintf("%s %s exceeds %d characters", what, bundleQuote(value), limit)
		}
		return ""
	}
	first := func(msgs ...string) string {
		for _, m := range msgs {
			if m != "" {
				return m
			}
		}
		return ""
	}
	for ref, asset := range bundleAssetIndex(b.Assets) {
		if msg := first(over(ref.Type+" ID", ref.ID, BundleImportMaxIDBytes),
			over("the name of "+ref.Type, bundleAssetName(asset), BundleImportMaxNameBytes),
			overRunes("the name of "+ref.Type, bundleAssetName(asset), BundleImportMaxStoredNameRunes)); msg != "" {
			return msg
		}
		for _, dep := range bundleAssetRefs(asset) {
			if msg := over("the "+dep.Type+" reference of "+ref.Type+" "+bundleQuote(ref.ID), dep.ID, BundleImportMaxIDBytes); msg != "" {
				return msg
			}
		}
	}
	// Free-text settings are not quoted: a rejected value may be blank.
	overSetting := func(what, value string, limit int) string {
		if len(value) > limit {
			return fmt.Sprintf("%s exceeds %d bytes", what, limit)
		}
		return ""
	}
	for _, wf := range b.Assets.Workflows {
		loop := "LOOP " + bundleQuote(wf.ID)
		for _, node := range wf.Nodes {
			if msg := first(over("node ID of "+loop+":", node.ID, BundleImportMaxIDBytes),
				over("node name of "+loop+":", node.Name, BundleImportMaxNameBytes),
				over("node executor of "+loop+":", node.ExecutorID, BundleImportMaxIDBytes),
				overSetting("a node runner binding of "+loop, node.ExecutionRunnerID, BundleImportMaxSettingBytes),
				// Raw, not trimmed: the reference checks above see the
				// trimmed IDs, and a built-in preview role ID is not a
				// reference, but the routing and runner checks compare the
				// raw value on every visit.
				overSetting("a node role ID of "+loop, node.AgentID, BundleImportMaxIDBytes),
				overSetting("a node LOOP ID of "+loop, node.SOPWorkflowID, BundleImportMaxIDBytes)); msg != "" {
				return msg
			}
			if msg := bundleArtifactsSizeError("a node of "+loop, node.ArtifactOutputs); msg != "" {
				return msg
			}
		}
		for _, edge := range wf.Edges {
			if msg := first(overSetting("an edge ID of "+loop, edge.ID, BundleImportMaxIDBytes),
				overSetting("an edge source of "+loop, edge.Source, BundleImportMaxIDBytes),
				overSetting("an edge target of "+loop, edge.Target, BundleImportMaxIDBytes),
				overSetting("an edge when of "+loop, edge.When, BundleImportMaxSettingBytes)); msg != "" {
				return msg
			}
			if c := edge.Condition; c != nil {
				if msg := first(overSetting("an edge condition type of "+loop, c.Type, BundleImportMaxSettingBytes),
					overSetting("an edge condition artifact of "+loop, c.Artifact, BundleImportMaxSettingBytes),
					overSetting("an edge condition pointer of "+loop, c.Pointer, BundleImportMaxConditionValueBytes),
					overSetting("an edge condition equals value of "+loop, string(c.Equals), BundleImportMaxConditionValueBytes)); msg != "" {
					return msg
				}
				for _, value := range c.Values {
					if msg := overSetting("an edge condition value of "+loop, value, BundleImportMaxConditionValueBytes); msg != "" {
						return msg
					}
				}
			}
		}
		if p := wf.Preview; p != nil {
			if msg := first(overSetting("the preview kind of "+loop, p.Kind, BundleImportMaxSettingBytes),
				overSetting("the preview executor of "+loop, p.ExecutorID, BundleImportMaxIDBytes),
				overSetting("the preview model of "+loop, p.Model, BundleImportMaxSettingBytes),
				overSetting("the preview source path of "+loop, p.SourcePath, BundleImportMaxPathBytes),
				overSetting("the preview index file of "+loop, p.IndexFile, BundleImportMaxPathBytes)); msg != "" {
				return msg
			}
		}
	}
	for _, agent := range b.Assets.Agents {
		role := "role " + bundleQuote(agent.ID)
		if msg := first(over("the executor of "+role, agent.ExecutorID, BundleImportMaxIDBytes),
			overSetting("the model of "+role, agent.Model, BundleImportMaxSettingBytes),
			overSetting("the effort of "+role, agent.Effort, BundleImportMaxSettingBytes),
			overSetting("the runner binding of "+role, agent.ExecutionRunnerID, BundleImportMaxSettingBytes),
			bundleArtifactsSizeError(role, agent.ArtifactOutputs)); msg != "" {
			return msg
		}
		for _, h := range agent.Hooks {
			if msg := overSetting("a hook matcher of "+role, h.Matcher, BundleImportMaxHookMatcherBytes); msg != "" {
				return msg
			}
		}
	}
	for _, skill := range b.Assets.Skills {
		for name := range skill.Files {
			if msg := first(over("inline file path of skill "+bundleQuote(skill.ID)+":", name, BundleImportMaxPathBytes),
				overRunes("inline file path of skill "+bundleQuote(skill.ID)+":", name, BundleImportMaxStoredPathRunes)); msg != "" {
				return msg
			}
		}
	}
	for _, v := range b.Assets.MCPServers {
		if msg := first(over("MCP key", v.Key, BundleImportMaxIDBytes),
			over("the authType of MCP server "+bundleQuote(BundleMCPID(v))+":", v.AuthType, BundleImportMaxMCPAuthBytes),
			over("the credentialKind of MCP server "+bundleQuote(BundleMCPID(v))+":", v.CredentialKind, BundleImportMaxMCPAuthBytes),
			BundleMCPFieldsError(v)); msg != "" {
			return msg
		}
	}
	m := b.Manifest
	for _, a := range m.Assets {
		if msg := first(over("manifest.assets type", a.Type, BundleImportMaxIDBytes), over("manifest.assets ID", a.ID, BundleImportMaxIDBytes),
			over("manifest.assets name", a.Name, BundleImportMaxNameBytes)); msg != "" {
			return msg
		}
		for _, d := range a.DependsOn {
			if msg := first(over("manifest.assets dependency type", d.Type, BundleImportMaxIDBytes),
				over("manifest.assets dependency ID", d.ID, BundleImportMaxIDBytes)); msg != "" {
				return msg
			}
		}
	}
	for _, f := range m.Files {
		if msg := first(over("manifest.files asset type", f.AssetType, BundleImportMaxIDBytes), over("manifest.files asset ID", f.AssetID, BundleImportMaxIDBytes),
			over("manifest.files path", f.Path, BundleImportMaxPathBytes),
			overRunes("manifest.files path", f.Path, BundleImportMaxStoredPathRunes)); msg != "" {
			return msg
		}
	}
	for _, s := range m.Secrets {
		if msg := first(over("manifest.secrets ref", s.Ref, BundleImportMaxIDBytes), over("manifest.secrets asset type", s.AssetType, BundleImportMaxIDBytes),
			over("manifest.secrets asset ID", s.AssetID, BundleImportMaxIDBytes), over("manifest.secrets field", s.Field, BundleImportMaxMCPKeyBytes),
			over("manifest.secrets name", s.Name, BundleImportMaxMCPKeyBytes), over("manifest.secrets hint", s.Hint, BundleImportMaxNameBytes)); msg != "" {
			return msg
		}
	}
	for _, r := range m.Requirements {
		if msg := first(over("manifest.requirements kind", r.Kind, BundleImportMaxIDBytes), over("manifest.requirements asset type", r.AssetType, BundleImportMaxIDBytes),
			over("manifest.requirements asset ID", r.AssetID, BundleImportMaxIDBytes), over("manifest.requirements detail", r.Detail, BundleImportMaxDetailBytes)); msg != "" {
			return msg
		}
	}
	return ""
}

// bundleArtifactsSizeError rejects an artifact contract whose name or path
// is over the import bounds: the routing check indexes and quotes them. The
// values are not quoted.
func bundleArtifactsSizeError(owner string, contracts []ArtifactContract) string {
	for _, a := range contracts {
		switch {
		case len(a.Name) > BundleImportMaxNameBytes:
			return fmt.Sprintf("an artifact name of %s exceeds %d bytes", owner, BundleImportMaxNameBytes)
		case len(a.Path) > BundleImportMaxPathBytes:
			return fmt.Sprintf("an artifact path of %s exceeds %d bytes", owner, BundleImportMaxPathBytes)
		case len(a.MediaType) > BundleImportMaxSettingBytes:
			return fmt.Sprintf("an artifact media type of %s exceeds %d bytes", owner, BundleImportMaxSettingBytes)
		}
	}
	return ""
}

// BundleMCPFieldsError rejects an MCP server whose header or environment
// names or values are over the import bounds. It runs before the secret
// scan and before secrets are filled in.
func BundleMCPFieldsError(v MCPServerDefinition) string {
	total := 0
	for _, field := range []struct {
		name   string
		values map[string]string
	}{{"headers", v.Headers}, {"environment", v.Environment}} {
		for name, value := range field.values {
			switch {
			case len(name) > BundleImportMaxMCPKeyBytes:
				return fmt.Sprintf("a %s name of MCP server %s exceeds %d bytes", field.name, bundleQuote(BundleMCPID(v)), BundleImportMaxMCPKeyBytes)
			case len(value) > BundleImportMaxMCPValueBytes:
				return fmt.Sprintf("%s.%s of MCP server %s exceeds %d bytes", field.name, bundleTruncateRunes(name, bundleMessageIDRunes),
					bundleQuote(BundleMCPID(v)), BundleImportMaxMCPValueBytes)
			}
			total += len(name) + len(value)
		}
	}
	if total > BundleImportMaxMCPFieldsBytes {
		return fmt.Sprintf("the headers and environment of MCP server %s exceed %d bytes in total", bundleQuote(BundleMCPID(v)), BundleImportMaxMCPFieldsBytes)
	}
	return ""
}

// BundleRequestSizeError rejects decisions and secrets over the field
// bounds: decision keys and newIds, secret refs and values.
func BundleRequestSizeError(decisions map[string]BundleImportDecision, secrets map[string]string) string {
	for key, d := range decisions {
		switch {
		case len(key) > BundleImportMaxIDBytes+32:
			return fmt.Sprintf("decision key %s exceeds %d bytes", bundleQuote(key), BundleImportMaxIDBytes+32)
		case len(d.Action) > 32:
			return fmt.Sprintf("the action of decision %s exceeds 32 bytes", bundleQuote(key))
		case len(d.NewID) > BundleImportMaxIDBytes:
			return fmt.Sprintf("the newId of decision %s exceeds %d bytes", bundleQuote(key), BundleImportMaxIDBytes)
		}
	}
	for ref, value := range secrets {
		switch {
		case len(ref) > BundleImportMaxIDBytes:
			return fmt.Sprintf("secret ref %s exceeds %d bytes", bundleQuote(ref), BundleImportMaxIDBytes)
		case len(value) > BundleImportMaxSecretBytes:
			return fmt.Sprintf("the value of secret %s exceeds %d bytes", bundleQuote(ref), BundleImportMaxSecretBytes)
		}
	}
	return ""
}

// BundleImportCheck runs every bundle check an import applies right after
// decoding, before verification and planning, in the same order. Export runs
// it too, so an exported bundle is always importable. tooLarge tells a size
// or count bound (413 bundle_limit_exceeded) from another rejection.
func BundleImportCheck(b Bundle) (msg string, tooLarge bool) {
	if msg := BundleLimitError(b); msg != "" {
		return msg, true
	}
	if msg := BundleFieldSizeError(b); msg != "" {
		return msg, true
	}
	if msg := BundleReferenceCountError(b); msg != "" {
		return msg, true
	}
	if msg := BundleIDError(b); msg != "" {
		return msg, false
	}
	if msg := BundleManifestError(b); msg != "" {
		return msg, false
	}
	if msg := BundleMCPSizeError(b); msg != "" {
		return msg, true
	}
	for _, v := range b.Assets.Sandboxes {
		if msg := BundleSandboxSizeError(v); msg != "" {
			return msg, true
		}
	}
	return "", false
}

// Sandbox bounds of a bundle (plan D4). The Dockerfile and each build-context
// file are inline strings of the sandbox payload; they are bounded per file
// and per sandbox so one sandbox cannot take most of the 64 MiB bundle.
const (
	// BundleSandboxMaxFileBytes caps the Dockerfile and each build-context file.
	BundleSandboxMaxFileBytes = 1 << 20
	// BundleSandboxMaxBytes caps the Dockerfile plus all build-context files
	// of one sandbox.
	BundleSandboxMaxBytes = 8 << 20
	// BundleSandboxMaxFiles caps the build-context files of one sandbox.
	BundleSandboxMaxFiles = 500
)

// BundleErrSandboxTooLarge: an export holds a sandbox whose Dockerfile or
// build-context files are over the sandbox bounds; SandboxLimit names which.
const BundleErrSandboxTooLarge = "bundle_sandbox_too_large"

// Kinds of BundleSandboxLimit.
const (
	BundleSandboxLimitDockerfile = "dockerfile" // the Dockerfile itself
	BundleSandboxLimitFileCount  = "fileCount"  // number of build-context files
	BundleSandboxLimitFilePath   = "filePath"   // a build-context file path
	BundleSandboxLimitFile       = "file"       // one build-context file
	BundleSandboxLimitTotal      = "total"      // Dockerfile plus build-context files
	BundleSandboxLimitEnvName    = "envName"    // an environment name
	BundleSandboxLimitEnvValue   = "envValue"   // an environment value
	BundleSandboxLimitEnvTotal   = "envTotal"   // the whole environment
)

// BundleSandboxLimit is the sandbox bound a sandbox is over, so a client can
// name the sandbox, file and limit in its own language.
type BundleSandboxLimit struct {
	SandboxID string `json:"sandboxId"`
	Kind      string `json:"kind"`
	// Path is the build-context file (file) or the environment name
	// (envValue), truncated like other message IDs.
	Path string `json:"path,omitempty"`
	// Limit is the bound: bytes, or files for fileCount.
	Limit int `json:"limit"`
}

// BundleSandboxSizeError rejects a sandbox whose Dockerfile, build-context
// files or environment are over the bundle bounds. The environment uses the
// MCP environment bounds. Export and import both apply it.
func BundleSandboxSizeError(v SandboxProfile) string {
	l := BundleSandboxSizeLimit(v)
	if l == nil {
		return ""
	}
	return BundleSandboxLimitMessage(*l)
}

// BundleSandboxLimitMessage is the English text of a sandbox size limit.
func BundleSandboxLimitMessage(l BundleSandboxLimit) string {
	id := bundleQuote(l.SandboxID)
	switch l.Kind {
	case BundleSandboxLimitDockerfile:
		return fmt.Sprintf("the Dockerfile of sandbox %s exceeds %d bytes", id, l.Limit)
	case BundleSandboxLimitFileCount:
		return fmt.Sprintf("sandbox %s has more than %d build-context files", id, l.Limit)
	case BundleSandboxLimitFilePath:
		return fmt.Sprintf("a build-context file path of sandbox %s exceeds %d bytes", id, l.Limit)
	case BundleSandboxLimitFile:
		return fmt.Sprintf("build-context file %s of sandbox %s exceeds %d bytes", bundleQuote(l.Path), id, l.Limit)
	case BundleSandboxLimitTotal:
		return fmt.Sprintf("the Dockerfile and build-context files of sandbox %s exceed %d bytes in total", id, l.Limit)
	case BundleSandboxLimitEnvName:
		return fmt.Sprintf("an environment name of sandbox %s exceeds %d bytes", id, l.Limit)
	case BundleSandboxLimitEnvValue:
		return fmt.Sprintf("environment.%s of sandbox %s exceeds %d bytes", l.Path, id, l.Limit)
	default:
		return fmt.Sprintf("the environment of sandbox %s exceeds %d bytes in total", id, l.Limit)
	}
}

// BundleSandboxSizeLimit is BundleSandboxSizeError as a structured value
// (nil: within the bounds).
func BundleSandboxSizeLimit(v SandboxProfile) *BundleSandboxLimit {
	if l := bundleSandboxDockerfileLimit(v); l != nil {
		return l
	}
	return bundleSandboxEnvironmentLimit(v)
}

// BundleSandboxSourceLimit checks a stored sandbox against the Dockerfile and
// build-context bounds before it is sanitized, so an export refuses an
// oversized sandbox without cloning and secret-scanning it. Only a docker
// sandbox keeps its Dockerfile in a bundle. The environment is checked after
// sanitizing, since placeholders change its size.
func BundleSandboxSourceLimit(v SandboxProfile) *BundleSandboxLimit {
	if strings.TrimSpace(v.Driver) != SandboxDriverDocker {
		return nil
	}
	v.ID = strings.TrimSpace(v.ID)
	return bundleSandboxDockerfileLimit(v)
}

// BundleSandboxSourceBytes is the size of the Dockerfile and build-context
// files a stored sandbox brings into a bundle (0 for a non-docker sandbox).
func BundleSandboxSourceBytes(v SandboxProfile) int64 {
	d := v.Dockerfile
	if d == nil || strings.TrimSpace(v.Driver) != SandboxDriverDocker {
		return 0
	}
	n := int64(len(d.Content))
	for path, content := range d.Files {
		n += int64(len(path) + len(content))
	}
	return n
}

func bundleSandboxDockerfileLimit(v SandboxProfile) *BundleSandboxLimit {
	over := func(kind, path string, limit int) *BundleSandboxLimit {
		return &BundleSandboxLimit{SandboxID: bundleTruncateRunes(v.ID, bundleMessageIDRunes), Kind: kind, Path: path, Limit: limit}
	}
	if d := v.Dockerfile; d != nil {
		if len(d.Content) > BundleSandboxMaxFileBytes {
			return over(BundleSandboxLimitDockerfile, "", BundleSandboxMaxFileBytes)
		}
		if len(d.Files) > BundleSandboxMaxFiles {
			return over(BundleSandboxLimitFileCount, "", BundleSandboxMaxFiles)
		}
		total := len(d.Content)
		paths := make([]string, 0, len(d.Files))
		for path := range d.Files {
			paths = append(paths, path)
		}
		sort.Strings(paths)
		for _, path := range paths {
			content := d.Files[path]
			switch {
			case len(path) > BundleImportMaxPathBytes:
				return over(BundleSandboxLimitFilePath, "", BundleImportMaxPathBytes)
			case len(content) > BundleSandboxMaxFileBytes:
				return over(BundleSandboxLimitFile, bundleTruncateRunes(path, bundleMessageIDRunes), BundleSandboxMaxFileBytes)
			}
			total += len(content)
		}
		if total > BundleSandboxMaxBytes {
			return over(BundleSandboxLimitTotal, "", BundleSandboxMaxBytes)
		}
	}
	return nil
}

func bundleSandboxEnvironmentLimit(v SandboxProfile) *BundleSandboxLimit {
	over := func(kind, path string, limit int) *BundleSandboxLimit {
		return &BundleSandboxLimit{SandboxID: bundleTruncateRunes(v.ID, bundleMessageIDRunes), Kind: kind, Path: path, Limit: limit}
	}
	total := 0
	names := make([]string, 0, len(v.Environment))
	for name := range v.Environment {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		value := v.Environment[name]
		switch {
		case len(name) > BundleImportMaxMCPKeyBytes:
			return over(BundleSandboxLimitEnvName, "", BundleImportMaxMCPKeyBytes)
		case len(value) > BundleImportMaxMCPValueBytes:
			return over(BundleSandboxLimitEnvValue, bundleTruncateRunes(name, bundleMessageIDRunes), BundleImportMaxMCPValueBytes)
		}
		total += len(name) + len(value)
	}
	if total > BundleImportMaxMCPFieldsBytes {
		return over(BundleSandboxLimitEnvTotal, "", BundleImportMaxMCPFieldsBytes)
	}
	return nil
}

// bundleSandboxExpandedError is BundleSandboxSizeError for the environment
// once the provided secrets are filled in.
func bundleSandboxExpandedError(v SandboxProfile, secrets map[string]string) string {
	total := 0
	for name, value := range v.Environment {
		size := bundleExpandedSize(value, secrets)
		if size > BundleImportMaxMCPValueBytes {
			return fmt.Sprintf("environment.%s would exceed %d bytes once the provided secrets are filled in",
				bundleTruncateRunes(name, bundleMessageIDRunes), BundleImportMaxMCPValueBytes)
		}
		total += len(name) + size
	}
	if total > BundleImportMaxMCPFieldsBytes {
		return fmt.Sprintf("the environment would exceed %d bytes in total once the provided secrets are filled in", BundleImportMaxMCPFieldsBytes)
	}
	return ""
}

// BundleReferenceCountError refuses a bundle whose assets and the catalog
// assets they reference outside it number more than
// BundleImportMaxReferences: an import looks each of them up in the target.
// Export runs it too, so an exported bundle never fails this bound on import
// (an import's rename decisions add their new IDs, checked by the handler).
func BundleReferenceCountError(b Bundle) string {
	if n := len(BundleImportCandidates(b, nil)); n > BundleImportMaxReferences {
		return fmt.Sprintf("the bundle references more than %d assets (%d, counting its assets and the ones they use outside it)", BundleImportMaxReferences, n)
	}
	return ""
}

// bundleExpandedSize is the length of value after its ${bundle-secret:<ref>}
// placeholders are replaced by the provided secrets (unresolved ones by
// nothing), computed without building the string.
func bundleExpandedSize(value string, secrets map[string]string) int {
	n := len(value)
	for _, loc := range bundleSecretPlaceholder.FindAllStringIndex(value, -1) {
		n += len(secrets[bundleSecretRefOf(value[loc[0]:loc[1]])]) - (loc[1] - loc[0])
	}
	return n
}

// bundleMCPExpandedError reports an MCP server whose headers or environment
// would exceed the value bounds once the provided secrets are filled in.
func bundleMCPExpandedError(v MCPServerDefinition, secrets map[string]string) string {
	total := 0
	for _, field := range []struct {
		name   string
		values map[string]string
	}{{"headers", v.Headers}, {"environment", v.Environment}} {
		for name, value := range field.values {
			size := bundleExpandedSize(value, secrets)
			if size > BundleImportMaxMCPValueBytes {
				return fmt.Sprintf("%s.%s would exceed %d bytes once the provided secrets are filled in",
					field.name, bundleTruncateRunes(name, bundleMessageIDRunes), BundleImportMaxMCPValueBytes)
			}
			total += len(name) + size
		}
	}
	if total > BundleImportMaxMCPFieldsBytes {
		return fmt.Sprintf("the headers and environment would exceed %d bytes in total once the provided secrets are filled in", BundleImportMaxMCPFieldsBytes)
	}
	return ""
}

// capPlanText bounds the text of a plan: each reason and requirement detail
// is truncated to BundleImportMaxMessageBytes, and once the reasons,
// requirements and warnings reach BundleImportMaxPlanTextBytes in total the
// rest of each list is replaced by one line saying how many were left out.
// An item keeps its status, so a plan that is not OK stays not OK.
//
// The MCP credential lines, which the planner derives from the servers and
// which say where a saved credential is sent, come first and are never cut
// or dropped (capCredentialLines bounds them separately), so neither
// untrusted manifest requirements nor long fields can push them out.
func capPlanText(plan *BundleImportPlan) {
	var creds, others []BundleRequirement
	for _, req := range plan.Requirements {
		if req.AssetType == BundleAssetMCP && req.Kind == BundleRequirementMCPCredential {
			creds = append(creds, req)
		} else {
			others = append(others, req)
		}
	}
	creds = capCredentialLines(creds)
	budget := BundleImportMaxPlanTextBytes
	for _, req := range creds {
		budget -= len(req.Detail) + bundlePlanEntryOverhead
	}
	take := func(s string) bool {
		cost := len(s) + bundlePlanEntryOverhead
		if cost > budget {
			budget = 0
			return false
		}
		budget -= cost
		return true
	}
	omitted := func(n int, what string) string {
		return fmt.Sprintf("%d more %s left out: the preview text is limited to %d bytes", n, what, BundleImportMaxPlanTextBytes)
	}
	for i := range plan.Items {
		reasons := plan.Items[i].Reasons
		for j := range reasons {
			reasons[j] = bundleTruncateBytes(reasons[j], BundleImportMaxMessageBytes)
			if !take(reasons[j]) {
				plan.Items[i].Reasons = append(reasons[:j:j], omitted(len(reasons)-j, "reasons"))
				break
			}
		}
	}
	for j := range others {
		others[j].Detail = bundleTruncateBytes(others[j].Detail, BundleImportMaxMessageBytes)
		if !take(others[j].Detail) {
			left := len(others) - j
			first := others[j]
			others = append(others[:j:j], BundleRequirement{Kind: first.Kind, AssetType: first.AssetType, AssetID: first.AssetID,
				Detail: omitted(left, "requirements")})
			break
		}
	}
	plan.Requirements = append(make([]BundleRequirement, 0, len(creds)+len(others)), creds...)
	plan.Requirements = append(plan.Requirements, others...)
	for j := range plan.Warnings {
		if !take(plan.Warnings[j]) {
			plan.Warnings = append(plan.Warnings[:j:j], omitted(len(plan.Warnings)-j, "warnings"))
			break
		}
	}
}

// capCredentialLines bounds the MCP credential lines of a plan without
// losing where a credential goes. Each line is short by construction
// (bundleMCPCredentialRequirements truncates every part of it). When the
// lines together are over BundleImportMaxCredentialTextBytes, each server
// keeps its first line, which names the destination, plus one line saying
// how many more of its credentials are sent there. Every server with a
// credential line keeps one.
func capCredentialLines(creds []BundleRequirement) []BundleRequirement {
	total := 0
	for _, req := range creds {
		total += len(req.Detail) + bundlePlanEntryOverhead
	}
	if total <= BundleImportMaxCredentialTextBytes {
		return creds
	}
	type server struct{ assetType, id string }
	var order []server
	first := map[server]BundleRequirement{}
	more := map[server]int{}
	for _, req := range creds {
		key := server{req.AssetType, req.AssetID}
		if _, seen := first[key]; !seen {
			first[key] = req
			order = append(order, key)
			continue
		}
		more[key]++
	}
	out := make([]BundleRequirement, 0, 2*len(order))
	for _, key := range order {
		out = append(out, first[key])
		if n := more[key]; n > 0 {
			req := first[key]
			req.Detail = fmt.Sprintf("%d more credential lines of this MCP server left out (the credential text of a preview is limited to %d bytes); they are sent to the same destination",
				n, BundleImportMaxCredentialTextBytes)
			out = append(out, req)
		}
	}
	return out
}

// bundleTruncateBytes shortens s to at most n bytes (plus the cut mark)
// without splitting a UTF-8 sequence.
func bundleTruncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.ToValidUTF8(s[:cut], "") + "…"
}

// BundleImportReason shortens a check's error to the length a plan reason
// may have, so an import that collects one reason per asset keeps at most
// BundleImportMaxMessageBytes for each, whatever the error quoted.
func BundleImportReason(s string) string {
	return bundleTruncateBytes(s, BundleImportMaxMessageBytes)
}
