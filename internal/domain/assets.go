package domain

import (
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type RuleDefinition struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ProjectID   string `json:"projectId,omitempty"`
	Shared      bool   `json:"shared,omitempty"`
	Description string `json:"description"`
	Content     string `json:"content"`
	Priority    int    `json:"priority"`
	// Global marks the rule as a workflow-wide constraint. When true, every
	// node of a workflow listed in WorkflowIDs receives this rule at run time,
	// in addition to the rules already bound on that node's role.
	Global      bool      `json:"global,omitempty"`
	WorkflowIDs []string  `json:"workflowIds,omitempty"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

type SkillDefinition struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	ProjectID   string            `json:"projectId,omitempty"`
	Shared      bool              `json:"shared,omitempty"`
	Description string            `json:"description"`
	Content     string            `json:"content,omitempty"` // Legacy catalog input and embedded template content.
	Files       map[string]string `json:"files,omitempty"`
	// FileRefs is the manifest of binary assets stored in the skill_files
	// table (one row per file). Only metadata travels in the payload; the
	// content is loaded on demand when a run is dispatched.
	FileRefs []SkillFileRef `json:"fileRefs,omitempty"`
	// Source records where an installed skill came from. A non-nil source
	// marks the files as a read-only snapshot that only the market update
	// flow may replace.
	Source    *SkillSource `json:"source,omitempty"`
	UpdatedAt time.Time    `json:"updatedAt"`
}

// SkillSourceSkillHub is the provider of skills installed from skillhub.cn.
const SkillSourceSkillHub = "skillhub"

// SkillSource identifies the market version a skill snapshot was taken from.
// SkillHub slugs are only unique per publisher namespace, so both are kept.
type SkillSource struct {
	Provider    string    `json:"provider"`
	Namespace   string    `json:"namespace,omitempty"`
	Slug        string    `json:"slug"`
	Version     string    `json:"version"`
	Homepage    string    `json:"homepage,omitempty"`
	InstalledAt time.Time `json:"installedAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// SkillFileRef describes one binary file of a skill. Path is relative to the
// skill directory and validated by ValidateRelativeFilePath.
type SkillFileRef struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256,omitempty"`
	// Mode is the unix permission bits (e.g. 0o755) preserved from the
	// upload so executable scripts keep their exec bit in the sandbox.
	Mode      uint32    `json:"mode,omitempty"`
	UpdatedAt time.Time `json:"updatedAt,omitempty"`
}

type MCPServerDefinition struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	ProjectID string `json:"projectId,omitempty"`
	MarketID  string `json:"marketId,omitempty"`
	// Key is the stable logical name a role uses to reference this MCP across
	// projects and users (the identifier typed when the custom MCP was added,
	// e.g. "review-auto"). The stored ID gets a scope/owner suffix, so roles
	// reference the key instead. See MCPServerKey for legacy assets.
	Key              string            `json:"key,omitempty"`
	Scope            string            `json:"scope,omitempty"` // project, personal; empty is a legacy shared asset
	OwnerUserID      int64             `json:"ownerUserId,omitempty"`
	IconURL          string            `json:"iconUrl,omitempty"`
	Description      string            `json:"description"`
	Transport        string            `json:"transport"` // stdio, http
	Command          string            `json:"command,omitempty"`
	Args             []string          `json:"args,omitempty"`
	URL              string            `json:"url,omitempty"`
	Environment      map[string]string `json:"environment,omitempty"`
	Headers          map[string]string `json:"headers,omitempty"`
	InstallScript    string            `json:"installScript,omitempty"`
	WorkingDirectory string            `json:"workingDirectory,omitempty"`
	PathEntries      []string          `json:"pathEntries,omitempty"`
	FileRefs         []MCPFileRef      `json:"fileRefs,omitempty"`
	AuthType         string            `json:"authType,omitempty"` // empty, github-token, credential
	// CredentialKind names the platform-managed credential (RunCredentials.Extra
	// key) bound as the Authorization Bearer header when AuthType is
	// "credential". The stored asset never holds the secret itself.
	CredentialKind string    `json:"credentialKind,omitempty"`
	TimeoutSec     int       `json:"timeoutSec"`
	UpdatedAt      time.Time `json:"updatedAt"`
	// AssetID is the stored asset's ID when a run attaches the asset under
	// the role's key instead (ID then holds the key, so tool names such as
	// mcp__review-auto__* are the same in every project and for every user).
	// Never stored on an asset.
	AssetID string `json:"assetId,omitempty"`
	// ProbedTools lists the tool names the server reported to the check made
	// before an agent starts; the agent is given them so it can load them by
	// exact name. Never stored on an asset.
	ProbedTools []string `json:"probedTools,omitempty"`
}

