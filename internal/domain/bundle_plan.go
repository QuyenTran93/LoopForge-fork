package domain

import (
	"context"
	"encoding/base64"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Import statuses of one bundle asset in a preview.
const (
	// BundleImportCreate: the target has no asset with this ID/MCP key.
	BundleImportCreate = "create"
	// BundleImportConflict: the ID/MCP key already exists in the target scope
	// and no decision was given.
	BundleImportConflict  = "conflict"
	BundleImportOverwrite = "overwrite"
	BundleImportRename    = "rename"
	BundleImportSkip      = "skip"
	// BundleImportReserved: the ID belongs to a generic template; only
	// rename or skip are allowed.
	BundleImportReserved = "reserved"
	// BundleImportMissing: a dependency is neither in the bundle nor in the
	// target (roles, rules, skills, MCP servers, nested LOOPs, executors,
	// sandbox).
	BundleImportMissing = "missing"
	// BundleImportForbidden: the caller may not write or overwrite the
	// existing asset.
	BundleImportForbidden = "forbidden"
	// BundleImportInvalid: the decision or the asset itself cannot be
	// imported (bad new ID, two assets with one target ID, nested LOOP cycle).
	BundleImportInvalid = "invalid"
)

// Import decision actions.
const (
	BundleActionSkip      = "skip"
	BundleActionRename    = "rename"
	BundleActionOverwrite = "overwrite"
)

// Import error codes.
const (
	// BundleErrImportBlocked: commit while the plan still has conflict,
	// reserved, missing, forbidden or invalid items (409, body is the plan).
	BundleErrImportBlocked = "bundle_import_blocked"
	// BundleErrImportInvalid: an asset failed validation while writing; no
	// asset was written.
	BundleErrImportInvalid = "bundle_import_invalid"
	// BundleErrImportFailed: a storage failure on the server.
	BundleErrImportFailed = "bundle_import_failed"
	// BundleErrImportBusy: every import slot stayed taken for the bounded
	// wait (503 with Retry-After); nothing was read beyond the access check.
	BundleErrImportBusy = "bundle_import_busy"
)

// Import request bounds checked right after decoding, before any lookup.
// Export applies the asset and file bounds too (BundleLimitError), so every
// exported bundle stays importable.
const (
	BundleImportMaxAssets     = 1000
	BundleImportMaxFiles      = 2000
	BundleImportMaxReferences = 5000
	BundleImportMaxEntries    = 1000 // decisions and secrets
	// BundleImportMaxWorkflowParts caps the nodes and edges of all LOOPs of a
	// bundle together, so a small body cannot decode into millions of nodes.
	BundleImportMaxWorkflowParts = 20000
	// BundleImportMaxArtifactsPerOwner caps the artifact contracts
	// (artifactOutputs) one role or one LOOP node declares: the routing
	// check of an import scans and sorts them per edge and per LOOP.
	BundleImportMaxArtifactsPerOwner = 1000
	// BundleImportMaxCollectionItems caps the array elements and map
	// entries of a bundle at any depth together (LOOP nodes, role bindings,
	// MCP arguments, headers...): each decodes into its own value, so a
	// small body of empty items must not decode into millions of them.
	BundleImportMaxCollectionItems = 100000
	// BundleImportMaxWarnings caps the secret-scan warnings of a plan; the
	// last one says how many more were found.
	BundleImportMaxWarnings = 100
	// BundleImportMaxArchivedFileBytes caps the previous skill/MCP file bytes
	// an overwrite archives in its definition revision.
	BundleImportMaxArchivedFileBytes = 8 << 20
	// BundleImportMaxMCPURLBytes and BundleImportMaxMCPCommandBytes (command
	// plus arguments) cap the destination of an imported MCP server, which
	// the preview names in its credential requirements.
	BundleImportMaxMCPURLBytes     = 8 << 10
	BundleImportMaxMCPCommandBytes = 16 << 10
	// BundleImportMaxMCPSecretLines caps the ${secret:NAME} requirement lines
	// of one MCP server; one more line says how many were left out.
	BundleImportMaxMCPSecretLines = 20
	// bundleMCPDestinationMaxRunes truncates the destination in requirement
	// text.
	bundleMCPDestinationMaxRunes = 200
	// bundleMCPCredentialPartRunes truncates the authType, credentialKind,
	// field name and secret name in a credential line. With the destination
	// cut at bundleMCPDestinationMaxRunes a line stays well under
	// BundleImportMaxMessageBytes, so the destination is never cut off.
	bundleMCPCredentialPartRunes = 64
)

// BundleRequirementSecret: a bundle secret was not provided, so the MCP
// header/environment key was dropped and must be configured again.
const BundleRequirementSecret = "secret"

// MCP scopes of an import target.
const (
	BundleMCPScopeProject  = "project"
	BundleMCPScopePersonal = "personal"
)

// BundleImportTarget is where an import writes.
type BundleImportTarget struct {
	ProjectID string `json:"projectId"`
	// Shared marks every imported agent, rule, skill, sandbox profile and
	// LOOP as shared, through the existing sharing rules.
	Shared bool `json:"shared,omitempty"`
	// MCPScope is "project" (default) or "personal" (MCP servers only).
	MCPScope          string `json:"mcpScope,omitempty"`
	SandboxProfileID  string `json:"sandboxProfileId,omitempty"`
	AutoSelectSandbox bool   `json:"autoSelectSandbox,omitempty"`
	// KeepBundledSandbox keeps the bundled sandbox for every LOOP whose
	// sandbox travels in the bundle; SandboxProfileID / AutoSelectSandbox
	// then only apply to the other LOOPs (a bundle mixing both). When false
	// a chosen sandbox applies to every imported LOOP.
	KeepBundledSandbox bool `json:"keepBundledSandbox,omitempty"`
}

// BundleImportDecision resolves one conflict. NewID is the new ID (MCP: the
// new key) for rename.
type BundleImportDecision struct {
	Action string `json:"action"`
	NewID  string `json:"newId,omitempty"`
}

// BundleImportRequest is the body of both import endpoints. Decisions are
// keyed by "<type>/<bundle id>"; Secrets by manifest secret ref.
type BundleImportRequest struct {
	Bundle    Bundle                          `json:"bundle"`
	Target    BundleImportTarget              `json:"target"`
	Decisions map[string]BundleImportDecision `json:"decisions,omitempty"`
	Secrets   map[string]string               `json:"secrets,omitempty"`
}

// BundleImportItem is the preview line of one bundle asset.
type BundleImportItem struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// TargetID is the ID the asset gets (or is mapped to) in the target. MCP
	// servers use their key; StoredID is then the MCP server row ID.
	TargetID string   `json:"targetId"`
	StoredID string   `json:"storedId,omitempty"`
	Status   string   `json:"status"`
	Reasons  []string `json:"reasons"`
}

// BundleImportSecret reports whether a bundle secret was provided.
type BundleImportSecret struct {
	BundleSecretRef
	Provided bool `json:"provided"`
}

// BundleImportPlan is the preview result. Writes holds what a commit writes;
// it is never serialized.
type BundleImportPlan struct {
	Items        []BundleImportItem   `json:"items"`
	Secrets      []BundleImportSecret `json:"secrets"`
	Requirements []BundleRequirement  `json:"requirements"`
	Warnings     []string             `json:"warnings"`
	OK           bool                 `json:"ok"`
	Writes       BundleImportWrites   `json:"-"`
}

// BundleImportResultItem is one asset written or skipped by a commit.
type BundleImportResultItem struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	TargetID string `json:"targetId"`
	StoredID string `json:"storedId,omitempty"`
	// RevisionID is the definition revision holding the overwritten content.
	RevisionID string `json:"revisionId,omitempty"`
}

// BundleImportResult is the commit response.
type BundleImportResult struct {
	Created      []BundleImportResultItem `json:"created"`
	Overwritten  []BundleImportResultItem `json:"overwritten"`
	Skipped      []BundleImportResultItem `json:"skipped"`
	Requirements []BundleRequirement      `json:"requirements"`
	Warnings     []string                 `json:"warnings"`
}

// BundleImportFile is one binary file to write for a skill or MCP server.
type BundleImportFile struct {
	Path    string
	Content []byte
	Mode    uint32
}

// BundleImportWrite is one asset to write. Ref is the bundle asset;
// Overwrite marks an existing target asset (Previous) that gets replaced.
type BundleImportWrite[T any] struct {
	Ref       BundleItemRef
	Def       T
	Overwrite bool
	Previous  T
	Files     []BundleImportFile
}

// BundleImportWrites lists the writes in commit order: MCP servers, sandboxes,
// rules, skills, agents, then LOOPs with nested LOOPs before their parents.
type BundleImportWrites struct {
	MCPServers []BundleImportWrite[MCPServerDefinition]
	Sandboxes  []BundleImportWrite[SandboxProfile]
	Rules      []BundleImportWrite[RuleDefinition]
	Skills     []BundleImportWrite[SkillDefinition]
	Agents     []BundleImportWrite[AgentDefinition]
	Workflows  []BundleImportWrite[WorkflowDefinition]
}

// BundleTargetAsset is an asset that already exists in the target. For MCP
// servers it is the server with the key in the target MCP scope.
type BundleTargetAsset struct {
	ID        string // stored ID
	ProjectID string
	// Writable: the caller may overwrite it.
	Writable bool
	// Definition is the stored definition (the *Definition type of the
	// asset), used as Previous of an overwrite.
	Definition any
	// Shared: the stored asset is shared with other projects.
	Shared bool
	// FileBytes is the total size of the stored skill/MCP files an overwrite
	// replaces (archived with the revision).
	FileBytes int64
	// UnshareBlocker is set when the stored asset is shared and still used by
	// shared LOOPs, roles or tasks of other projects, so an overwrite that
	// would unshare it is refused (the guard of a normal save).
	UnshareBlocker string
}

// BundleTargetState is what PlanBundleImport needs to know about the target.
// All maps are keyed by bundle asset type and target ID (MCP: key).
type BundleTargetState struct {
	ProjectID string
	Shared    bool
	// MCPScope is project or personal; MCPOwner is the project ID or the
	// user ID (decimal) the MCP install IDs are computed for.
	MCPScope       string
	MCPOwner       string
	MCPOwnerUserID int64
	// Existing holds assets that collide with an ID (agents, rules, skills,
	// LOOPs: any stored row with the ID; MCP: the key in the target scope).
	Existing map[BundleItemRef]BundleTargetAsset
	// Reserved holds IDs of generic template LOOPs, roles, rules and skills.
	Reserved map[BundleItemRef]bool
	// TemplateIDs holds, for reserved roles, rules and skills, the template's
	// own spelling of the ID: templates are matched case-insensitively here
	// but exactly at run time, so references to them use this spelling.
	TemplateIDs map[BundleItemRef]string
	// Available holds references that resolve from the target project:
	// visible stored assets, template assets and MCP keys bound at run time.
	Available map[BundleItemRef]bool
	// MCPIDTaken holds MCP server IDs used by a server outside the target
	// scope or by a server with another key, so a computed install ID cannot
	// be used.
	MCPIDTaken map[string]bool
	// MCPIDAlternates maps a taken install ID to a free alternate ID the
	// caller picked for it (the same keyed alternates a market or custom
	// install uses), so a new MCP server does not fail on an ID another
	// user or project holds.
	MCPIDAlternates map[string]string
	// Executors holds the executor IDs that exist in the target.
	Executors map[string]bool
	// SandboxProfileID / AutoSelectSandbox is the sandbox imported LOOPs use;
	// SandboxError is set when none is usable.
	SandboxProfileID  string
	AutoSelectSandbox bool
	SandboxError      string
	// SandboxUnavailable is set with SandboxError when a sandbox was chosen
	// but is not available in the target project: unlike "nothing chosen",
	// it also blocks LOOPs whose sandbox travels in the bundle.
	SandboxUnavailable bool
	// KeepBundledSandbox is BundleImportTarget.KeepBundledSandbox.
	KeepBundledSandbox bool
	// Invalid holds validation errors found by the caller that need I/O (for
	// example the executor model rules of a role save).
	Invalid map[BundleItemRef]string
}

