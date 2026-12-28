package domain

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Catalog bundle v1: one JSON file that carries sanitized catalog definitions
// (agents, LOOPs, rules, skills, MCP servers) plus their binary files, so they
// can move between projects and instances. See
// docs/plans/2026-12-20-catalog-bundle-import-export.md.
const (
	BundleFormatVersion = 1
	BundleKind          = "loopforge.bundle"
	// BundleMaxBytes caps the encoded bundle (the skill size limit).
	BundleMaxBytes = 64 << 20
	// BundleFileSuffix is the download name suffix: <name>.loopforge-bundle.json.
	BundleFileSuffix = ".loopforge-bundle.json"
)

// Bundle asset types. LOOPs use "workflow" to match /api/workflows.
const (
	BundleAssetAgent    = "agent"
	BundleAssetWorkflow = "workflow"
	BundleAssetRule     = "rule"
	BundleAssetSkill    = "skill"
	BundleAssetMCP      = "mcp"
	// BundleAssetSandbox is a sandbox profile (docker recipe with its build
	// context, or native environment). Added to format v1 as an optional
	// assets list (plan D4), so bundles without sandboxes keep their checksum.
	BundleAssetSandbox = "sandbox"
)

// Bundle error codes returned by the API.
const (
	BundleErrInvalidRequest = "bundle_invalid_request"
	BundleErrItemNotFound   = "bundle_item_not_found"
	BundleErrForbidden      = "bundle_forbidden"
	// BundleErrMCPFilesForbidden: the closure has MCP program files the
	// caller may read the server of but not edit.
	BundleErrMCPFilesForbidden     = "bundle_mcp_files_forbidden"
	BundleErrSecretDetected        = "bundle_secret_detected"
	BundleErrTooLarge              = "bundle_too_large"
	BundleErrConflict              = "bundle_conflict"
	BundleErrFormatUnsupported     = "bundle_format_unsupported"
	BundleErrChecksumMismatch      = "bundle_checksum_mismatch"
	BundleErrAssetChecksumMismatch = "bundle_asset_checksum_mismatch"
	// BundleErrExportFailed: a storage or encoding failure on the server;
	// the details are logged, never returned.
	BundleErrExportFailed = "bundle_export_failed"
)

// Requirement kinds: what an importer must configure before the assets run.
const (
	BundleRequirementSandbox           = "sandbox"
	BundleRequirementExecutor          = "executor"
	BundleRequirementProjectCredential = "projectCredential"
	BundleRequirementCredentialEnv     = "credentialEnv"
	BundleRequirementMCPCredential     = "mcpCredential"
	BundleRequirementApprovers         = "approvers"
	BundleRequirementKnowledge         = "knowledge"
	BundleRequirementNotifications     = "notifications"
)

// BundleAssetTypes lists the valid asset types in bundle order.
var BundleAssetTypes = []string{BundleAssetWorkflow, BundleAssetAgent, BundleAssetRule, BundleAssetSkill, BundleAssetMCP, BundleAssetSandbox}

// ValidBundleAssetType reports whether t is one of BundleAssetTypes.
func ValidBundleAssetType(t string) bool {
	for _, v := range BundleAssetTypes {
		if v == t {
			return true
		}
	}
	return false
}

// BundleItemRef names one asset by type and ID.
type BundleItemRef struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

func (r BundleItemRef) String() string { return r.Type + "/" + r.ID }

// BundleDependency is one outgoing reference of an asset. External marks a
// reference to an asset that is not in the bundle.
type BundleDependency struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	External bool   `json:"external,omitempty"`
}

// BundleAssetRef is the manifest entry of one asset.
type BundleAssetRef struct {
	Type      string             `json:"type"`
	ID        string             `json:"id"`
	Name      string             `json:"name"`
	SHA256    string             `json:"sha256"`
	Root      bool               `json:"root,omitempty"`
	DependsOn []BundleDependency `json:"dependsOn"`
}

// BundleFileRef is the manifest entry of one binary file. The content is in
// Bundle.Files under BundleFileKey(AssetType, AssetID, Path).
type BundleFileRef struct {
	AssetType string `json:"assetType"`
	AssetID   string `json:"assetId"`
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	Mode      uint32 `json:"mode,omitempty"`
}