// StoredMCPID is the ID of the stored asset behind a run's server.
func (s MCPServerDefinition) StoredMCPID() string {
	if s.AssetID != "" {
		return s.AssetID
	}
	return s.ID
}

// MCPAssetKey is the logical key of the stored asset behind a run's server,
// also after the run attached it under another name.
func MCPAssetKey(s MCPServerDefinition) string {
	s.ID = s.StoredMCPID()
	return MCPServerKey(s)
}

// ReservedRuntimeMCPName reports whether the runtime adds a server with this
// name itself (gate, browser, knowledge), so a role key cannot take it.
// agentflow-platform is not reserved here: a role copy keyed that way
// replaces the built-in platform server on purpose.
func ReservedRuntimeMCPName(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	return name == "agentflow-gate" || name == "agentflow-browser" || name == KnowledgeMCPServerID || strings.HasPrefix(name, KnowledgeMCPServerID+"-")
}

type MCPFileRef struct {
	Path      string    `json:"path"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256,omitempty"`
	Mode      uint32    `json:"mode,omitempty"`
	UpdatedAt time.Time `json:"updatedAt,omitempty"`
}

type AgentAssetBundle struct {
	Rules      []RuleDefinition      `json:"rules"`
	Skills     []SkillDefinition     `json:"skills"`
	MCPServers []MCPServerDefinition `json:"mcpServers"`
	// SkillFiles carries binary skill file content (skillID -> path ->
	// bytes) next to the definitions so both the local runtime and remote
	// runner machines can materialize them into the sandbox.
	SkillFiles map[string]map[string][]byte `json:"skillFiles,omitempty"`
	MCPFiles   map[string]map[string][]byte `json:"mcpFiles,omitempty"`
	// MissingMCPServers lists role MCP references that resolved to no server
	// for this project/user; the node logs them and the agent is told.
	MissingMCPServers []string `json:"missingMcpServers,omitempty"`
	// UnavailableMCPReasons says why each entry of MissingMCPServers is
	// unavailable (not configured, rejected the run's credentials, ...).
	UnavailableMCPReasons map[string]string `json:"unavailableMcpReasons,omitempty"`
}

// MissingMCPRuleID is the injected rule telling an agent which role MCP
// servers are unavailable in the current run.
const MissingMCPRuleID = "loopforge-missing-mcp"

// MarkMCPUnavailable records that the MCP server name cannot be used in this
// run and rewrites the single MissingMCPRuleID rule, which tells the agent
// once, with the reasons, instead of letting it search for or retry them; what
// the node does without them stays with the role's own instructions. Each name is
// listed once; the first reason given for it is kept. Slices and maps are
// copied, so a bundle copied by value can be marked without touching the
// original.
func (b *AgentAssetBundle) MarkMCPUnavailable(name, reason string) {
	name = strings.TrimSpace(name)
	if b == nil || name == "" {
		return
	}
	reasons := make(map[string]string, len(b.UnavailableMCPReasons)+1)
	for k, v := range b.UnavailableMCPReasons {
		reasons[k] = v
	}
	missing := append([]string(nil), b.MissingMCPServers...)
	known := false
	for _, v := range missing {
		known = known || v == name
	}
	if !known {
		missing = append(missing, name)
	}
	if _, ok := reasons[name]; !ok && strings.TrimSpace(reason) != "" {
		reasons[name] = strings.TrimSpace(reason)
	}
	b.MissingMCPServers, b.UnavailableMCPReasons = missing, reasons

	rules := make([]RuleDefinition, 0, len(b.Rules)+1)
	for _, rule := range b.Rules {
		if rule.ID != MissingMCPRuleID {
			rules = append(rules, rule)
		}
	}
	b.Rules = append(rules, unavailableMCPRule(missing, reasons))
}

