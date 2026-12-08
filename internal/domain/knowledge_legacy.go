package domain

import (
	"strings"
	"time"
)

// TODO(knowledge-legacy-compat): domain model for the legacy platform-level knowledge base and
// submission review queue, kept only for backward compatibility with the old
// `/api/knowledge/{settings,check,sources,search,document,candidates,submissions}`
// endpoints; new integrations must use the user-level connector model (see KnowledgeConnector in knowledge.go).
// Remove this file once all legacy callers, upstream E2E cases (e.g. the tokenOwner probe) and legacy data are migrated.

// KnowledgeArtifactBasename is the conventional deliverable name a run writes
// when it has knowledge worth distilling back into the legacy shared KB.
const KnowledgeArtifactBasename = "knowledge.md"

// KnowledgeSettings is the legacy platform-wide connection to an upstream
// knowledge base (lightcloud kb). Token never leaves the server; Public()
// strips it before any API response.
//
// Deprecated: TODO(knowledge-legacy-compat) replaced by per-user KnowledgeConnector.
type KnowledgeSettings struct {
	Enabled         bool                `json:"enabled"`
	URL             string              `json:"url"`
	Token           string              `json:"token,omitempty"`
	TokenConfigured bool                `json:"tokenConfigured"`
	WriteEnabled    bool                `json:"writeEnabled"`
	DefaultSources  []string            `json:"defaultSources,omitempty"`
	ProjectSources  map[string][]string `json:"projectSources,omitempty"`
	UpdatedBy       string              `json:"updatedBy,omitempty"`
	UpdatedAt       time.Time           `json:"updatedAt,omitempty"`
}

func (s KnowledgeSettings) Public() KnowledgeSettings {
	s.TokenConfigured = strings.TrimSpace(s.Token) != ""
	s.Token = ""
	return s
}

// Ready reports whether the legacy platform-wide KB upstream is configured and enabled.
func (s KnowledgeSettings) Ready() bool {
	return s.Enabled && strings.TrimSpace(s.URL) != "" && strings.TrimSpace(s.Token) != ""
}

// SourcesForProject returns the legacy sources a project may read.
func (s KnowledgeSettings) SourcesForProject(projectID string) []string {
	if list, ok := s.ProjectSources[strings.TrimSpace(projectID)]; ok {
		return list
	}
	return s.DefaultSources
}

const (
	KnowledgeSubmissionPending   = "pending"
	KnowledgeSubmissionPublished = "published"
	KnowledgeSubmissionRejected  = "rejected"
)

// KnowledgeSubmission is one legacy distilled document waiting for human review
// before being written back to an upstream knowledge source.
//
// Deprecated: TODO(knowledge-legacy-compat) kept for legacy review-queue API callers.
type KnowledgeSubmission struct {
	ID          string    `json:"id"`
	ProjectID   string    `json:"projectId,omitempty"`
	RunID       string    `json:"runId,omitempty"`
	NodeID      string    `json:"nodeId,omitempty"`
	ArtifactID  string    `json:"artifactId,omitempty"`
	IssueID     string    `json:"issueId,omitempty"`
	WorkflowID  string    `json:"workflowId,omitempty"`
	Title       string    `json:"title"`
	Source      string    `json:"source"`
	Path        string    `json:"path"`
	Content     string    `json:"content,omitempty"`
	Status      string    `json:"status"`
	Commit      string    `json:"commit,omitempty"`
	Error       string    `json:"error,omitempty"`
	ReviewNote  string    `json:"reviewNote,omitempty"`
	CreatedBy   string    `json:"createdBy,omitempty"`
	ReviewedBy  string    `json:"reviewedBy,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
	PublishedAt time.Time `json:"publishedAt,omitempty"`
}

// KnowledgeCandidate is a run artifact that looks like a distilled knowledge
// document and can be turned into a legacy submission.
//
// Deprecated: TODO(knowledge-legacy-compat) kept for GET /api/knowledge/candidates compatibility.
type KnowledgeCandidate struct {
	Artifact     Artifact `json:"artifact"`
	ProjectID    string   `json:"projectId,omitempty"`
	IssueID      string   `json:"issueId,omitempty"`
	WorkflowID   string   `json:"workflowId,omitempty"`
	RunStatus    string   `json:"runStatus,omitempty"`
	SubmissionID string   `json:"submissionId,omitempty"`
}