// BundleSecretRef describes a credential removed from an MCP header or
// environment value, or a sandbox environment value; the asset holds
// ${bundle-secret:<Ref>} instead.
type BundleSecretRef struct {
	Ref       string `json:"ref"`
	AssetType string `json:"assetType"`
	AssetID   string `json:"assetId"`
	Field     string `json:"field"` // headers, environment
	Name      string `json:"name"`
	Hint      string `json:"hint,omitempty"`
}

// BundleRequirement is something removed from the bundle that the assets
// need to run, so the importer has to configure it in the target.
type BundleRequirement struct {
	Kind      string `json:"kind"`
	AssetType string `json:"assetType"`
	AssetID   string `json:"assetId"`
	Detail    string `json:"detail,omitempty"`
}

type BundleManifest struct {
	Assets       []BundleAssetRef    `json:"assets"`
	Files        []BundleFileRef     `json:"files"`
	Secrets      []BundleSecretRef   `json:"secrets"`
	Requirements []BundleRequirement `json:"requirements"`
}

// BundleAssets holds the sanitized definitions. MCP servers use the shape of
// MCPServerDefinition, so the list also loads through ParseMCPImport.
type BundleAssets struct {
	Agents     []AgentDefinition     `json:"agents"`
	Workflows  []WorkflowDefinition  `json:"workflows"`
	Rules      []RuleDefinition      `json:"rules"`
	Skills     []SkillDefinition     `json:"skills"`
	MCPServers []MCPServerDefinition `json:"mcpServers"`
	// Sandboxes is omitted when empty so a bundle without sandboxes encodes,
	// and hashes, exactly as before the type existed.
	Sandboxes []SandboxProfile `json:"sandboxes,omitempty"`
}

type BundleSourceInfo struct {
	Instance   string `json:"instance,omitempty"`
	AppVersion string `json:"appVersion,omitempty"`
}

type Bundle struct {
	FormatVersion int               `json:"formatVersion"`
	Kind          string            `json:"kind"`
	ExportedAt    time.Time         `json:"exportedAt"`
	Source        *BundleSourceInfo `json:"source,omitempty"`
	Manifest      BundleManifest    `json:"manifest"`
	Assets        BundleAssets      `json:"assets"`
	// Files maps BundleFileKey to base64 (standard encoding) content.
	Files    map[string]string `json:"files"`
	Checksum string            `json:"checksum"`
}

// bundleChecksumInput fixes the canonical field order of the checksum. It
// leaves out checksum, exportedAt and source.
type bundleChecksumInput struct {
	FormatVersion int               `json:"formatVersion"`
	Kind          string            `json:"kind"`
	Manifest      BundleManifest    `json:"manifest"`
	Assets        BundleAssets      `json:"assets"`
	Files         map[string]string `json:"files"`
}

// BundleFileKey is the Bundle.Files key of one file.
func BundleFileKey(assetType, assetID, path string) string {
	return assetType + "/" + assetID + "/" + path
}

// BundleChecksum is the hex sha256 of the canonical JSON of
// {formatVersion, kind, manifest, assets, files}. encoding/json sorts map
// keys, so the value does not depend on key order or formatting of the file.
func BundleChecksum(b Bundle) (string, error) {
	raw, err := json.Marshal(bundleChecksumInput{
		FormatVersion: b.FormatVersion, Kind: b.Kind, Manifest: b.Manifest, Assets: b.Assets, Files: b.Files,
	})
	if err != nil {
		return "", err
	}
	return sha256Hex(raw), nil
}

// BundleAssetSHA256 hashes the canonical JSON of one sanitized definition.
func BundleAssetSHA256(asset any) (string, error) {
	raw, err := json.Marshal(asset)
	if err != nil {
		return "", err
	}
	return sha256Hex(raw), nil
}

func sha256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// BundleError is a bundle failure with a stable code.
type BundleError struct {
	Code    string          `json:"code"`
	Message string          `json:"error"`
	Items   []BundleItemRef `json:"items,omitempty"`
	// SelectedItems is the part of Items the caller selected (bundle roots),
	// as opposed to dependencies pulled in by the closure.
	SelectedItems []BundleItemRef        `json:"selectedItems,omitempty"`
	Findings      []BundleSecretFinding  `json:"findings,omitempty"`
	Details       []BundleMismatchDetail `json:"details,omitempty"`
	// SandboxLimit names the sandbox bound of a bundle_sandbox_too_large.
	SandboxLimit *BundleSandboxLimit `json:"sandboxLimit,omitempty"`
}