func unavailableMCPRule(names []string, reasons map[string]string) RuleDefinition {
	entries := make([]string, 0, len(names))
	for _, name := range names {
		if reason := reasons[name]; reason != "" {
			entries = append(entries, name+" ("+reason+")")
		} else {
			entries = append(entries, name)
		}
	}
	return RuleDefinition{
		ID:          MissingMCPRuleID,
		Name:        "Unavailable MCP servers",
		Description: "MCP servers the role needs that cannot be used in this run",
		Content: "These MCP servers are NOT available in this run, so their tools are missing: " + strings.Join(entries, "; ") + ".\n" +
			"- Do not search for, reconnect to, or call their tools.\n" +
			"- Treat them as missing: follow your role's instructions for when these MCP servers or their tools are not available, and name the server and the reason above in your result.",
		Priority: 70,
	}
}

// DockerfileDefinition is the build recipe a runner spec carries for a docker
// sandbox, derived from the profile's Dockerfile (ID and Name are the
// sandbox's). The runtime materializes a temporary build context from it at
// sandbox initialization. Run snapshots frozen before the recipe moved into
// the sandbox carry the former catalog fields.
type DockerfileDefinition struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	ProjectID   string            `json:"projectId,omitempty"`
	Shared      bool              `json:"shared,omitempty"`
	Description string            `json:"description"`
	Content     string            `json:"content"`
	Files       map[string]string `json:"files,omitempty"`
	UpdatedAt   time.Time         `json:"updatedAt"`
}

type SandboxProfile struct {
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	Description     string            `json:"description,omitempty"`
	Toolchain       string            `json:"toolchain,omitempty"`
	ProjectID       string            `json:"projectId,omitempty"`
	Shared          bool              `json:"shared,omitempty"`
	Driver          string            `json:"driver"` // native, docker (seatbelt / bwrap are resolved native values)
	ReadOnlyRootFS  bool              `json:"readOnlyRootFS"`
	DependencyCache bool              `json:"dependencyCache,omitempty"`
	Privileged      bool              `json:"privileged,omitempty"`
	NetworkDisabled bool              `json:"networkDisabled,omitempty"`
	CPUMillicores   int64             `json:"cpuMillicores,omitempty"`
	MemoryMiB       int64             `json:"memoryMiB,omitempty"`
	StorageMiB      int64             `json:"storageMiB,omitempty"`
	Environment     map[string]string `json:"environment,omitempty"`
	// Dockerfile is the image recipe of a docker sandbox.
	Dockerfile *SandboxDockerfile `json:"dockerfile,omitempty"`
	// DockerfileID names the recipe in runner specs (see RunnerSandbox);
	// stored profiles leave it empty.
	DockerfileID string `json:"dockerfileId,omitempty"`
}

// SandboxDockerfile is a Dockerfile and the files of its build context.
type SandboxDockerfile struct {
	Content string            `json:"content"`
	Files   map[string]string `json:"files,omitempty"`
}

const (
	DockerSandboxMinCPUMillicores = 10
	DockerSandboxMaxCPUMillicores = math.MaxInt64 / 1_000_000
	DockerSandboxMinMemoryMiB     = 6
	DockerSandboxMaxMemoryMiB     = math.MaxInt64 >> 20
	DockerSandboxMaxStorageMiB    = math.MaxInt64 >> 20
)

// HasCPUMemoryLimits reports limits that require a Runner capability check.
func (p SandboxProfile) HasCPUMemoryLimits() bool {
	return p.CPUMillicores != 0 || p.MemoryMiB != 0
}

// HasResourceLimits reports any CPU, memory, or storage limit; such profiles
// need a Docker sandbox and cannot use a native runner sandbox.
func (p SandboxProfile) HasResourceLimits() bool {
	return p.HasCPUMemoryLimits() || p.StorageMiB != 0
}

// SupportsIsolatedCommandGate reports whether this sandbox can execute
// evolution-replay command verification gates inside an ephemeral
// `--network none` Docker container while keeping the Agent container's own
// model API connectivity intact.
func (p SandboxProfile) SupportsIsolatedCommandGate() bool {
	return strings.EqualFold(strings.TrimSpace(p.Driver), SandboxDriverDocker) && !p.Privileged
}