// bundleMCPKeyPattern is the stricter check for MCP keys: a key is part of
// the install ID, so it must already be in NormalizeMCPKey form. Other assets
// take any ID a normal save accepts (ValidateResourceID).
var bundleMCPKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_\-]{0,63}$`)

// validBundleTargetID applies the ID check of a normal save to an imported or
// renamed asset; MCP keys must also be normalized, so a key that differs only
// by case or punctuation cannot sit next to the server it resolves to.
func validBundleTargetID(assetType, id string) bool {
	if assetType == BundleAssetMCP {
		return id != "" && id == NormalizeMCPKey(id) && bundleMCPKeyPattern.MatchString(id)
	}
	return id != "" && ValidateResourceID(id) == nil && !bundleRefSuffixID(assetType, id)
}

// bundleRefSuffixID reports a rule or skill ID that a role could not
// reference: a role save strips ".md" from its rule and skill references
// (normalizeRefs), so the stored reference would name another ID.
func bundleRefSuffixID(assetType, id string) bool {
	return (assetType == BundleAssetRule || assetType == BundleAssetSkill) && strings.HasSuffix(id, ".md")
}

// BundleLimitError reports a bundle with more assets or files than an import
// accepts; export applies the same check so it never produces such a bundle.
func BundleLimitError(b Bundle) string {
	a := b.Assets
	artifacts := bundleArtifactsOverLimit(a)
	switch {
	case len(a.Workflows)+len(a.Agents)+len(a.Rules)+len(a.Skills)+len(a.MCPServers)+len(a.Sandboxes) > BundleImportMaxAssets,
		len(b.Manifest.Assets) > BundleImportMaxAssets:
		return fmt.Sprintf("the bundle has more than %d assets", BundleImportMaxAssets)
	case len(b.Files)+bundleInlineSkillFiles(a) > BundleImportMaxFiles, len(b.Manifest.Files) > BundleImportMaxFiles:
		return fmt.Sprintf("the bundle has more than %d files", BundleImportMaxFiles)
	case bundleWorkflowParts(a) > BundleImportMaxWorkflowParts:
		return bundleWorkflowPartsMessage
	case bundleCollectionItems(b) > BundleImportMaxCollectionItems:
		return bundleCollectionItemsMessage
	case artifacts != "":
		return artifacts
	case len(b.Manifest.Secrets) > BundleImportMaxEntries:
		return fmt.Sprintf("the bundle declares more than %d secrets", BundleImportMaxEntries)
	case len(b.Manifest.Requirements) > BundleImportMaxEntries:
		return fmt.Sprintf("the bundle declares more than %d requirements", BundleImportMaxEntries)
	}
	return ""
}

// bundleArtifactsOverLimit names the first role or LOOP that declares more
// than BundleImportMaxArtifactsPerOwner artifacts on one role or LOOP node.
func bundleArtifactsOverLimit(a BundleAssets) string {
	for _, agent := range a.Agents {
		if len(agent.ArtifactOutputs) > BundleImportMaxArtifactsPerOwner {
			return fmt.Sprintf("role %s declares more than %d artifacts", bundleQuote(agent.ID), BundleImportMaxArtifactsPerOwner)
		}
	}
	for _, wf := range a.Workflows {
		for _, node := range wf.Nodes {
			if len(node.ArtifactOutputs) > BundleImportMaxArtifactsPerOwner {
				return fmt.Sprintf("a node of LOOP %s declares more than %d artifacts", bundleQuote(wf.ID), BundleImportMaxArtifactsPerOwner)
			}
		}
	}
	return ""
}

var bundleCollectionItemsMessage = fmt.Sprintf("the bundle has more than %d list items and map entries in total", BundleImportMaxCollectionItems)

var bundleWorkflowPartsMessage = fmt.Sprintf("the LOOPs of the bundle have more than %d nodes and edges in total", BundleImportMaxWorkflowParts)

func bundleWorkflowParts(a BundleAssets) int {
	n := 0
	for _, wf := range a.Workflows {
		n += len(wf.Nodes) + len(wf.Edges)
	}
	return n
}

func bundleInlineSkillFiles(a BundleAssets) int {
	n := 0
	for _, skill := range a.Skills {
		n += len(skill.Files)
	}
	return n
}

// BundleMCPSizeError rejects an imported MCP server whose URL or command
// (with its arguments) is longer than an import accepts, before the plan
// derives requirement text from them.
func BundleMCPSizeError(b Bundle) string {
	for _, v := range b.Assets.MCPServers {
		if len(v.URL) > BundleImportMaxMCPURLBytes {
			return fmt.Sprintf("the URL of MCP server %s exceeds %d bytes", bundleQuote(BundleMCPID(v)), BundleImportMaxMCPURLBytes)
		}
		n := len(v.Command)
		for _, arg := range v.Args {
			n += len(arg) + 1
		}
		if n > BundleImportMaxMCPCommandBytes {
			return fmt.Sprintf("the command and arguments of MCP server %s exceed %d bytes", bundleQuote(BundleMCPID(v)), BundleImportMaxMCPCommandBytes)
		}
	}
	return ""
}

// BundleIDError rejects asset IDs with surrounding whitespace: references
// are matched after trimming, so such an asset could never be found again.
func BundleIDError(b Bundle) string {
	var bad []string
	for ref := range bundleAssetIndex(b.Assets) {
		if ref.ID != strings.TrimSpace(ref.ID) {
			bad = append(bad, ref.Type+" "+bundleQuote(ref.ID))
		}
	}
	if len(bad) == 0 {
		return ""
	}
	sort.Strings(bad)
	return "asset IDs must not start or end with spaces: " + strings.Join(bad, ", ")
}

// BundleManifestError rejects a manifest whose entries an import could not
// map to exactly one asset or file, before any file content is decoded:
// duplicate asset or file entries, or file entries that share one content
// key (each would be decoded, hashed and planned again), file entries of assets that are not in the bundle or cannot hold
// files, files over the per-file or per-asset size limits of a skill or MCP
// upload (declared size or encoded length), and more files per skill (inline
// files included) or MCP server than an upload accepts.
func BundleManifestError(b Bundle) string {
	assets := bundleAssetIndex(b.Assets)
	seenAssets := make(map[BundleItemRef]bool, len(b.Manifest.Assets))
	for _, ref := range b.Manifest.Assets {
		key := BundleItemRef{Type: ref.Type, ID: ref.ID}
		if seenAssets[key] {
			return fmt.Sprintf("manifest.assets lists %s more than once", key)
		}
		seenAssets[key] = true
	}
	type fileKey struct{ typ, id, path string }
	seenFiles := make(map[fileKey]bool, len(b.Manifest.Files))
	seenContent := make(map[string]fileKey, len(b.Manifest.Files))
	totals := map[BundleItemRef]int64{}
	// A skill's inline files count toward its file limit, as on a skill save.
	counts := map[BundleItemRef]int{}
	for _, v := range b.Assets.Skills {
		counts[BundleItemRef{Type: BundleAssetSkill, ID: v.ID}] += len(v.Files)
	}
	for _, f := range b.Manifest.Files {
		ref := BundleItemRef{Type: f.AssetType, ID: f.AssetID}
		var fileLimit, totalLimit int64
		var countLimit int
		switch f.AssetType {
		case BundleAssetSkill:
			fileLimit, totalLimit, countLimit = SkillFileMaxBytes, SkillTotalMaxBytes, SkillMaxFileCount
		case BundleAssetMCP:
			fileLimit, totalLimit, countLimit = MCPFileMaxBytes, MCPTotalMaxBytes, MCPMaxFileCount
		default:
			return fmt.Sprintf("manifest.files entry %s %q: only skills and MCP servers carry files", ref, f.Path)
		}
		if _, ok := assets[ref]; !ok {
			return fmt.Sprintf("manifest.files entry %q belongs to %s, which is not in the bundle", f.Path, ref)
		}
		key := fileKey{f.AssetType, f.AssetID, f.Path}
		if seenFiles[key] {
			return fmt.Sprintf("manifest.files lists %s %q more than once", ref, f.Path)
		}
		seenFiles[key] = true
		// Distinct entries can still name one Bundle.Files key (an ID or a
		// path with "/": skill a/b + c and skill a + b/c); each would decode
		// its own copy of the same content.
		contentKey := BundleFileKey(f.AssetType, f.AssetID, f.Path)
		if other, shared := seenContent[contentKey]; shared {
			return fmt.Sprintf("manifest.files entries %s %q and %s %q share the content key %q",
				BundleItemRef{Type: other.typ, ID: other.id}, other.path, ref, f.Path, contentKey)
		}
		seenContent[contentKey] = key
		encoded := int64(len(b.Files[contentKey]))
		if f.Size < 0 || f.Size > fileLimit || encoded > BundleBase64Size(fileLimit) {
			return fmt.Sprintf("file %q of %s exceeds %d bytes", f.Path, ref, fileLimit)
		}
		totals[ref] += f.Size
		if totals[ref] > totalLimit {
			return fmt.Sprintf("the files of %s exceed %d bytes in total", ref, totalLimit)
		}
		counts[ref]++
		if counts[ref] > countLimit {
			return fmt.Sprintf("%s has more than %d files", ref, countLimit)
		}
	}
	return ""
}

// BundleDecisionKey is the Decisions key of a bundle asset.
func BundleDecisionKey(ref BundleItemRef) string { return ref.Type + "/" + ref.ID }

// BundleImportCandidates lists every target ID the plan may look up: each
// bundle asset, each rename target and each reference to an asset outside
// the bundle. Callers read the target state for exactly these refs.
func BundleImportCandidates(b Bundle, decisions map[string]BundleImportDecision) []BundleItemRef {
	seen := map[BundleItemRef]bool{}
	var out []BundleItemRef
	add := func(ref BundleItemRef) {
		ref.ID = strings.TrimSpace(ref.ID)
		if ref.ID == "" || seen[ref] {
			return
		}
		seen[ref] = true
		out = append(out, ref)
	}
	index := bundleAssetIndex(canonicalBundleRefs(b.Assets))
	for _, ref := range sortedBundleRefs(index) {
		add(ref)
		if d, ok := decisions[BundleDecisionKey(ref)]; ok && d.Action == BundleActionRename {
			add(BundleItemRef{ref.Type, bundleRenameID(ref.Type, d.NewID)})
		}
		for _, dep := range bundleAssetRefs(index[ref]) {
			if _, in := index[dep]; !in {
				add(dep)
			}
		}
	}
	return out
}

func bundleRenameID(assetType, id string) string {
	id = strings.TrimSpace(id)
	if assetType == BundleAssetMCP {
		return NormalizeMCPKey(id)
	}
	return id
}

// bundleAssetRefs lists the catalog references of one bundle asset: node
// roles and nested LOOPs, role rules/skills/MCP keys, rule LOOP bindings.
func bundleAssetRefs(asset any) []BundleItemRef {
	var out []BundleItemRef
	switch v := asset.(type) {
	case WorkflowDefinition:
		for _, node := range v.Nodes {
			if ref, ok := bundleNodeRef(node); ok {
				out = append(out, ref)
			}
		}
		if ref, ok := bundleWorkflowSandboxRef(v); ok {
			out = append(out, ref)
		}
	case AgentDefinition:
		for _, id := range v.Rules {
			out = append(out, BundleItemRef{BundleAssetRule, strings.TrimSpace(id)})
		}
		for _, id := range v.Skills {
			out = append(out, BundleItemRef{BundleAssetSkill, strings.TrimSpace(id)})
		}
		for _, key := range v.MCPServers {
			out = append(out, BundleItemRef{BundleAssetMCP, strings.TrimSpace(key)})
		}
	case RuleDefinition:
		if !v.Global {
			break // a rule save drops the bindings of a non-global rule
		}
		for _, id := range v.WorkflowIDs {
			out = append(out, BundleItemRef{BundleAssetWorkflow, strings.TrimSpace(id)})
		}
	}
	return out
}

// bundleWorkflowSandboxRef is the fixed sandbox a bundled LOOP references.
// Export keeps the reference only when the sandbox travels in the bundle
// (sanitizeWorkflowForBundle), and import sanitizes the same way.
func bundleWorkflowSandboxRef(wf WorkflowDefinition) (BundleItemRef, bool) {
	id := strings.TrimSpace(wf.SandboxProfileID)
	if id == "" || wf.AutoSelectSandbox {
		return BundleItemRef{}, false
	}
	return BundleItemRef{BundleAssetSandbox, id}, true
}

func bundleNodeRef(node WorkflowNode) (BundleItemRef, bool) {
	switch {
	case node.Type == "sop" && strings.TrimSpace(node.SOPWorkflowID) != "":
		return BundleItemRef{BundleAssetWorkflow, strings.TrimSpace(node.SOPWorkflowID)}, true
	case strings.TrimSpace(node.AgentID) != "" && !IsPreviewBuildAgent(node.AgentID):
		return BundleItemRef{BundleAssetAgent, strings.TrimSpace(node.AgentID)}, true
	}
	return BundleItemRef{}, false
}

// RemapBundleIDs rewrites every catalog reference inside the bundle assets
// with ids (bundle ref -> target ID). References to assets not in ids stay
// as they are. Fields covered: WorkflowNode.AgentID, WorkflowNode.SOPWorkflowID,
// WorkflowDefinition.SandboxProfileID, AgentDefinition.Rules/Skills/MCPServers
// and RuleDefinition.WorkflowIDs. Keep this list in sync when the domain gains a new reference field.
func RemapBundleIDs(a BundleAssets, ids map[BundleItemRef]string) BundleAssets {
	return remapBundleRefs(a, func(t, id string) string {
		if to, ok := ids[BundleItemRef{t, strings.TrimSpace(id)}]; ok {
			return to
		}
		return id
	}, true)
}

// canonicalBundleRefs rewrites each reference that matches no bundle asset
// exactly but matches exactly one bundle asset of its type ignoring case (MCP:
// by normalized key) to that asset's spelling. The source catalog resolved it
// through the case-insensitive ID columns, so it means the bundled asset.
// Asset IDs are not changed.
func canonicalBundleRefs(a BundleAssets) BundleAssets {
	index := bundleAssetIndex(a)
	folded := map[BundleItemRef][]string{}
	for ref := range index {
		key := bundleFoldedRef(ref)
		folded[key] = append(folded[key], ref.ID)
	}
	changed := false
	remap := func(t, id string) string {
		ref := BundleItemRef{t, strings.TrimSpace(id)}
		if _, exact := index[ref]; exact || ref.ID == "" {
			return id
		}
		if ids := folded[bundleFoldedRef(ref)]; len(ids) == 1 {
			changed = true
			return ids[0]
		}
		return id
	}
	out := remapBundleRefs(a, remap, false)
	if !changed {
		return a
	}
	return out
}

func bundleFoldedRef(ref BundleItemRef) BundleItemRef {
	if ref.Type == BundleAssetMCP {
		return BundleItemRef{ref.Type, NormalizeMCPKey(ref.ID)}
	}
	return BundleItemRef{ref.Type, strings.ToLower(strings.TrimSpace(ref.ID))}
}

// remapBundleRefs applies remap to every reference field listed on
// RemapBundleIDs, and to the asset IDs themselves when ids is set.
func remapBundleRefs(a BundleAssets, remap func(t, id string) string, ids bool) BundleAssets {
	out := cloneBundleValue(a)
	list := func(t string, values []string) []string {
		if values == nil {
			return nil
		}
		res := make([]string, 0, len(values))
		seen := map[string]bool{}
		for _, v := range values {
			v = remap(t, v)
			if !seen[v] {
				seen[v] = true
				res = append(res, v)
			}
		}
		return res
	}
	for i := range out.Workflows {
		wf := &out.Workflows[i]
		if ids {
			wf.ID = remap(BundleAssetWorkflow, wf.ID)
		}
		for j := range wf.Nodes {
			node := &wf.Nodes[j]
			if ref, ok := bundleNodeRef(*node); ok {
				if ref.Type == BundleAssetWorkflow {
					node.SOPWorkflowID = remap(ref.Type, ref.ID)
				} else {
					node.AgentID = remap(ref.Type, ref.ID)
				}
			}
		}
		if ref, ok := bundleWorkflowSandboxRef(*wf); ok {
			wf.SandboxProfileID = remap(ref.Type, ref.ID)
		}
	}
	for i := range out.Agents {
		agent := &out.Agents[i]
		if ids {
			agent.ID = remap(BundleAssetAgent, agent.ID)
		}
		agent.Rules = list(BundleAssetRule, agent.Rules)
		agent.Skills = list(BundleAssetSkill, agent.Skills)
		remapBundleHookMatchers(agent, remap)
		agent.MCPServers = list(BundleAssetMCP, agent.MCPServers)
	}
	for i := range out.Rules {
		if ids {
			out.Rules[i].ID = remap(BundleAssetRule, out.Rules[i].ID)
		}
		out.Rules[i].WorkflowIDs = list(BundleAssetWorkflow, out.Rules[i].WorkflowIDs)
	}
	if !ids {
		return out
	}
	for i := range out.Skills {
		out.Skills[i].ID = remap(BundleAssetSkill, out.Skills[i].ID)
	}
	for i := range out.MCPServers {
		key := remap(BundleAssetMCP, out.MCPServers[i].ID)
		out.MCPServers[i].ID, out.MCPServers[i].Key = key, key
	}
	for i := range out.Sandboxes {
		out.Sandboxes[i].ID = remap(BundleAssetSandbox, out.Sandboxes[i].ID)
	}
	return out
}

// remapBundleHookMatchers rewrites the MCP tool names in the role's hook
// matchers (mcp__<key>__<tool>) for every MCP server of the role whose key
// the remap changes, so a renamed MCP keeps matching its hooks. All keys are
// replaced in one pass, so a swap of two keys does not chain.
func remapBundleHookMatchers(agent *AgentDefinition, remap func(t, id string) string) {
	if len(agent.Hooks) == 0 {
		return
	}
	var pairs []string
	seen := map[string]bool{}
	for _, raw := range agent.MCPServers {
		from := strings.TrimSpace(raw)
		to := remap(BundleAssetMCP, raw)
		if from == "" || to == "" {
			continue
		}
		for _, old := range []string{from, NormalizeMCPKey(from)} {
			if old == "" || old == to || seen[old] {
				continue
			}
			seen[old] = true
			pairs = append(pairs, "mcp__"+old+"__", "mcp__"+to+"__")
		}
	}
	if len(pairs) == 0 {
		return
	}
	replacer := strings.NewReplacer(pairs...)
	for i := range agent.Hooks {
		if m := agent.Hooks[i].Matcher; strings.Contains(m, "mcp__") {
			agent.Hooks[i].Matcher = replacer.Replace(m)
		}
	}
}

// bundleHookMatcherNote reports the hook matchers of a role that the MCP
// rename of the import cannot remap: remapBundleHookMatchers rewrites only
// the literal mcp__<key>__ prefix, so a matcher that still names a renamed key
// in another form (a regex group such as mcp__(gh|jira)__.*, or a prefix such
// as mcp__gh.*) keeps the old key and may stop matching. Only the server
// segment of each mcp__ occurrence (up to the next "__") is read, once per
// matcher, and its key tokens are looked up in the rename map, so a tool name
// that repeats a key (mcp__jira__jira_get_issue) or another server's key that
// contains it (mcp__my_gh__x) is not reported.
func bundleHookMatcherNote(agent AgentDefinition, ids map[BundleItemRef]string) string {
	renames := map[string]string{}
	for _, raw := range agent.MCPServers {
		from := strings.TrimSpace(raw)
		to, ok := ids[BundleItemRef{BundleAssetMCP, from}]
		if !ok || from == "" || to == "" {
			continue
		}
		for _, old := range []string{from, NormalizeMCPKey(from)} {
			if _, seen := renames[old]; old != "" && old != to && !seen {
				renames[old] = to
			}
		}
	}
	if len(renames) == 0 {
		return ""
	}
	var matchers, keys []string
	seenMatcher, seenKey := map[string]bool{}, map[string]bool{}
	for _, h := range agent.Hooks {
		m := h.Matcher
		hit := false
		for _, key := range bundleMatcherUnremappedKeys(m, renames) {
			hit = true
			if !seenKey[key] {
				seenKey[key] = true
				keys = append(keys, bundleTruncateRunes(key, bundleMCPCredentialPartRunes)+" → "+bundleTruncateRunes(renames[key], bundleMCPCredentialPartRunes))
			}
		}
		if hit && !seenMatcher[m] {
			seenMatcher[m] = true
			matchers = append(matchers, bundleQuote(bundleTruncateRunes(m, bundleMCPCredentialPartRunes)))
		}
	}
	if len(matchers) == 0 {
		return ""
	}
	const maxListed = 5
	listed := matchers
	more := ""
	if len(listed) > maxListed {
		more = fmt.Sprintf(" and %d more", len(listed)-maxListed)
		listed = listed[:maxListed]
	}
	return fmt.Sprintf("hook matchers %s%s still refer to a renamed MCP key (%s) in a form the import cannot rewrite; check these hooks after the import",
		strings.Join(listed, ", "), more, strings.Join(keys, ", "))
}

// bundleMatcherUnremappedKeys returns the renamed keys that a matcher names
// in a server segment the literal rewrite leaves alone. The server segment
// is the text after mcp__ up to the next "__" (or the end). A segment that is
// exactly a key and is followed by "__" is the literal form, which the import
// rewrites. Any other segment is split into key tokens (letters, digits, '-'
// and '_'; other characters such as '(', '|' or '.' separate them), and each
// token that is a renamed key is returned. One pass over the matcher.
func bundleMatcherUnremappedKeys(m string, renames map[string]string) []string {
	var out []string
	for rest := m; ; {
		at := strings.Index(rest, "mcp__")
		if at < 0 {
			return out
		}
		rest = rest[at+len("mcp__"):]
		seg, literal := rest, false
		if end := strings.Index(rest, "__"); end >= 0 {
			seg, literal = rest[:end], true
			rest = rest[end:]
		} else {
			rest = ""
		}
		if _, renamed := renames[seg]; literal && renamed {
			continue
		}
		for _, tok := range strings.FieldsFunc(seg, func(r rune) bool { return !bundleMCPKeyRune(r) }) {
			if _, renamed := renames[tok]; renamed {
				out = append(out, tok)
			}
		}
	}
}

// bundleMCPKeyRune reports whether r may be part of an MCP key token in a
// hook matcher (a single '_' belongs to the key; "__" ends the segment).
func bundleMCPKeyRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_'
}

// BundleSecretBindings indexes the manifest secrets by ref. A ref declared
// more than once is bound to nothing (the planner reports it), so a bundle
// cannot point one provided value at two servers.
func BundleSecretBindings(declared []BundleSecretRef) map[string]BundleSecretRef {
	out := map[string]BundleSecretRef{}
	dup := map[string]bool{}
	for _, s := range declared {
		if _, seen := out[s.Ref]; seen {
			dup[s.Ref] = true
		}
		out[s.Ref] = s
	}
	for ref := range dup {
		delete(out, ref)
	}
	return out
}

// bundleSecretBound reports whether the manifest declares ref for exactly
// this MCP server (bundle ID), field and name.
func bundleSecretBound(bindings map[string]BundleSecretRef, ref, bundleID, field, name string) bool {
	return bundleSecretBoundTo(bindings, BundleAssetMCP, ref, bundleID, field, name)
}

// bundleSecretBoundTo is bundleSecretBound for any asset type.
func bundleSecretBoundTo(bindings map[string]BundleSecretRef, assetType, ref, bundleID, field, name string) bool {
	s, ok := bindings[ref]
	return ok && s.AssetType == assetType && s.AssetID == bundleID && s.Field == field && s.Name == name
}

// bundleSecretRefOf extracts <ref> from a ${bundle-secret:<ref>} match.
func bundleSecretRefOf(m string) string {
	return strings.TrimSuffix(strings.TrimPrefix(m, "${bundle-secret:"), "}")
}

// ResolveBundleSecrets replaces ${bundle-secret:<ref>} placeholders in the
// MCP headers and environment with the provided secrets. A placeholder is
// only resolved when the manifest declares its ref for this server (bundleID
// is the server's bundle ID), field and name. A value whose secret is missing
// or unbound is dropped and reported in missing (by ref), so no placeholder
// is ever stored and no secret moves to another server.
func ResolveBundleSecrets(server *MCPServerDefinition, bundleID string, bindings map[string]BundleSecretRef, secrets map[string]string) (missing []string) {
	missing = append(missing, resolveBundleSecretValues(BundleAssetMCP, bundleID, "headers", server.Headers, bindings, secrets)...)
	missing = append(missing, resolveBundleSecretValues(BundleAssetMCP, bundleID, "environment", server.Environment, bindings, secrets)...)
	sort.Strings(missing)
	return slices.Compact(missing) // a ref used more than once is missing once
}

// ResolveBundleSandboxSecrets is ResolveBundleSecrets for the environment of
// a bundled sandbox profile (bundleID is the sandbox's bundle ID).
func ResolveBundleSandboxSecrets(profile *SandboxProfile, bundleID string, bindings map[string]BundleSecretRef, secrets map[string]string) (missing []string) {
	missing = resolveBundleSecretValues(BundleAssetSandbox, bundleID, "environment", profile.Environment, bindings, secrets)
	sort.Strings(missing)
	return slices.Compact(missing)
}

// resolveBundleSecretValues resolves the placeholders of one field of one
// asset in place (see ResolveBundleSecrets) and returns the missing refs.
func resolveBundleSecretValues(assetType, bundleID, field string, values map[string]string, bindings map[string]BundleSecretRef, secrets map[string]string) (missing []string) {
	for name, value := range values {
		if bundleExpandedSize(value, secrets) > BundleImportMaxMCPValueBytes {
			// The planner marks the server invalid; never build the value.
			delete(values, name)
			for _, m := range bundleSecretPlaceholder.FindAllString(value, -1) {
				missing = append(missing, bundleSecretRefOf(m))
			}
			continue
		}
		unresolved := false
		out := bundleSecretPlaceholder.ReplaceAllStringFunc(value, func(m string) string {
			ref := bundleSecretRefOf(m)
			if v, ok := secrets[ref]; ok && v != "" && bundleSecretBoundTo(bindings, assetType, ref, bundleID, field, name) {
				return v
			}
			unresolved = true
			missing = append(missing, ref)
			return ""
		})
		if leftover := bundleUnresolvablePlaceholders(out); len(leftover) > 0 {
			// A placeholder the pattern does not accept (a hand-made
			// ref with characters outside it) is never resolved:
			// report it as missing too, never store it.
			missing = append(missing, leftover...)
			unresolved = true
		}
		if unresolved {
			delete(values, name)
			continue
		}
		values[name] = out
	}
	return missing
}

// bundleLoosePlaceholder finds any ${bundle-secret:...} text, also one whose
// ref the placeholder pattern does not accept or that has no closing brace.
var bundleLoosePlaceholder = regexp.MustCompile(`\$\{bundle-secret:([^}]*)\}?`)

// bundleUnresolvablePlaceholders lists, by ref (truncated for messages), the
// ${bundle-secret: text left in value after the valid placeholders were
// replaced; "(empty)" stands for an empty ref.
func bundleUnresolvablePlaceholders(value string) []string {
	if !strings.Contains(value, "${bundle-secret:") {
		return nil
	}
	var out []string
	for _, m := range bundleLoosePlaceholder.FindAllStringSubmatch(value, -1) {
		ref := m[1]
		if ref == "" {
			ref = "(empty)"
		}
		out = append(out, bundleTruncateRunes(ref, bundleMCPCredentialPartRunes))
	}
	return out
}

// unboundBundleSecrets lists the placeholders of a bundle MCP server that the
// manifest does not declare for this server, field and name.
func unboundBundleSecrets(server MCPServerDefinition, bindings map[string]BundleSecretRef) []string {
	var out []string
	check := func(field string, values map[string]string) {
		for name, value := range values {
			for _, m := range bundleSecretPlaceholder.FindAllString(value, -1) {
				if ref := bundleSecretRefOf(m); !bundleSecretBound(bindings, ref, server.ID, field, name) {
					out = append(out, fmt.Sprintf("%s.%s uses secret %s", field, name, ref))
				}
			}
		}
	}
	check("headers", server.Headers)
	check("environment", server.Environment)
	sort.Strings(out)
	return slices.Compact(out)
}

// unboundBundleSandboxSecrets is unboundBundleSecrets for the environment of
// a bundled sandbox profile.
func unboundBundleSandboxSecrets(profile SandboxProfile, bindings map[string]BundleSecretRef) []string {
	var out []string
	for name, value := range profile.Environment {
		for _, m := range bundleSecretPlaceholder.FindAllString(value, -1) {
			if ref := bundleSecretRefOf(m); !bundleSecretBoundTo(bindings, BundleAssetSandbox, ref, profile.ID, "environment", name) {
				out = append(out, fmt.Sprintf("environment.%s uses secret %s", name, ref))
			}
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

type bundlePlanner struct {
	b         Bundle
	state     BundleTargetState
	decisions map[string]BundleImportDecision
	index     map[BundleItemRef]any
	items     map[BundleItemRef]*BundleImportItem
	targets   map[BundleItemRef]string
	bindings  map[string]BundleSecretRef
	dupRefs   map[string]bool
	secrets   map[string]string
	// notes are reasons writes adds to an item after classification (an
	// overwrite that drops target settings the bundle cannot carry).
	notes map[BundleItemRef][]string
}

// PlanBundleImport classifies every asset of a verified bundle against the
// target, applies the decisions, remaps references, resolves secrets and
// lists what a commit writes. It does no I/O.
func PlanBundleImport(b Bundle, state BundleTargetState, decisions map[string]BundleImportDecision, secrets map[string]string) BundleImportPlan {
	warnings, _ := BundleImportWarnings(context.Background(), b)
	return PlanBundleImportWithWarnings(b, state, decisions, secrets, warnings)
}

// PlanBundleImportWithWarnings is PlanBundleImport with the secret-scan
// warnings computed by the caller (BundleImportWarnings), so a caller that
// plans more than once scans the bundle once.
func PlanBundleImportWithWarnings(b Bundle, state BundleTargetState, decisions map[string]BundleImportDecision, secrets map[string]string, warnings []string) BundleImportPlan {
	b, derived := sanitizeImportedBundle(b)
	b.Assets = canonicalBundleRefs(b.Assets)
	p := &bundlePlanner{b: b, state: state, decisions: decisions, index: bundleAssetIndex(b.Assets),
		items: map[BundleItemRef]*BundleImportItem{}, targets: map[BundleItemRef]string{},
		bindings: BundleSecretBindings(b.Manifest.Secrets), dupRefs: map[string]bool{}, secrets: secrets}
	seenRefs := map[string]bool{}
	for _, s := range b.Manifest.Secrets {
		p.dupRefs[s.Ref] = p.dupRefs[s.Ref] || seenRefs[s.Ref]
		seenRefs[s.Ref] = true
	}
	refs := sortedBundleRefs(p.index)
	for _, ref := range refs {
		p.classify(ref)
	}
	p.checkTargetIDs(refs)
	p.checkTemplateRoleSkips(refs)
	for _, ref := range refs {
		p.checkDependencies(ref)
		p.validate(ref)
	}
	p.checkWorkflowCycles(refs)

	plan := BundleImportPlan{Items: []BundleImportItem{}, Secrets: []BundleImportSecret{}, Requirements: []BundleRequirement{}, Warnings: []string{}, OK: true}
	for _, ref := range refs {
		item := p.items[ref]
		if item.Reasons == nil {
			item.Reasons = []string{}
		}
		plan.Items = append(plan.Items, *item)
		switch item.Status {
		case BundleImportConflict, BundleImportReserved, BundleImportMissing, BundleImportForbidden, BundleImportInvalid:
			plan.OK = false
		}
	}
	for _, s := range b.Manifest.Secrets {
		plan.Secrets = append(plan.Secrets, BundleImportSecret{BundleSecretRef: s, Provided: secrets[s.Ref] != ""})
	}
	manifestReqs := make([]BundleRequirement, 0, len(b.Manifest.Requirements))
	for _, req := range b.Manifest.Requirements {
		if req.AssetType == BundleAssetMCP && req.Kind == BundleRequirementMCPCredential {
			continue // derived from the server itself (sanitizeImportedBundle)
		}
		if req.AssetType == BundleAssetSandbox && req.Kind == BundleRequirementSandbox {
			continue // derived from the sandbox itself (sanitizeImportedBundle)
		}
		manifestReqs = append(manifestReqs, req)
	}
	for _, req := range mergeBundleRequirements(manifestReqs, derived) {
		ref := BundleItemRef{req.AssetType, req.AssetID}
		if !p.written(ref) || (req.Kind == BundleRequirementSandbox && req.AssetType == BundleAssetWorkflow && state.SandboxError == "") {
			continue
		}
		req.AssetID = p.targets[ref]
		plan.Requirements = append(plan.Requirements, req)
	}
	plan.Writes, plan.Requirements = p.writes(refs, secrets, plan.Requirements)
	for i := range plan.Items {
		ref := BundleItemRef{plan.Items[i].Type, plan.Items[i].ID}
		plan.Items[i].Reasons = append(plan.Items[i].Reasons, p.notes[ref]...)
	}
	plan.Warnings = append(plan.Warnings, warnings...)
	capPlanText(&plan)
	return plan
}

func (p *bundlePlanner) written(ref BundleItemRef) bool {
	item := p.items[ref]
	return item != nil && item.Status != BundleImportSkip
}

func (p *bundlePlanner) classify(ref BundleItemRef) {
	item := &BundleImportItem{Type: ref.Type, ID: ref.ID, Name: bundleAssetName(p.index[ref]), TargetID: ref.ID}
	if ref.Type == BundleAssetMCP {
		// The target scope is matched by normalized key (as at run time), so
		// an overwrite or skip maps to the normalized key.
		item.TargetID = NormalizeMCPKey(ref.ID)
	}
	p.items[ref] = item
	existing, exists := p.state.Existing[ref]
	reserved := p.state.Reserved[ref]
	d, decided := p.decisions[BundleDecisionKey(ref)]
	reason := func(format string, args ...any) { item.Reasons = append(item.Reasons, fmt.Sprintf(format, args...)) }
	switch {
	case ref.ID != strings.TrimSpace(ref.ID):
		// References match trimmed IDs, so this asset could not be found.
		item.Status = BundleImportInvalid
		reason("ID %q starts or ends with spaces", ref.ID)
	case !decided || d.Action == "":
		switch {
		case reserved:
			item.Status = BundleImportReserved
			reason("the ID belongs to a generic template; choose rename or skip")
		case exists:
			item.Status = BundleImportConflict
			reason("%s %s already exists in the target; choose skip, rename or overwrite", ref.Type, ref.ID)
		default:
			item.Status = BundleImportCreate
		}
	case d.Action == BundleActionSkip:
		item.Status = BundleImportSkip
		switch {
		case !exists && !reserved:
			item.Status = BundleImportMissing
			reason("skip needs an existing %s %s in the target", ref.Type, ref.ID)
		case !reserved && ref.Type != BundleAssetMCP && !p.state.Available[ref]:
			// MCP servers are matched in the target scope already.
			item.Status = BundleImportForbidden
			reason("the existing %s %s belongs to another project and is not shared; rename it instead", ref.Type, ref.ID)
		}
	case d.Action == BundleActionRename:
		item.Status = BundleImportRename
		newID := bundleRenameID(ref.Type, d.NewID)
		item.TargetID = newID
		to := BundleItemRef{ref.Type, newID}
		switch {
		case !validBundleTargetID(ref.Type, newID) || (ref.Type == BundleAssetMCP && newID != strings.TrimSpace(d.NewID)):
			item.Status = BundleImportInvalid
			reason("newId %q is not a valid ID", d.NewID)
		case newID == ref.ID:
			item.Status = BundleImportInvalid
			reason("newId must differ from the bundle ID")
		case p.state.Reserved[to]:
			item.Status = BundleImportReserved
			reason("newId %s belongs to a generic template", newID)
		default:
			if _, taken := p.state.Existing[to]; taken {
				item.Status = BundleImportConflict
				reason("newId %s already exists in the target", newID)
			}
		}
	case d.Action == BundleActionOverwrite:
		switch {
		case reserved:
			item.Status = BundleImportReserved
			reason("a generic template cannot be overwritten; choose rename or skip")
		case !exists:
			item.Status = BundleImportCreate
		case !existing.Writable:
			item.Status = BundleImportForbidden
			reason("no write access to the existing %s %s", ref.Type, ref.ID)
		case ref.Type != BundleAssetMCP && strings.TrimSpace(existing.ProjectID) != strings.TrimSpace(p.state.ProjectID):
			item.Status = BundleImportForbidden
			reason("the existing %s %s belongs to another project; rename it instead", ref.Type, ref.ID)
		default:
			item.Status = BundleImportOverwrite
		}
	default:
		item.Status = BundleImportInvalid
		reason("unknown action %q (use skip, rename or overwrite)", d.Action)
	}
	if item.Status == BundleImportCreate {
		// A created asset keeps its bundle ID: it gets the ID check of a save.
		switch {
		case ref.Type == BundleAssetMCP && NormalizeMCPKey(ref.ID) != ref.ID && validBundleTargetID(ref.Type, NormalizeMCPKey(ref.ID)):
			item.Status = BundleImportInvalid
			reason("MCP key %q is not normalized; rename it to %q", ref.ID, NormalizeMCPKey(ref.ID))
		case bundleRefSuffixID(ref.Type, ref.ID):
			item.Status = BundleImportInvalid
			reason("a %s ID must not end in .md, which roles drop from their references; rename it", ref.Type)
		case !validBundleTargetID(ref.Type, ref.ID):
			item.Status = BundleImportInvalid
			reason("ID %q is not a valid ID; rename it", ref.ID)
		}
	}
	// A skip of a template ID resolves to the stored asset only when the
	// target project sees it; otherwise run time falls back to the template
	// (GenericRuleByID and friends).
	storedSkip := item.Status == BundleImportSkip && (!reserved || p.state.Available[ref])
	if ref.Type != BundleAssetMCP && exists && existing.ID != "" &&
		(item.Status == BundleImportOverwrite || storedSkip) {
		// The ID column compares case-insensitively, so the stored asset may
		// spell the ID differently: an overwrite keeps the stored ID and a
		// skip points references at it.
		item.TargetID = existing.ID
	} else if tid := p.state.TemplateIDs[ref]; tid != "" && reserved && item.Status == BundleImportSkip {
		// Templates match exactly at run time: point references at the
		// template's own spelling of the ID.
		item.TargetID = tid
	}
	p.targets[ref] = item.TargetID
	if ref.Type == BundleAssetMCP {
		p.setMCPStoredID(ref, item, existing, exists)
	}
}

// setMCPStoredID computes the MCP row ID before any write: the existing row
// for an overwrite, else the install ID of the target scope.
func (p *bundlePlanner) setMCPStoredID(ref BundleItemRef, item *BundleImportItem, existing BundleTargetAsset, exists bool) {
	switch item.Status {
	case BundleImportOverwrite:
		item.StoredID = existing.ID
		return
	case BundleImportSkip:
		item.StoredID = existing.ID
		return
	case BundleImportCreate, BundleImportRename:
	default:
		return
	}
	server := p.index[ref].(MCPServerDefinition)
	item.StoredID = bundleMCPInstallID(server, item.TargetID, item.Status == BundleImportRename, p.state.MCPScope, p.state.MCPOwner)
	if p.state.MCPIDTaken[item.StoredID] {
		if alt := p.state.MCPIDAlternates[item.StoredID]; alt != "" && !p.state.MCPIDTaken[alt] {
			item.StoredID = alt
			return
		}
		item.Status = BundleImportForbidden
		item.Reasons = append(item.Reasons, fmt.Sprintf("MCP ID %s is already used by another MCP server; rename the MCP key", item.StoredID))
	}
}

// bundleMCPInstallID is the row ID a new MCP server gets in the target
// scope: the market install ID for an unrenamed market server in a project,
// else the custom-install ID of its key. A personal server never keeps its
// market ID (a run ignores personal market servers), so it is a custom one.
func bundleMCPInstallID(server MCPServerDefinition, key string, renamed bool, scope, owner string) string {
	return MCPInstallID(bundleMCPInstallBase(server, key, renamed, scope), scope, owner)
}

// bundleMCPInstallBase is the MCPInstallID base of bundleMCPInstallID.
func bundleMCPInstallBase(server MCPServerDefinition, key string, renamed bool, scope string) string {
	if market := strings.TrimSpace(server.MarketID); market != "" && !renamed && scope != BundleMCPScopePersonal {
		return market
	}
	return "custom-" + key
}

// BundleImportMCPBases maps the same row IDs as BundleImportMCPIDs to the
// MCPInstallID base they were computed from, so the caller can derive
// alternate IDs for the ones already taken.
func BundleImportMCPBases(b Bundle, decisions map[string]BundleImportDecision, scope, owner string) map[string]string {
	out := map[string]string{}
	for _, server := range b.Assets.MCPServers {
		ref := BundleItemRef{BundleAssetMCP, server.ID}
		key := NormalizeMCPKey(server.ID)
		base := bundleMCPInstallBase(server, key, false, scope)
		out[MCPInstallID(base, scope, owner)] = base
		if d, ok := decisions[BundleDecisionKey(ref)]; ok && d.Action == BundleActionRename {
			key := bundleRenameID(BundleAssetMCP, d.NewID)
			base := bundleMCPInstallBase(server, key, true, scope)
			out[MCPInstallID(base, scope, owner)] = base
		}
	}
	return out
}

// BundleImportMCPIDs maps the row IDs new MCP servers of the bundle can get
// in the target scope to the MCP key that would use them, so the caller can
// report which are already taken by another server.
func BundleImportMCPIDs(b Bundle, decisions map[string]BundleImportDecision, scope, owner string) map[string]string {
	out := map[string]string{}
	for _, server := range b.Assets.MCPServers {
		ref := BundleItemRef{BundleAssetMCP, server.ID}
		key := NormalizeMCPKey(server.ID)
		out[bundleMCPInstallID(server, key, false, scope, owner)] = key
		if d, ok := decisions[BundleDecisionKey(ref)]; ok && d.Action == BundleActionRename {
			key := bundleRenameID(BundleAssetMCP, d.NewID)
			out[bundleMCPInstallID(server, key, true, scope, owner)] = key
		}
	}
	return out
}

// checkTargetIDs rejects two bundle assets that end up with one target ID,
// or two MCP servers with one row ID. IDs are compared like the
// case-insensitive ID columns, so r1 and R1 are one row.
func (p *bundlePlanner) checkTargetIDs(refs []BundleItemRef) {
	owner := map[BundleItemRef]BundleItemRef{}
	claim := func(ref BundleItemRef, kind, id string) {
		to := BundleItemRef{kind, strings.ToLower(id)}
		other, dup := owner[to]
		if !dup {
			owner[to] = ref
			return
		}
		for _, r := range []BundleItemRef{other, ref} {
			item := p.items[r]
			item.Status = BundleImportInvalid
			item.Reasons = append(item.Reasons, fmt.Sprintf("%s and %s would both be imported as %s", other.ID, ref.ID, id))
		}
	}
	for _, ref := range refs {
		if !p.written(ref) {
			continue
		}
		claim(ref, ref.Type, p.targets[ref])
		if id := p.items[ref].StoredID; ref.Type == BundleAssetMCP && id != "" {
			claim(ref, "mcp-row", id)
		}
	}
}

// resolvable reports whether a reference of a written asset resolves after
// the import: to a bundle asset (written or skipped) or to the target.
func (p *bundlePlanner) resolvable(ref BundleItemRef) bool {
	if _, in := p.index[ref]; in {
		return true
	}
	return p.state.Available[ref] || p.state.Reserved[ref]
}

func (p *bundlePlanner) checkDependencies(ref BundleItemRef) {
	item := p.items[ref]
	if !p.written(ref) {
		return
	}
	missing := func(format string, args ...any) {
		if item.Status == BundleImportCreate || item.Status == BundleImportOverwrite || item.Status == BundleImportRename {
			item.Status = BundleImportMissing
		}
		item.Reasons = append(item.Reasons, fmt.Sprintf(format, args...))
	}
	for _, dep := range bundleAssetRefs(p.index[ref]) {
		if dep.ID != "" && !p.resolvable(dep) {
			missing("%s %s is neither in the bundle nor in the target", dep.Type, dep.ID)
		}
	}
	executor := func(where, id string) {
		if id = strings.TrimSpace(id); id != "" && !p.state.Executors[id] {
			missing("%sexecutor %s does not exist in the target", where, id)
		}
	}
	switch v := p.index[ref].(type) {
	case AgentDefinition:
		executor("", v.ExecutorID)
	case WorkflowDefinition:
		for _, node := range v.Nodes {
			executor("node "+node.ID+": ", node.ExecutorID)
		}
		// A LOOP whose sandbox travels in the bundle needs no target
		// sandbox, but a chosen one that is unavailable is still refused.
		if _, bundled := bundleWorkflowSandboxRef(v); p.state.SandboxError != "" && (!bundled || p.state.SandboxUnavailable) {
			missing("%s", p.state.SandboxError)
		}
	}
}

// validate applies the checks of a normal save that do not depend on the
// rest of the bundle: an overwrite must not unshare an asset other projects
// still use, and a role must pass the role save validation.
func (p *bundlePlanner) validate(ref BundleItemRef) {
	item := p.items[ref]
	if !p.written(ref) {
		return
	}
	invalid := func(format string, args ...any) {
		if item.Status == BundleImportCreate || item.Status == BundleImportOverwrite || item.Status == BundleImportRename {
			item.Status = BundleImportInvalid
		}
		item.Reasons = append(item.Reasons, fmt.Sprintf(format, args...))
	}
	if msg := p.state.Invalid[ref]; msg != "" {
		invalid("%s", msg)
	}
	if v, ok := p.index[ref].(AgentDefinition); ok {
		if err := ValidateVerificationGates(v.Verification); err != nil {
			invalid("%s", err.Error())
		}
	}
	if v, ok := p.index[ref].(MCPServerDefinition); ok {
		for _, s := range p.b.Manifest.Secrets {
			if p.dupRefs[s.Ref] && s.AssetType == BundleAssetMCP && s.AssetID == v.ID {
				invalid("secret %s is declared more than once in the manifest", s.Ref)
			}
		}
		if msg := BundleMCPFieldsError(v); msg != "" {
			invalid("%s", msg) // the handler rejects it first; kept for direct callers
		} else if msg := bundleMCPExpandedError(v, p.secrets); msg != "" {
			invalid("%s", msg)
		}
		for _, u := range unboundBundleSecrets(v, p.bindings) {
			invalid("%s, which the manifest does not declare for this MCP server, field and name", u)
		}
	}
	if v, ok := p.index[ref].(RuleDefinition); ok && strings.TrimSpace(v.Name) == "" {
		invalid("name is required") // as on a rule save
	}
	if v, ok := p.index[ref].(SandboxProfile); ok {
		for _, s := range p.b.Manifest.Secrets {
			if p.dupRefs[s.Ref] && s.AssetType == BundleAssetSandbox && s.AssetID == v.ID {
				invalid("secret %s is declared more than once in the manifest", s.Ref)
			}
		}
		if strings.TrimSpace(v.Name) == "" {
			invalid("name is required") // as on a sandbox save
		}
		if msg := BundleSandboxSizeError(v); msg != "" {
			invalid("%s", msg) // the handler rejects it first; kept for direct callers
		} else if msg := bundleSandboxExpandedError(v, p.secrets); msg != "" {
			invalid("%s", msg)
		}
		if err := ValidateSandboxAssets(v); err != nil {
			invalid("%s", err.Error())
		}
		for _, u := range unboundBundleSandboxSecrets(v, p.bindings) {
			invalid("%s, which the manifest does not declare for this sandbox, field and name", u)
		}
	}
	if v, ok := p.index[ref].(SkillDefinition); ok {
		if strings.TrimSpace(v.Name) == "" {
			invalid("name is required") // as on a skill save
		}
		if msg := p.inlineSkillFilesError(ref, v); msg != "" {
			invalid("%s", msg)
		}
	}
	if item.Status == BundleImportOverwrite {
		p.checkOverwriteSource(ref, item)
	}
	if item.Status == BundleImportOverwrite && p.state.Existing[ref].FileBytes > BundleImportMaxArchivedFileBytes {
		invalid("the existing %s %s has %d bytes of files, more than the %d an overwrite can keep in its revision; rename it instead",
			ref.Type, ref.ID, p.state.Existing[ref].FileBytes, BundleImportMaxArchivedFileBytes)
	}
	if item.Status != BundleImportOverwrite || ref.Type == BundleAssetMCP || p.state.Shared {
		return
	}
	if existing := p.state.Existing[ref]; existing.Shared && existing.UnshareBlocker != "" {
		item.Status = BundleImportForbidden
		item.Reasons = append(item.Reasons, fmt.Sprintf("overwriting would unshare %s %s: %s; import with target.shared or rename it", ref.Type, ref.ID, existing.UnshareBlocker))
	}
}

// checkOverwriteSource refuses an overwrite of a read-only installed asset:
// a skill installed from a market source, or a market MCP server replaced by
// a server that is not the same market item.
func (p *bundlePlanner) checkOverwriteSource(ref BundleItemRef, item *BundleImportItem) {
	forbid := func(format string, args ...any) {
		item.Status = BundleImportForbidden
		item.Reasons = append(item.Reasons, fmt.Sprintf(format, args...))
	}
	switch old := p.state.Existing[ref].Definition.(type) {
	case SkillDefinition:
		if old.Source != nil {
			forbid("the existing skill %s was installed from %s and is read-only; choose skip or rename", ref.ID, old.Source.Provider)
		}
	case MCPServerDefinition:
		v, _ := p.index[ref].(MCPServerDefinition)
		if strings.TrimSpace(old.MarketID) != "" && !p.sameMCPMarketItem(old, v) {
			forbid("the existing MCP server %s is the market install %s; only the same market server can overwrite it, so choose skip or rename", ref.ID, old.MarketID)
		}
	}
}

// sameMCPMarketItem reports whether a bundle server (whose marketId the
// caller verified against the market catalog) is the market item an existing
// project server was installed from.
func (p *bundlePlanner) sameMCPMarketItem(old, v MCPServerDefinition) bool {
	market := strings.TrimSpace(v.MarketID)
	return market != "" && market == strings.TrimSpace(old.MarketID) && p.state.MCPScope != BundleMCPScopePersonal
}

// keepMCPMarketID reports whether a written MCP server keeps its marketId: a
// project create under the market install ID, or an overwrite of the same
// market install (which keeps its market row ID). A personal or renamed
// server is a custom one.
func (p *bundlePlanner) keepMCPMarketID(ref BundleItemRef, v MCPServerDefinition) bool {
	if p.state.MCPScope == BundleMCPScopePersonal {
		return false
	}
	switch p.items[ref].Status {
	case BundleImportCreate:
		return true
	case BundleImportOverwrite:
		old, _ := p.state.Existing[ref].Definition.(MCPServerDefinition)
		return p.sameMCPMarketItem(old, v)
	}
	return false
}

// inlineSkillFilesError applies the checks of the skill file writers to the
// inline files of a bundle skill: relative paths, per-file and total size and
// the file count (inline and binary files together, no path twice).
func (p *bundlePlanner) inlineSkillFilesError(ref BundleItemRef, v SkillDefinition) string {
	if len(v.Files) == 0 {
		return ""
	}
	paths := map[string]bool{}
	var total int64
	count := 0
	for _, f := range p.b.Manifest.Files {
		if f.AssetType == ref.Type && f.AssetID == ref.ID {
			paths[f.Path] = true
			total += f.Size
			count++
		}
	}
	names := make([]string, 0, len(v.Files))
	for name := range v.Files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := ValidateRelativeFilePath(name); err != nil {
			return "inline file: " + err.Error()
		}
		if paths[name] {
			return fmt.Sprintf("inline file %s is also a binary file of the skill", name)
		}
		size := int64(len(v.Files[name]))
		if size > SkillFileMaxBytes {
			return fmt.Sprintf("inline file %s exceeds the %d byte limit", name, SkillFileMaxBytes)
		}
		total += size
		count++
	}
	switch {
	case count > SkillMaxFileCount:
		return fmt.Sprintf("the skill has more than %d files", SkillMaxFileCount)
	case total > SkillTotalMaxBytes:
		return fmt.Sprintf("the skill files exceed %d bytes in total", SkillTotalMaxBytes)
	}
	return ""
}

// checkTemplateRoleSkips refuses skip for a role that exists only as a
// generic template when a written LOOP of the import uses it: a LOOP save
// accepts stored roles only, so the LOOP could never be written.
func (p *bundlePlanner) checkTemplateRoleSkips(refs []BundleItemRef) {
	for _, ref := range refs {
		if ref.Type != BundleAssetWorkflow || !p.written(ref) {
			continue
		}
		for _, dep := range bundleAssetRefs(p.index[ref]) {
			item := p.items[dep]
			if dep.Type != BundleAssetAgent || item == nil || item.Status != BundleImportSkip ||
				!p.state.Reserved[dep] || p.state.Available[dep] {
				continue
			}
			item.Status = BundleImportInvalid
			item.Reasons = append(item.Reasons, fmt.Sprintf(
				"role %s exists only as a generic template, which LOOP %s cannot use; choose rename to import the role", dep.ID, ref.ID))
		}
	}
}

// checkWorkflowCycles marks nested LOOP cycles among the written LOOPs.
func (p *bundlePlanner) checkWorkflowCycles(refs []BundleItemRef) {
	if _, err := p.workflowOrder(refs); err != nil {
		for _, ref := range err.cycle {
			item := p.items[ref]
			item.Status = BundleImportInvalid
			item.Reasons = append(item.Reasons, "nested LOOP cycle: "+err.path)
		}
	}
}

type bundleCycleError struct {
	cycle []BundleItemRef
	path  string
}

// workflowOrder sorts the written LOOPs so nested LOOPs come before their
// parents.
func (p *bundlePlanner) workflowOrder(refs []BundleItemRef) ([]BundleItemRef, *bundleCycleError) {
	var out []BundleItemRef
	state := map[BundleItemRef]int{} // 1 visiting, 2 done
	var stack []BundleItemRef
	var visit func(ref BundleItemRef) *bundleCycleError
	visit = func(ref BundleItemRef) *bundleCycleError {
		switch state[ref] {
		case 2:
			return nil
		case 1:
			start := 0
			for i, r := range stack {
				if r == ref {
					start = i
				}
			}
			cycle := append([]BundleItemRef{}, stack[start:]...)
			names := make([]string, 0, len(cycle)+1)
			for _, r := range cycle {
				names = append(names, r.ID)
			}
			names = append(names, ref.ID)
			return &bundleCycleError{cycle: cycle, path: strings.Join(names, " -> ")}
		}
		state[ref] = 1
		stack = append(stack, ref)
		for _, dep := range bundleAssetRefs(p.index[ref]) {
			if dep.Type != BundleAssetWorkflow || !p.written(dep) {
				continue
			}
			if err := visit(dep); err != nil {
				return err
			}
		}
		stack = stack[:len(stack)-1]
		state[ref] = 2
		out = append(out, ref)
		return nil
	}
	for _, ref := range refs {
		if ref.Type != BundleAssetWorkflow || !p.written(ref) {
			continue
		}
		if err := visit(ref); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// writes builds the remapped definitions of every written asset. It appends
// a secret requirement for every placeholder whose secret is missing.
func (p *bundlePlanner) writes(refs []BundleItemRef, secrets map[string]string, reqs []BundleRequirement) (BundleImportWrites, []BundleRequirement) {
	var w BundleImportWrites
	ids := map[BundleItemRef]string{}
	for ref, to := range p.targets {
		ids[ref] = to
	}
	for _, ref := range refs {
		for _, dep := range bundleAssetRefs(p.index[ref]) {
			if _, in := p.index[dep]; in {
				continue
			}
			// A stored asset the target project cannot see does not resolve
			// at run time: the template does, by its exact ID.
			if tid := p.state.TemplateIDs[dep]; tid != "" && !p.state.Available[dep] {
				ids[dep] = tid // a template outside the bundle
			}
		}
	}
	// Keyed by bundle ref: two bundle assets may map to one target ID (an
	// overwrite of R1 next to a skip of r1), so the target ID cannot pick the
	// definition.
	remapped := bundleAssetsBySource(p.b.Assets, RemapBundleIDs(p.b.Assets, ids))
	target := strings.TrimSpace(p.state.ProjectID)
	files := func(ref BundleItemRef) []BundleImportFile {
		var out []BundleImportFile
		for _, f := range p.b.Manifest.Files {
			if f.AssetType != ref.Type || f.AssetID != ref.ID {
				continue
			}
			raw, err := base64.StdEncoding.DecodeString(p.b.Files[BundleFileKey(f.AssetType, f.AssetID, f.Path)])
			if err != nil {
				continue // VerifyBundle rejects undecodable files first
			}
			out = append(out, BundleImportFile{Path: f.Path, Content: raw, Mode: f.Mode})
		}
		return out
	}
	previous := func(ref BundleItemRef) (any, bool) {
		if p.items[ref].Status != BundleImportOverwrite {
			return nil, false
		}
		return p.state.Existing[ref].Definition, true
	}
	for _, ref := range refs {
		if !p.written(ref) {
			continue
		}
		to := BundleItemRef{ref.Type, p.targets[ref]}
		def := remapped[ref]
		prev, overwrite := previous(ref)
		switch v := def.(type) {
		case MCPServerDefinition:
			item := p.items[ref]
			v.ID = item.StoredID
			if !p.keepMCPMarketID(ref, v) {
				v.MarketID = "" // the row ID is then a custom-install one
			}
			v.AssetID, v.ProbedTools = "", nil // per-instance, as on export
			v.Scope, v.ProjectID, v.OwnerUserID = p.state.MCPScope, "", 0
			if v.Scope == BundleMCPScopePersonal {
				v.OwnerUserID = p.state.MCPOwnerUserID
			} else {
				v.ProjectID = target
			}
			for _, secret := range ResolveBundleSecrets(&v, ref.ID, p.bindings, secrets) {
				reqs = append(reqs, BundleRequirement{Kind: BundleRequirementSecret, AssetType: BundleAssetMCP, AssetID: to.ID,
					Detail: "secret " + secret + " was not provided; configure it again"})
			}
			old, _ := prev.(MCPServerDefinition)
			w.MCPServers = append(w.MCPServers, BundleImportWrite[MCPServerDefinition]{Ref: ref, Def: v, Overwrite: overwrite, Previous: old, Files: files(ref)})
		case SandboxProfile:
			v.ProjectID, v.Shared, v.DockerfileID = target, p.state.Shared, ""
			for _, secret := range ResolveBundleSandboxSecrets(&v, ref.ID, p.bindings, secrets) {
				reqs = append(reqs, BundleRequirement{Kind: BundleRequirementSecret, AssetType: BundleAssetSandbox, AssetID: to.ID,
					Detail: "secret " + secret + " was not provided; configure the sandbox environment again"})
			}
			old, _ := prev.(SandboxProfile)
			p.noteUnshare(ref, overwrite, old.Shared)
			w.Sandboxes = append(w.Sandboxes, BundleImportWrite[SandboxProfile]{Ref: ref, Def: v, Overwrite: overwrite, Previous: old})
		case RuleDefinition:
			v.ProjectID, v.Shared = target, p.state.Shared
			v.WorkflowIDs = bundleRuleWorkflowIDs(v)
			old, _ := prev.(RuleDefinition)
			p.noteUnshare(ref, overwrite, old.Shared)
			if overwrite {
				var dropped []string
				v.WorkflowIDs, dropped = bundleKeepRuleBindings(v, old)
				if len(dropped) > 0 {
					if p.notes == nil {
						p.notes = map[BundleItemRef][]string{}
					}
					p.notes[ref] = append(p.notes[ref], fmt.Sprintf("the bundle rule is not global, so overwriting removes the target's LOOP bindings (%s); bind them again after the import",
						strings.Join(dropped, ", ")))
				}
			}
			w.Rules = append(w.Rules, BundleImportWrite[RuleDefinition]{Ref: ref, Def: v, Overwrite: overwrite, Previous: old})
		case SkillDefinition:
			v.ProjectID, v.Shared = target, p.state.Shared
			// As on a skill create: the file manifest is rebuilt from the
			// written files, and only the market update flow sets a source.
			v.FileRefs, v.Source = nil, nil
			old, _ := prev.(SkillDefinition)
			p.noteUnshare(ref, overwrite, old.Shared)
			w.Skills = append(w.Skills, BundleImportWrite[SkillDefinition]{Ref: ref, Def: v, Overwrite: overwrite, Previous: old, Files: files(ref)})
		case AgentDefinition:
			v.ProjectID, v.Shared = target, p.state.Shared
			v.ExecutionRunnerID = "" // runner bindings are not portable
			old, _ := prev.(AgentDefinition)
			p.noteUnshare(ref, overwrite, old.Shared)
			// The version counts the target's own saves, as a revision
			// restore does: the source instance's number does not apply.
			v.Version = 1
			if overwrite {
				v.Version = old.Version + 1
				reqs = append(reqs, bundleAgentOverwriteDrops(to.ID, old)...)
			}
			if src, ok := p.index[ref].(AgentDefinition); ok {
				if note := bundleHookMatcherNote(src, ids); note != "" {
					if p.notes == nil {
						p.notes = map[BundleItemRef][]string{}
					}
					p.notes[ref] = append(p.notes[ref], note)
				}
			}
			w.Agents = append(w.Agents, BundleImportWrite[AgentDefinition]{Ref: ref, Def: v, Overwrite: overwrite, Previous: old})
		}
	}
	order, _ := p.workflowOrder(refs)
	for _, ref := range order {
		v, ok := remapped[ref].(WorkflowDefinition)
		if !ok {
			continue // classify marks an asset whose ID does not remap invalid
		}
		v.ProjectID, v.Shared = target, p.state.Shared
		v.Nodes = slices.Clone(v.Nodes)
		for i := range v.Nodes {
			v.Nodes[i].ExecutionRunnerID = "" // runner bindings are not portable
		}
		// A LOOP whose sandbox travels in the bundle points at it (remapped
		// to the imported or skipped-to sandbox) unless the importer chose a
		// sandbox for the import, which wins; with KeepBundledSandbox the
		// chosen one only applies to the LOOPs without a bundled sandbox.
		chosen := p.state.SandboxProfileID != "" || p.state.AutoSelectSandbox
		if _, bundled := bundleWorkflowSandboxRef(v); !bundled || (chosen && !p.state.KeepBundledSandbox) {
			v.SandboxProfileID, v.AutoSelectSandbox = p.state.SandboxProfileID, p.state.AutoSelectSandbox
		}
		if v.AutoSelectSandbox {
			v.SandboxProfileID = ""
		}
		prev, overwrite := previous(ref)
		old, _ := prev.(WorkflowDefinition)
		p.noteUnshare(ref, overwrite, old.Shared)
		// The platform template version belongs to the source instance; a
		// new LOOP starts without one, as a LOOP save creates it.
		v.SourceTemplateVersion = 0
		if overwrite {
			v.Owner = old.Owner                                 // the target's maintainer stays in charge
			v.SourceTemplateVersion = old.SourceTemplateVersion // as the store keeps it on overwrite
			reqs = append(reqs, bundleWorkflowOverwriteDrops(p.targets[ref], old)...)
		}
		w.Workflows = append(w.Workflows, BundleImportWrite[WorkflowDefinition]{Ref: ref, Def: v, Overwrite: overwrite, Previous: old})
	}
	return w, reqs
}

// noteUnshare adds an item reason when an overwrite stops sharing a shared
// target asset (target.shared is false).
func (p *bundlePlanner) noteUnshare(ref BundleItemRef, overwrite, wasShared bool) {
	if !overwrite || !wasShared || p.state.Shared {
		return
	}
	if p.notes == nil {
		p.notes = map[BundleItemRef][]string{}
	}
	p.notes[ref] = append(p.notes[ref], "the target asset is shared and the import does not share it, so overwriting stops sharing it with other projects; import with shared to keep it shared")
}

// bundleKeepRuleBindings keeps the target rule's LOOP bindings on an
// overwrite: the export only carries bindings to LOOPs inside the bundle, so
// replacing them would silently unbind the target's own LOOPs. A global
// bundle rule gets the union (bundle bindings first); a non-global one cannot
// bind LOOPs, so the target's bindings are returned as dropped for the
// preview to report.
func bundleKeepRuleBindings(v, old RuleDefinition) (ids, dropped []string) {
	oldIDs := bundleRuleWorkflowIDs(old)
	if !v.Global {
		return v.WorkflowIDs, oldIDs
	}
	ids = slices.Clone(v.WorkflowIDs)
	seen := map[string]bool{}
	for _, id := range ids {
		seen[id] = true
	}
	for _, id := range oldIDs {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// bundleWorkflowOverwriteDrops lists the target LOOP's own settings that an
// overwrite removes because the export never carries them (approvers,
// notifications, project credentials, knowledge and runner bindings), so the
// preview shows what has to be configured again.
func bundleWorkflowOverwriteDrops(targetID string, old WorkflowDefinition) []BundleRequirement {
	req := func(kind, detail string) BundleRequirement {
		return BundleRequirement{Kind: kind, AssetType: BundleAssetWorkflow, AssetID: targetID, Detail: "overwrite removes the target's " + detail}
	}
	var reqs []BundleRequirement
	if len(old.Notifications) > 0 {
		reqs = append(reqs, req(BundleRequirementNotifications, fmt.Sprintf("%d LOOP completion notification(s)", len(old.Notifications))))
	}
	if n := len(old.ProjectCredentialIDs); n > 0 {
		reqs = append(reqs, req(BundleRequirementProjectCredential, fmt.Sprintf("%d project credential binding(s)", n)))
	}
	for _, node := range old.Nodes {
		if node.Approvers != nil && len(node.Approvers.UserIDs) > 0 {
			reqs = append(reqs, req(BundleRequirementApprovers, fmt.Sprintf("node %s: %d designated approver(s)", node.ID, len(node.Approvers.UserIDs))))
		}
		if len(node.Notifications) > 0 {
			reqs = append(reqs, req(BundleRequirementNotifications, fmt.Sprintf("node %s: %d notification(s)", node.ID, len(node.Notifications))))
		}
		if len(node.KnowledgeRefs) > 0 {
			reqs = append(reqs, req(BundleRequirementKnowledge, fmt.Sprintf("node %s: %d knowledge reference(s)", node.ID, len(node.KnowledgeRefs))))
		}
		if strings.TrimSpace(node.ExecutionRunnerID) != "" {
			reqs = append(reqs, req(BundleRequirementExecutor, "node "+node.ID+": runner binding"))
		}
	}
	return reqs
}

// bundleAgentOverwriteDrops is bundleWorkflowOverwriteDrops for a role: its
// runner binding is not portable, so an overwrite clears it.
func bundleAgentOverwriteDrops(targetID string, old AgentDefinition) []BundleRequirement {
	if strings.TrimSpace(old.ExecutionRunnerID) == "" {
		return nil
	}
	return []BundleRequirement{{Kind: BundleRequirementExecutor, AssetType: BundleAssetAgent, AssetID: targetID,
		Detail: "overwrite removes the target's runner binding"}}
}

// bundleAssetsBySource indexes the remapped assets by the bundle ref of the
// asset they were remapped from (RemapBundleIDs keeps the asset order).
func bundleAssetsBySource(src, remapped BundleAssets) map[BundleItemRef]any {
	out := map[BundleItemRef]any{}
	for i, v := range src.Workflows {
		out[BundleItemRef{BundleAssetWorkflow, v.ID}] = remapped.Workflows[i]
	}
	for i, v := range src.Agents {
		out[BundleItemRef{BundleAssetAgent, v.ID}] = remapped.Agents[i]
	}
	for i, v := range src.Rules {
		out[BundleItemRef{BundleAssetRule, v.ID}] = remapped.Rules[i]
	}
	for i, v := range src.Skills {
		out[BundleItemRef{BundleAssetSkill, v.ID}] = remapped.Skills[i]
	}
	for i, v := range src.MCPServers {
		out[BundleItemRef{BundleAssetMCP, v.ID}] = remapped.MCPServers[i]
	}
	for i, v := range src.Sandboxes {
		out[BundleItemRef{BundleAssetSandbox, v.ID}] = remapped.Sandboxes[i]
	}
	return out
}

// bundleRuleWorkflowIDs normalizes rule LOOP bindings like a rule save: only
// a global rule keeps them, trimmed and without duplicates.
func bundleRuleWorkflowIDs(v RuleDefinition) []string {
	if !v.Global {
		return nil
	}
	seen := map[string]bool{}
	ids := make([]string, 0, len(v.WorkflowIDs))
	for _, raw := range v.WorkflowIDs {
		if id := strings.TrimSpace(raw); id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids
}

// BundleImportWarnings re-runs the export secret scan on the sanitized bundle
// (import only warns). It lists at most BundleImportMaxWarnings findings and
// stops scanning once there are more; it checks ctx between assets and files.
func BundleImportWarnings(ctx context.Context, b Bundle) ([]string, error) {
	b, _ = sanitizeImportedBundle(b)
	files := map[BundleItemRef]map[string][]byte{}
	for _, f := range b.Manifest.Files {
		raw, err := base64.StdEncoding.DecodeString(b.Files[BundleFileKey(f.AssetType, f.AssetID, f.Path)])
		if err != nil {
			continue
		}
		ref := BundleItemRef{f.AssetType, f.AssetID}
		if files[ref] == nil {
			files[ref] = map[string][]byte{}
		}
		files[ref][f.Path] = raw
	}
	findings, err := scanBundleSecrets(ctx, b, files, BundleImportMaxWarnings+1)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for i, f := range findings {
		if i == BundleImportMaxWarnings {
			out = append(out, fmt.Sprintf("more possible secrets not listed: only the first %d are reported", BundleImportMaxWarnings))
			break
		}
		where := f.Field
		if f.Line > 0 {
			where += " line " + strconv.Itoa(f.Line)
		}
		out = append(out, fmt.Sprintf("possible %s in %s/%s %s", f.Kind, f.AssetType, f.AssetID, where))
	}
	return out, nil
}

// sanitizeImportedBundle applies the export sanitizers again: the bundle
// checksum is unkeyed, so a hand-edited bundle may carry project, credential,
// approver, notification or runner fields that export strips and a normal
// save would check. It returns the requirements of what was removed.
func sanitizeImportedBundle(b Bundle) (Bundle, []BundleRequirement) {
	var reqs []BundleRequirement
	assets := b.Assets
	sandboxes := map[string]bool{}
	assets.Sandboxes = make([]SandboxProfile, len(b.Assets.Sandboxes))
	for i, v := range b.Assets.Sandboxes {
		sandboxes[v.ID] = true
		// Not SanitizeSandboxForBundle: the environment already holds the
		// bundle's placeholders, which must not be wrapped again.
		v = cloneBundleValue(v)
		v.ProjectID, v.Shared, v.DockerfileID = "", false, ""
		if strings.TrimSpace(v.Driver) != SandboxDriverDocker {
			v.Dockerfile = nil
		}
		assets.Sandboxes[i] = v
		reqs = append(reqs, bundleSandboxRequirements(v)...)
	}
	if len(b.Assets.Sandboxes) == 0 {
		assets.Sandboxes = b.Assets.Sandboxes
	}
	assets.Workflows = make([]WorkflowDefinition, len(b.Assets.Workflows))
	for i, v := range b.Assets.Workflows {
		wf, r := sanitizeWorkflowForBundle(v, func(id string) bool { return sandboxes[id] })
		assets.Workflows[i] = wf
		reqs = append(reqs, r...)
	}
	assets.Agents = make([]AgentDefinition, len(b.Assets.Agents))
	for i, v := range b.Assets.Agents {
		agent, r := SanitizeAgentForBundle(v, nil)
		assets.Agents[i] = agent
		reqs = append(reqs, r...)
	}
	assets.MCPServers = make([]MCPServerDefinition, len(b.Assets.MCPServers))
	for i, v := range b.Assets.MCPServers {
		if strings.TrimSpace(v.Transport) != "http" {
			// The runtime starts a stdio server from its command; a URL
			// would only mislead the preview about where secrets go.
			v.URL = ""
		}
		assets.MCPServers[i] = v
		reqs = append(reqs, bundleMCPCredentialRequirements(v)...)
	}
	b.Assets = assets
	return b, reqs
}

// bundlePlatformSecretRef matches ${secret:NAME} as the runtime resolves it
// (any name up to the closing brace).
var bundlePlatformSecretRef = regexp.MustCompile(`\$\{secret:([^}]+)\}`)

// bundleMCPCredentialRequirements derives what an imported MCP server takes
// from the target at run time: the saved credential of its authType and the
// ${secret:NAME} platform secrets of its headers and environment. Each line
// names where the value is sent, so the preview shows that the server will
// receive a saved credential. They replace the manifest's MCP credential
// lines, which are not trusted.
func bundleMCPCredentialRequirements(v MCPServerDefinition) []BundleRequirement {
	server := bundleTruncateRunes(BundleMCPDestination(v), bundleMCPDestinationMaxRunes)
	dest := server
	script := BundleMCPHasInstallScript(v)
	if script {
		// Named after the truncation so a long command cannot hide it.
		dest += " and its install script"
	}
	req := func(detail string) BundleRequirement {
		return BundleRequirement{Kind: BundleRequirementMCPCredential, AssetType: BundleAssetMCP, AssetID: v.ID, Detail: detail}
	}
	var out []BundleRequirement
	if script {
		// This line comes first, and over the credential text cap it is the
		// only line a server keeps, so it names the server's destination too.
		out = append(out, req("installScript runs via sh -c in the run's sandbox with this server's environment (including its saved secrets) before the server starts; its secrets are also sent to "+
			server+": "+bundleInstallScriptExcerpt(v.InstallScript)))
	}
	if auth := strings.TrimSpace(v.AuthType); auth != "" {
		detail := "authType " + bundleTruncateRunes(auth, bundleMCPCredentialPartRunes)
		if kind := strings.TrimSpace(v.CredentialKind); kind != "" {
			detail += ", credentialKind " + bundleTruncateRunes(kind, bundleMCPCredentialPartRunes)
		}
		out = append(out, req(detail+": the run owner's saved credential is sent to "+dest))
	}
	// Each (field, key, secret) is listed once, and the text is built only
	// for the first BundleImportMaxMCPSecretLines of them.
	type secretUse struct{ field, name, secret string }
	seen := map[secretUse]bool{}
	lines, more := 0, 0
	for _, field := range []struct {
		name   string
		values map[string]string
	}{{"headers", v.Headers}, {"environment", v.Environment}} {
		names := make([]string, 0, len(field.values))
		for name := range field.values {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			for _, m := range bundlePlatformSecretRef.FindAllStringSubmatchIndex(field.values[name], -1) {
				use := secretUse{field.name, name, field.values[name][m[2]:m[3]]}
				if seen[use] {
					continue
				}
				seen[use] = true
				if lines == BundleImportMaxMCPSecretLines {
					more++
					continue
				}
				lines++
				out = append(out, req(fmt.Sprintf("%s.%s uses the saved secret %s, which is sent to %s",
					use.field, bundleTruncateRunes(use.name, bundleMCPCredentialPartRunes), bundleTruncateRunes(use.secret, bundleMCPCredentialPartRunes), dest)))
			}
		}
	}
	if more > 0 {
		out = append(out, req(fmt.Sprintf("%d more saved secrets are sent to %s", more, dest)))
	}
	return out
}

// bundleInstallScriptExcerpt quotes the start of an install script. When the
// script is longer than the excerpt, it says how much is shown and that the
// whole script is in the bundle.
func bundleInstallScriptExcerpt(script string) string {
	script = strings.TrimSpace(script)
	total := utf8.RuneCountInString(script)
	if total <= bundleMCPDestinationMaxRunes {
		return script
	}
	return fmt.Sprintf("%s (only the first %d of %d characters are shown; review the full installScript in the bundle before importing)",
		bundleTruncateRunes(script, bundleMCPDestinationMaxRunes), bundleMCPDestinationMaxRunes, total)
}

// bundleTruncateRunes shortens s to at most n runes, marking the cut.
func bundleTruncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}

// BundleMCPHasInstallScript reports whether the runtime runs the server's
// installScript (stdio servers only) with the server's environment.
func BundleMCPHasInstallScript(v MCPServerDefinition) bool {
	transport := strings.ToLower(strings.TrimSpace(v.Transport))
	return (transport == "" || transport == "stdio") && strings.TrimSpace(v.InstallScript) != ""
}

// BundleMCPDestination is where the runtime sends an MCP server's headers,
// environment and credential: the URL of an http server, else the command
// and arguments a stdio server is started with.
func BundleMCPDestination(v MCPServerDefinition) string {
	var dest string
	if strings.TrimSpace(v.Transport) == "http" {
		dest = strings.TrimSpace(v.URL)
	} else {
		dest = strings.TrimSpace(strings.Join(append([]string{v.Command}, v.Args...), " "))
		if dest != "" {
			dest = "the command " + dest
		}
	}
	if dest == "" {
		return "(no destination)"
	}
	return dest
}

// mergeBundleRequirements lists the manifest requirements, then the derived
// ones the manifest does not already have.
func mergeBundleRequirements(manifest, derived []BundleRequirement) []BundleRequirement {
	seen := map[BundleRequirement]bool{}
	out := make([]BundleRequirement, 0, len(manifest)+len(derived))
	for _, list := range [][]BundleRequirement{manifest, derived} {
		for _, req := range list {
			if !seen[req] {
				seen[req] = true
				out = append(out, req)
			}
		}
	}
	return out
}