func (e *BundleError) Error() string { return e.Message }

// BundleMismatchDetail names an asset or file whose hash does not match.
type BundleMismatchDetail struct {
	AssetType string `json:"assetType,omitempty"`
	AssetID   string `json:"assetId,omitempty"`
	Path      string `json:"path,omitempty"`
}

// VerifyBundle checks the envelope, the bundle checksum and the sha256 of
// every asset and file.
func VerifyBundle(b Bundle) error {
	if b.FormatVersion != BundleFormatVersion || b.Kind != BundleKind {
		return &BundleError{Code: BundleErrFormatUnsupported, Message: fmt.Sprintf("unsupported bundle format %s version %d", bundleQuote(b.Kind), b.FormatVersion)}
	}
	sum, err := BundleChecksum(b)
	if err != nil {
		return err
	}
	if !strings.EqualFold(sum, b.Checksum) {
		return &BundleError{Code: BundleErrChecksumMismatch, Message: "bundle checksum does not match its content"}
	}
	assets := bundleAssetIndex(b.Assets)
	var bad []BundleMismatchDetail
	for _, ref := range b.Manifest.Assets {
		asset, ok := assets[BundleItemRef{Type: ref.Type, ID: ref.ID}]
		if !ok {
			bad = append(bad, BundleMismatchDetail{AssetType: ref.Type, AssetID: ref.ID})
			continue
		}
		if sum, err := BundleAssetSHA256(asset); err != nil || sum != ref.SHA256 {
			bad = append(bad, BundleMismatchDetail{AssetType: ref.Type, AssetID: ref.ID})
		}
	}
	for _, ref := range b.Manifest.Files {
		raw, err := base64.StdEncoding.DecodeString(b.Files[BundleFileKey(ref.AssetType, ref.AssetID, ref.Path)])
		if err != nil || int64(len(raw)) != ref.Size || sha256Hex(raw) != ref.SHA256 {
			bad = append(bad, BundleMismatchDetail{AssetType: ref.AssetType, AssetID: ref.AssetID, Path: ref.Path})
		}
	}
	if len(bad) > 0 {
		return &BundleError{Code: BundleErrAssetChecksumMismatch, Message: "bundle asset or file hash does not match", Details: bad}
	}
	return nil
}

// bundleAssetIndex maps every definition in assets to its manifest ref.
func bundleAssetIndex(a BundleAssets) map[BundleItemRef]any {
	out := map[BundleItemRef]any{}
	for _, v := range a.Workflows {
		out[BundleItemRef{BundleAssetWorkflow, v.ID}] = v
	}
	for _, v := range a.Agents {
		out[BundleItemRef{BundleAssetAgent, v.ID}] = v
	}
	for _, v := range a.Rules {
		out[BundleItemRef{BundleAssetRule, v.ID}] = v
	}
	for _, v := range a.Skills {
		out[BundleItemRef{BundleAssetSkill, v.ID}] = v
	}
	for _, v := range a.MCPServers {
		out[BundleItemRef{BundleAssetMCP, v.ID}] = v
	}
	for _, v := range a.Sandboxes {
		out[BundleItemRef{BundleAssetSandbox, v.ID}] = v
	}
	return out
}

// BundleSources is the raw (unsanitized) closure read from the catalog. All
// refs use bundle IDs: the definition ID, except MCP servers, which use
// BundleMCPID.
type BundleSources struct {
	Roots      []BundleItemRef
	Workflows  []WorkflowDefinition
	Agents     []AgentDefinition
	Rules      []RuleDefinition
	Skills     []SkillDefinition
	MCPServers []MCPServerDefinition
	Sandboxes  []SandboxProfile
	// DependsOn lists each asset's outgoing references.
	DependsOn map[BundleItemRef][]BundleDependency
	// MCPAliases maps, per agent ID, the agent's raw mcpServers entries to
	// bundle MCP IDs. It is per agent because roles of different projects
	// can bind one key to different servers.
	MCPAliases map[string]map[string]string
	// TemplateSkills marks skills resolved from a generic template: they
	// carry their files inline, so no stored skill_files rows are exported
	// for them, even when a stored skill shares the ID.
	TemplateSkills map[string]bool
	// Files holds binary file contents by asset (path -> bytes).
	Files map[BundleItemRef]map[string][]byte
}