func (p SandboxProfile) SupportsDependencyCache() bool {
	return strings.TrimSpace(p.Driver) == SandboxDriverDocker && !p.Privileged && !p.ReadOnlyRootFS && !p.NetworkDisabled
}

func (p SandboxProfile) ValidateResourceLimits() error {
	if !p.HasCPUMemoryLimits() && p.StorageMiB == 0 {
		return nil
	}
	if strings.TrimSpace(p.Driver) != SandboxDriverDocker {
		return fmt.Errorf("Only Docker sandboxes can configure CPU, memory, and storage limits")
	}
	if p.CPUMillicores != 0 && (p.CPUMillicores < DockerSandboxMinCPUMillicores || p.CPUMillicores > DockerSandboxMaxCPUMillicores) {
		return fmt.Errorf("cpuMillicores must be 0 or an integer between %d and %d", DockerSandboxMinCPUMillicores, DockerSandboxMaxCPUMillicores)
	}
	if p.MemoryMiB != 0 && (p.MemoryMiB < DockerSandboxMinMemoryMiB || p.MemoryMiB > DockerSandboxMaxMemoryMiB) {
		return fmt.Errorf("memoryMiB must be 0 or an integer between %d and %d", DockerSandboxMinMemoryMiB, DockerSandboxMaxMemoryMiB)
	}
	if p.StorageMiB < 0 || p.StorageMiB > DockerSandboxMaxStorageMiB {
		return fmt.Errorf("storageMiB must be an integer between 0 and %d", DockerSandboxMaxStorageMiB)
	}
	return nil
}

// ValidateSandboxAssets checks the sandbox driver and the recipe it needs:
// docker requires a Dockerfile, native carries only environment variables.
func ValidateSandboxAssets(v SandboxProfile) error {
	switch strings.TrimSpace(v.Driver) {
	case SandboxDriverDocker, SandboxDriverNative, SandboxDriverSeatbelt, SandboxDriverBwrap:
	case SandboxDriverLocal:
		return fmt.Errorf("local sandboxes were removed; use a native sandbox instead")
	default:
		return fmt.Errorf("Unsupported sandbox type %q", v.Driver)
	}
	if err := v.ValidateResourceLimits(); err != nil {
		return err
	}
	docker := strings.TrimSpace(v.Driver) == SandboxDriverDocker
	if v.DependencyCache && !v.SupportsDependencyCache() {
		return fmt.Errorf("Dependency download cache requires a networked, non-privileged Docker sandbox with a writable root filesystem")
	}
	switch {
	case docker && (v.Dockerfile == nil || strings.TrimSpace(v.Dockerfile.Content) == ""):
		return fmt.Errorf("Docker sandboxes require Dockerfile content")
	case !docker && v.Dockerfile != nil:
		return fmt.Errorf("Only Docker sandboxes can configure a Dockerfile")
	}
	if v.Dockerfile != nil {
		if err := ValidateManagedFiles(v.Dockerfile.Files); err != nil {
			return fmt.Errorf("build context: %w", err)
		}
	}
	return ValidateEnvironmentVariables(v.Environment)
}

// RunnerSandbox is the runner spec of a stored profile: its Dockerfile
// becomes the recipe a runner builds, named after the sandbox. The spec's
// profile drops the embedded copy.
func RunnerSandbox(profile SandboxProfile) *RunnerSandboxSpec {
	spec := &RunnerSandboxSpec{Profile: profile}
	// The description is catalog copy only; keeping it out of the runner spec
	// keeps the run snapshot and preparation fingerprints execution-only.
	spec.Profile.Description = ""
	spec.Profile.Dockerfile = nil
	if d := profile.Dockerfile; d != nil && strings.TrimSpace(d.Content) != "" {
		spec.Profile.DockerfileID = profile.ID
		spec.Dockerfile = &DockerfileDefinition{ID: profile.ID, Name: profile.Name, ProjectID: profile.ProjectID, Shared: profile.Shared, Content: d.Content, Files: d.Files}
	}
	return spec
}