// BundleBase64Size is the encoded size of raw file bytes in a bundle
// (base64 grows content by 4/3).
func BundleBase64Size(raw int64) int64 {
	if raw <= 0 {
		return 0
	}
	return (raw + 2) / 3 * 4
}

// BundleMCPID is the bundle ID of an MCP server: its logical key, so the
// bundle carries no scope/owner suffix. Falls back to the stored ID.
func BundleMCPID(s MCPServerDefinition) string {
	if key := MCPServerKey(s); key != "" {
		return key
	}
	return strings.TrimSpace(s.ID)
}

// BuildBundleOptions carries the envelope fields that are not part of the
// checksum.
type BuildBundleOptions struct {
	ExportedAt time.Time
	Source     *BundleSourceInfo
}

// BuildBundle sanitizes the sources, scans the result for secrets and
// returns a verified bundle. Secret findings return a BundleError with code
// BundleErrSecretDetected.
func BuildBundle(src BundleSources, opts BuildBundleOptions) (Bundle, error) {
	roots := map[BundleItemRef]bool{}
	for _, r := range src.Roots {
		roots[r] = true
	}
	inBundle := map[BundleItemRef]bool{}
	for _, v := range src.Workflows {
		inBundle[BundleItemRef{BundleAssetWorkflow, v.ID}] = true
	}
	for _, v := range src.Sandboxes {
		inBundle[BundleItemRef{BundleAssetSandbox, strings.TrimSpace(v.ID)}] = true
	}
	b := Bundle{FormatVersion: BundleFormatVersion, Kind: BundleKind, ExportedAt: opts.ExportedAt.UTC(), Source: opts.Source, Files: map[string]string{}}
	b.Manifest = BundleManifest{Assets: []BundleAssetRef{}, Files: []BundleFileRef{}, Secrets: []BundleSecretRef{}, Requirements: []BundleRequirement{}}
	b.Assets = BundleAssets{Agents: []AgentDefinition{}, Workflows: []WorkflowDefinition{}, Rules: []RuleDefinition{}, Skills: []SkillDefinition{}, MCPServers: []MCPServerDefinition{}}
	var reqs []BundleRequirement

	for _, v := range src.Workflows {
		wf, r := sanitizeWorkflowForBundle(v, func(id string) bool {
			return inBundle[BundleItemRef{BundleAssetSandbox, id}]
		})
		b.Assets.Workflows = append(b.Assets.Workflows, wf)
		reqs = append(reqs, r...)
	}
	for _, v := range src.Agents {
		agent, r := SanitizeAgentForBundle(v, src.MCPAliases[v.ID])
		b.Assets.Agents = append(b.Assets.Agents, agent)
		reqs = append(reqs, r...)
	}
	for _, v := range src.Rules {
		b.Assets.Rules = append(b.Assets.Rules, SanitizeRuleForBundle(v, func(id string) bool {
			return inBundle[BundleItemRef{BundleAssetWorkflow, id}]
		}))
	}
	for _, v := range src.Skills {
		b.Assets.Skills = append(b.Assets.Skills, SanitizeSkillForBundle(v))
	}
	for _, v := range src.MCPServers {
		server, secrets, r := SanitizeMCPForBundle(v)
		b.Assets.MCPServers = append(b.Assets.MCPServers, server)
		b.Manifest.Secrets = append(b.Manifest.Secrets, secrets...)
		reqs = append(reqs, r...)
	}
	for _, v := range src.Sandboxes {
		profile, secrets, r := SanitizeSandboxForBundle(v)
		b.Assets.Sandboxes = append(b.Assets.Sandboxes, profile)
		b.Manifest.Secrets = append(b.Manifest.Secrets, secrets...)
		reqs = append(reqs, r...)
	}
	sortBundleAssets(&b.Assets)
	b.Manifest.Requirements = append(b.Manifest.Requirements, reqs...)

	index := bundleAssetIndex(b.Assets)
	for _, ref := range sortedBundleRefs(index) {
		asset := index[ref]
		sum, err := BundleAssetSHA256(asset)
		if err != nil {
			return Bundle{}, err
		}
		deps := append([]BundleDependency{}, src.DependsOn[ref]...)
		for i := range deps {
			_, present := index[BundleItemRef{deps[i].Type, deps[i].ID}]
			deps[i].External = !present
		}
		b.Manifest.Assets = append(b.Manifest.Assets, BundleAssetRef{
			Type: ref.Type, ID: ref.ID, Name: bundleAssetName(asset), SHA256: sum, Root: roots[ref], DependsOn: deps,
		})
	}
	for _, s := range b.Assets.Skills {
		b.addFiles(BundleItemRef{BundleAssetSkill, s.ID}, src.Files, skillFileModes(s.FileRefs))
	}
	for _, s := range b.Assets.MCPServers {
		modes := map[string]uint32{}
		for _, f := range s.FileRefs {
			modes[f.Path] = f.Mode
		}
		b.addFiles(BundleItemRef{BundleAssetMCP, s.ID}, src.Files, modes)
	}
	if findings := ScanBundleSecrets(b, src.Files); len(findings) > 0 {
		return Bundle{}, &BundleError{Code: BundleErrSecretDetected, Message: "the bundle contains literal secrets in free text; remove them before exporting", Findings: findings}
	}
	sum, err := BundleChecksum(b)
	if err != nil {
		return Bundle{}, err
	}
	b.Checksum = sum
	return b, nil
}