// Sandbox drivers. Profiles store native or docker; native is the OS
// lightweight process sandbox and resolves on the executing machine to
// seatbelt (macOS) or bwrap (Linux). seatbelt / bwrap remain valid resolved
// values (runner task payloads, rows written before the native option).
// local is the runtime's unisolated driver for internal callers; no profile
// may store it.
const (
	SandboxDriverLocal    = "local"
	SandboxDriverNative   = "native"
	SandboxDriverDocker   = "docker"
	SandboxDriverSeatbelt = "seatbelt"
	SandboxDriverBwrap    = "bwrap"
)

// ConversationSandboxDriver reports whether a conversation workspace can run
// in a sandbox of driver: Docker, or the native lightweight sandbox (stored as
// native, or already resolved to seatbelt / bwrap).
func ConversationSandboxDriver(driver string) bool {
	switch strings.TrimSpace(driver) {
	case SandboxDriverDocker, SandboxDriverNative, SandboxDriverSeatbelt, SandboxDriverBwrap:
		return true
	default:
		return false
	}
}

// ValidateFrozenSandbox validates settings carried by a frozen run or task.
// The removed local driver would run unisolated.
func ValidateFrozenSandbox(profile SandboxProfile) error {
	if strings.TrimSpace(profile.Driver) == SandboxDriverLocal {
		return fmt.Errorf("Sandbox %s still uses the removed local type; switch to a native sandbox and retry", profile.ID)
	}
	return profile.ValidateResourceLimits()
}

// ResolveSandboxDriver maps native onto the lightweight sandbox of goos and
// returns every other driver unchanged. An empty goos (a runner that never
// reported its OS) leaves native for that machine to resolve itself.
func ResolveSandboxDriver(driver, goos string) (string, error) {
	driver = strings.TrimSpace(driver)
	if driver != SandboxDriverNative {
		return driver, nil
	}
	switch strings.ToLower(strings.TrimSpace(goos)) {
	case "darwin":
		return SandboxDriverSeatbelt, nil
	case "linux":
		return SandboxDriverBwrap, nil
	case "":
		return driver, nil
	default:
		return "", fmt.Errorf("Native lightweight isolation supports only macOS and Linux; this execution machine is %s", goos)
	}
}

func ValidateEnvironmentVariables(values map[string]string) error {
	for key, value := range values {
		if key == "" || strings.ContainsAny(key, "=\x00") {
			return fmt.Errorf("invalid environment variable name %q", key)
		}
		if strings.ContainsRune(value, '\x00') {
			return fmt.Errorf("environment variable %q contains NUL", key)
		}
	}
	return nil
}

func ValidateManagedFiles(files map[string]string) error {
	for name := range files {
		if err := ValidateRelativeFilePath(name); err != nil {
			return err
		}
	}
	return nil
}

// Binary skill upload limits, enforced by the HTTP API.
const (
	// SkillFileMaxBytes caps one uploaded skill file (10 MiB).
	SkillFileMaxBytes int64 = 10 << 20
	// SkillMaxFileCount caps the number of files per skill (text + binary).
	SkillMaxFileCount = 500
	// SkillTotalMaxBytes caps the combined size of all files per skill (64MB).
	SkillTotalMaxBytes int64 = 64 << 20
	MCPFileMaxBytes    int64 = 1 << 20
	MCPMaxFileCount          = SkillMaxFileCount
	MCPTotalMaxBytes         = SkillTotalMaxBytes
)

// NormalizeSkillFileMode keeps only the unix permission bits and defaults to
// 0o644 when the stored mode carries no permission bits.
func NormalizeSkillFileMode(mode uint32) uint32 {
	if mode&0o777 == 0 {
		return 0o644
	}
	return mode & 0o777
}

// ValidateSkillFileRefs checks the binary manifest paths.
func ValidateSkillFileRefs(refs []SkillFileRef) error {
	for _, ref := range refs {
		if err := ValidateRelativeFilePath(ref.Path); err != nil {
			return err
		}
		if ref.Size < 0 || ref.Size > SkillFileMaxBytes {
			return fmt.Errorf("skill file %s exceeds the %dMB limit", ref.Path, SkillFileMaxBytes>>20)
		}
	}
	return nil
}

func ValidateRelativeFilePath(name string) error {
	clean := filepath.ToSlash(strings.TrimSpace(name))
	if clean == "" || clean == "." {
		return fmt.Errorf("invalid file path %q", name)
	}
	if filepath.IsAbs(clean) || strings.HasPrefix(clean, "/") || strings.Contains(clean, ":") {
		return fmt.Errorf("invalid file path %q", name)
	}
	for _, part := range strings.Split(clean, "/") {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("invalid file path %q", name)
		}
	}
	return nil
}

func ValidateMCPServer(v MCPServerDefinition) error {
	if strings.TrimSpace(v.ID) == "" || strings.TrimSpace(v.Name) == "" {
		return fmt.Errorf("MCP requires id and name")
	}
	if err := validateMCPTransport(v); err != nil {
		return err
	}
	if v.TimeoutSec < 0 || v.TimeoutSec > 600 {
		return fmt.Errorf("timeoutSec must be between 0 and 600")
	}
	if err := validateMCPScope(v); err != nil {
		return err
	}
	return validateMCPAuth(v)
}

// validateMCPTransport checks the launch settings required by v.Transport.
func validateMCPTransport(v MCPServerDefinition) error {
	switch strings.TrimSpace(v.Transport) {
	case "http":
		if !strings.HasPrefix(v.URL, "http://") && !strings.HasPrefix(v.URL, "https://") {
			return fmt.Errorf("HTTP MCP requires a valid url")
		}
		return nil
	case "stdio", "":
		return validateMCPStdio(v)
	default:
		return fmt.Errorf("transport must be stdio or http")
	}
}

// validateMCPStdio checks the command, install script and workspace-relative
// paths of a stdio MCP server.
func validateMCPStdio(v MCPServerDefinition) error {
	if strings.TrimSpace(v.Command) == "" {
		return fmt.Errorf("stdio MCP requires command")
	}
	if strings.ContainsRune(v.InstallScript, '\x00') {
		return fmt.Errorf("MCP install script cannot contain NUL")
	}
	if cwd := strings.TrimSpace(v.WorkingDirectory); cwd != "" {
		if err := ValidateRelativeFilePath(cwd); err != nil {
			return fmt.Errorf("workingDirectory: %w", err)
		}
	}
	for _, entry := range v.PathEntries {
		if err := ValidateRelativeFilePath(entry); err != nil {
			return fmt.Errorf("pathEntries: %w", err)
		}
	}
	for _, ref := range v.FileRefs {
		if err := ValidateRelativeFilePath(ref.Path); err != nil {
			return err
		}
		if ref.Size < 0 || ref.Size > MCPFileMaxBytes {
			return fmt.Errorf("MCP file %s exceeds the 1MB limit", ref.Path)
		}
	}
	return nil
}

// validateMCPScope checks that project and personal servers carry exactly the
// owner fields their scope allows.
func validateMCPScope(v MCPServerDefinition) error {
	switch strings.TrimSpace(v.Scope) {
	case "":
	case "project":
		if strings.TrimSpace(v.ProjectID) == "" {
			return fmt.Errorf("Project-scoped MCP requires projectId")
		}
		if v.OwnerUserID != 0 {
			return fmt.Errorf("Project-scoped MCP cannot set ownerUserId")
		}
	case "personal":
		if v.OwnerUserID <= 0 {
			return fmt.Errorf("Personal MCP requires ownerUserId")
		}
		if strings.TrimSpace(v.ProjectID) != "" {
			return fmt.Errorf("Personal MCP cannot set projectId")
		}
		if strings.TrimSpace(v.MarketID) != "" {
			return fmt.Errorf("Marketplace MCP can only be installed to a project; personal MCP must be custom")
		}
	default:
		return fmt.Errorf("scope must be empty, project, or personal")
	}
	return nil
}

// validateMCPAuth checks v.AuthType and keeps token auth on HTTP
// servers without a stored Authorization header.
func validateMCPAuth(v MCPServerDefinition) error {
	switch strings.TrimSpace(v.AuthType) {
	case "", "github-token", "credential":
	default:
		return fmt.Errorf("authType must be empty, github-token or credential")
	}
	if v.AuthType == "github-token" && strings.TrimSpace(v.Transport) != "http" {
		return fmt.Errorf("GitHub token auth supports only HTTP MCP")
	}
	if v.AuthType == "credential" {
		if strings.TrimSpace(v.Transport) != "http" {
			return fmt.Errorf("credential authentication requires an HTTP MCP")
		}
		if strings.TrimSpace(v.CredentialKind) == "" {
			return fmt.Errorf("credential authentication requires credentialKind")
		}
	}
	if v.AuthType == "github-token" {
		for key := range v.Headers {
			if strings.EqualFold(strings.TrimSpace(key), "authorization") {
				return fmt.Errorf("GitHub token auth cannot store Authorization in asset Headers")
			}
		}
	}
	if v.AuthType == "credential" {
		for key := range v.Headers {
			if strings.EqualFold(strings.TrimSpace(key), "authorization") {
				return fmt.Errorf("credential authentication must not store an Authorization header on the asset")
			}
		}
	}
	return nil
}