func (b *Bundle) addFiles(ref BundleItemRef, files map[BundleItemRef]map[string][]byte, modes map[string]uint32) {
	contents := files[ref]
	paths := make([]string, 0, len(contents))
	for p := range contents {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		raw := contents[p]
		b.Manifest.Files = append(b.Manifest.Files, BundleFileRef{
			AssetType: ref.Type, AssetID: ref.ID, Path: p, Size: int64(len(raw)), SHA256: sha256Hex(raw), Mode: modes[p],
		})
		b.Files[BundleFileKey(ref.Type, ref.ID, p)] = base64.StdEncoding.EncodeToString(raw)
	}
}

func skillFileModes(refs []SkillFileRef) map[string]uint32 {
	out := map[string]uint32{}
	for _, f := range refs {
		out[f.Path] = f.Mode
	}
	return out
}

func bundleAssetName(asset any) string {
	switch v := asset.(type) {
	case WorkflowDefinition:
		return v.Name
	case AgentDefinition:
		return v.Name
	case RuleDefinition:
		return v.Name
	case SkillDefinition:
		return v.Name
	case MCPServerDefinition:
		return v.Name
	case SandboxProfile:
		return v.Name
	}
	return ""
}

func sortedBundleRefs(index map[BundleItemRef]any) []BundleItemRef {
	order := map[string]int{}
	for i, t := range BundleAssetTypes {
		order[t] = i
	}
	refs := make([]BundleItemRef, 0, len(index))
	for ref := range index {
		refs = append(refs, ref)
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].Type != refs[j].Type {
			return order[refs[i].Type] < order[refs[j].Type]
		}
		return refs[i].ID < refs[j].ID
	})
	return refs
}

func sortBundleAssets(a *BundleAssets) {
	sort.SliceStable(a.Workflows, func(i, j int) bool { return a.Workflows[i].ID < a.Workflows[j].ID })
	sort.SliceStable(a.Agents, func(i, j int) bool { return a.Agents[i].ID < a.Agents[j].ID })
	sort.SliceStable(a.Rules, func(i, j int) bool { return a.Rules[i].ID < a.Rules[j].ID })
	sort.SliceStable(a.Skills, func(i, j int) bool { return a.Skills[i].ID < a.Skills[j].ID })
	sort.SliceStable(a.MCPServers, func(i, j int) bool { return a.MCPServers[i].ID < a.MCPServers[j].ID })
	sort.SliceStable(a.Sandboxes, func(i, j int) bool { return a.Sandboxes[i].ID < a.Sandboxes[j].ID })
}

// cloneBundleValue deep-copies a definition through JSON so sanitizing never
// touches the caller's slices and maps.
func cloneBundleValue[T any](v T) T {
	raw, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out T
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&out); err != nil {
		return v
	}
	return out
}