// ParseMCPImport accepts one object, an array, {mcpServers|servers: ...},
// or a map keyed by server id (the on-disk store shape).
func ParseMCPImport(raw json.RawMessage) ([]MCPServerDefinition, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, fmt.Errorf("Empty MCP JSON")
	}
	raw = json.RawMessage(trimmed)
	var many []MCPServerDefinition
	if err := json.Unmarshal(raw, &many); err == nil {
		if len(many) == 0 {
			return nil, fmt.Errorf("Empty MCP list")
		}
		return many, nil
	}
	var one MCPServerDefinition
	if err := json.Unmarshal(raw, &one); err == nil && strings.TrimSpace(one.ID) != "" && strings.TrimSpace(one.Name) != "" {
		return []MCPServerDefinition{one}, nil
	}
	var envelope struct {
		MCPServers json.RawMessage `json:"mcpServers"`
		Servers    json.RawMessage `json:"servers"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil {
		nested := envelope.MCPServers
		if len(nested) == 0 {
			nested = envelope.Servers
		}
		if len(nested) > 0 {
			return ParseMCPImport(nested)
		}
	}
	var asMap map[string]MCPServerDefinition
	if err := json.Unmarshal(raw, &asMap); err == nil && len(asMap) > 0 {
		out := make([]MCPServerDefinition, 0, len(asMap))
		for id, v := range asMap {
			if strings.TrimSpace(v.ID) == "" {
				v.ID = id
			}
			out = append(out, v)
		}
		return out, nil
	}
	return nil, fmt.Errorf("JSON is not an MCP object, array, or mcpServers map")
}

var mcpKeyUnsafe = regexp.MustCompile(`[^a-z0-9_-]+`)
var mcpKeyHashSuffix = regexp.MustCompile(`-[0-9a-f]{12}$`)

// NormalizeMCPKey lowercases a role/asset MCP key and keeps only the
// characters the install ID keeps.
func NormalizeMCPKey(v string) string {
	return strings.Trim(mcpKeyUnsafe.ReplaceAllString(strings.ToLower(strings.TrimSpace(v)), "-"), "-")
}

// MCPServerKey returns the logical key of an MCP asset: its explicit Key, else
// its market ID, else the identifier recovered from a custom install ID
// (mcp-custom-<key>[-<hash>]-<scope>-<owner>). Empty when none applies.
func MCPServerKey(s MCPServerDefinition) string {
	if k := NormalizeMCPKey(s.Key); k != "" {
		return k
	}
	if k := NormalizeMCPKey(s.MarketID); k != "" {
		return k
	}
	id := strings.ToLower(strings.TrimSpace(s.ID))
	const prefix = "mcp-custom-"
	if !strings.HasPrefix(id, prefix) {
		return ""
	}
	rest := strings.TrimPrefix(id, prefix)
	owner := strings.TrimSpace(s.ProjectID)
	if strings.TrimSpace(s.Scope) == "personal" {
		owner = strconv.FormatInt(s.OwnerUserID, 10)
	}
	suffix := "-" + NormalizeMCPKey(s.Scope) + "-" + NormalizeMCPKey(owner)
	if !strings.HasSuffix(rest, suffix) {
		return "" // truncated/hashed long ID: the key is not recoverable
	}
	rest = mcpKeyHashSuffix.ReplaceAllString(strings.TrimSuffix(rest, suffix), "")
	return NormalizeMCPKey(rest)
}

// MCPKeySelection is the selection-set entry for "every visible MCP with this
// key"; an empty key never selects anything.
func MCPKeySelection(key string) string {
	if key == "" {
		return ""
	}
	return "key:" + key
}
