package memory

import (
	"bytes"
	"encoding/json"
	"io"
	"time"

	"engram/internal/apperror"
	"engram/internal/project"
	"engram/internal/security"

	"github.com/google/uuid"
)

// DecodeStrictJSON decodes JSON while rejecting any unknown fields (Section 12).
func DecodeStrictJSON(data []byte, dst any) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return apperror.Wrap(apperror.CodeInvalidArgument, "invalid arguments: "+err.Error(), err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return apperror.New(apperror.CodeInvalidArgument, "unexpected trailing data in json payload")
	}
	return nil
}

type PermissionsInfo struct {
	CanCreateProject   bool   `json:"can_create_project"`
	TenantRole         string `json:"tenant_role"`
	ProjectRole        string `json:"project_role,omitempty"`
	CanReadGlobal      bool   `json:"can_read_global"`
	CanWriteGlobal     bool   `json:"can_write_global"`
	CanReadProject     bool   `json:"can_read_project"`
	CanWriteProject    bool   `json:"can_write_project"`
	CanMaintainProject bool   `json:"can_maintain_project"`
}

// IndexItem is one catalog entry of a discover index. Content carries the full Markdown body
// instead of Summary only for pinned entries of a discover call with include_pinned_content.
type IndexItem struct {
	ID        uuid.UUID `json:"id"`
	Category  string    `json:"category"`
	Title     string    `json:"title"`
	Summary   string    `json:"summary,omitempty"`
	Content   string    `json:"content,omitempty"`
	Tags      []string  `json:"tags,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

type MemorySummary struct {
	ID          uuid.UUID  `json:"id"`
	Scope       string     `json:"scope"`
	ProjectID   *uuid.UUID `json:"project_id,omitempty"`
	ProjectName string     `json:"project_name,omitempty"`
	ProjectKind string     `json:"project_kind,omitempty"`
	Category    string     `json:"category"`
	Title       string     `json:"title"`
	Summary     string     `json:"summary,omitempty"`
	Tags        []string   `json:"tags,omitempty"`
	IsPinned    bool       `json:"is_pinned,omitempty"`
	Status      string     `json:"status"`
	Version     int64      `json:"version"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

type MemoryDetail struct {
	ID             uuid.UUID            `json:"id"`
	TenantID       uuid.UUID            `json:"tenant_id"`
	Scope          string               `json:"scope"`
	ProjectID      *uuid.UUID           `json:"project_id,omitempty"`
	ProjectName    string               `json:"project_name,omitempty"`
	ProjectKind    string               `json:"project_kind,omitempty"`
	Category       string               `json:"category"`
	Title          string               `json:"title"`
	Content        string               `json:"content"`
	Tags           []string             `json:"tags"`
	SourceRefs     []security.SourceRef `json:"source_refs"`
	IsPinned       bool                 `json:"is_pinned"`
	Status         string               `json:"status"`
	Version        int64                `json:"version"`
	SourceMemoryID *uuid.UUID           `json:"source_memory_id,omitempty"`
	ContentHash    string               `json:"content_hash"`
	CreatedAgent   string               `json:"created_agent"`
	UpdatedAgent   string               `json:"updated_agent"`
	CreatedBy      uuid.UUID            `json:"created_by"`
	UpdatedBy      uuid.UUID            `json:"updated_by"`
	CreatedAt      time.Time            `json:"created_at"`
	UpdatedAt      time.Time            `json:"updated_at"`
	DeletedAt      *time.Time           `json:"deleted_at,omitempty"`
}

// ScopeIndex is the discover catalog of one scope. PinnedTotalCount and PinnedTruncated
// report whether the pinned list itself was cut by the configured pinned limit, which
// Truncated alone does not distinguish from a cut recent list.
type ScopeIndex struct {
	Pinned           []IndexItem    `json:"pinned"`
	PinnedTotalCount int            `json:"pinned_total_count"`
	PinnedTruncated  bool           `json:"pinned_truncated"`
	CategoryStats    map[string]int `json:"category_stats"`
	Recent           []IndexItem    `json:"recent"`
	TotalCount       int            `json:"total_count"`
	Truncated        bool           `json:"truncated"`
}

// RelatedProjectIndex provides lightweight navigation context for a linked project or space.
type RelatedProjectIndex struct {
	ID               uuid.UUID      `json:"id"`
	Name             string         `json:"name"`
	Kind             string         `json:"kind"`
	Description      string         `json:"description,omitempty"`
	RelationNote     string         `json:"relation_note,omitempty"`
	CategoryStats    map[string]int `json:"category_stats"`
	Pinned           []IndexItem    `json:"pinned"`
	PinnedTotalCount int            `json:"pinned_total_count"`
	PinnedTruncated  bool           `json:"pinned_truncated"`
	TotalCount       int            `json:"total_count"`
}

// SpaceSummary is a compact descriptor for a readable non-repository space.
type SpaceSummary struct {
	ID            uuid.UUID  `json:"id"`
	Name          string     `json:"name"`
	Description   string     `json:"description,omitempty"`
	Role          string     `json:"role"`
	MemoriesCount int        `json:"memories_count"`
	UpdatedAt     time.Time  `json:"updated_at"`
	LastMemoryAt  *time.Time `json:"last_memory_at,omitempty"`
}

// SpaceDirectorySummary lists readable spaces returned in global_only discovery mode.
type SpaceDirectorySummary struct {
	Items      []SpaceSummary `json:"items"`
	TotalCount int            `json:"total_count"`
	Truncated  bool           `json:"truncated"`
}

// 7.1 memory_discover
type DiscoverRequest struct {
	ProjectID       string                `json:"project_id"`
	ProjectName     string                `json:"project_name"`
	ProjectMarker   string                `json:"project_marker"`
	MarkerPath      string                `json:"marker_path"`
	Remotes         []project.RemoteInput `json:"remotes"`
	WorkspacePath   string                `json:"workspace_path"`
	AllowGlobalOnly bool                  `json:"allow_global_only"`
	// IncludePinnedContent returns the full body of every listed pinned memory of the global
	// and project indices, so a session start needs no memory_read per pinned entry.
	IncludePinnedContent bool `json:"include_pinned_content"`
	// SkipGlobalIndex omits global_index, for a caller that already holds it from an earlier
	// discover call in the same session and is only switching project or space.
	SkipGlobalIndex bool `json:"skip_global_index"`
}

type DiscoverResponse struct {
	ProjectContext  string                   `json:"project_context"`
	Mode            string                   `json:"mode"`
	Project         *project.ResolvedProject `json:"project,omitempty"`
	Permissions     PermissionsInfo          `json:"permissions"`
	GlobalIndex     *ScopeIndex              `json:"global_index,omitempty"`
	ProjectIndex    *ScopeIndex              `json:"project_index,omitempty"`
	RelatedProjects []RelatedProjectIndex    `json:"related_projects,omitempty"`
	Spaces          *SpaceDirectorySummary   `json:"spaces,omitempty"`
	LatestCursor    string                   `json:"latest_cursor"`
}

// 7.2 memory_query
type QueryRequest struct {
	ProjectContext string   `json:"project_context"`
	Scopes         []string `json:"scopes"`
	ProjectScope   string   `json:"project_scope"`
	ProjectIDs     []string `json:"project_ids"`
	Query          string   `json:"query"`
	Categories     []string `json:"categories"`
	Tags           []string `json:"tags"`
	Status         []string `json:"status"`
	Cursor         *string  `json:"cursor"`
	Limit          int      `json:"limit"`
	// OmitSummary leaves out each item's content summary, so a wide listing carries only
	// titles, tags, and identifiers.
	OmitSummary bool `json:"omit_summary"`
}

type QueryResponse struct {
	Items        []MemorySummary `json:"items"`
	NextCursor   *string         `json:"next_cursor,omitempty"`
	LatestCursor string          `json:"latest_cursor"`
}

// 7.3 memory_read
//
// MemoryIDs reads several latest versions in one call and is mutually exclusive with
// MemoryID and Version; the server answers it with ReadManyResponse.
type ReadRequest struct {
	ProjectContext string   `json:"project_context"`
	MemoryID       string   `json:"memory_id"`
	MemoryIDs      []string `json:"memory_ids"`
	Version        *int64   `json:"version"`
}

type ReadResponse struct {
	Memory       MemoryDetail `json:"memory"`
	LatestCursor string       `json:"latest_cursor"`
}

// MaxReadManyIDs bounds one batch memory_read.
const MaxReadManyIDs = 20

// ReadManyResponse lists the readable memories in request order. NotFound holds every
// requested ID that does not exist, is deleted, or is not readable by the caller, without
// telling these cases apart.
type ReadManyResponse struct {
	Memories     []MemoryDetail `json:"memories"`
	NotFound     []string       `json:"not_found,omitempty"`
	LatestCursor string         `json:"latest_cursor"`
}

// 7.4 memory_create
type CreateRequest struct {
	AgentName      string               `json:"agent_name"`
	ProjectContext string               `json:"project_context"`
	Scope          string               `json:"scope"`
	Category       string               `json:"category"`
	Title          string               `json:"title"`
	Content        string               `json:"content"`
	Tags           []string             `json:"tags"`
	IsPinned       bool                 `json:"is_pinned"`
	SourceRefs     []security.SourceRef `json:"source_refs"`
	// TargetProjectID or TargetProjectName selects a writable project/space other than the
	// discovered project_context for scope 'project'; omit both to write to the context project.
	TargetProjectID   string `json:"target_project_id"`
	TargetProjectName string `json:"target_project_name"`
	IdempotencyKey    string `json:"idempotency_key"`
}

type WriteMemoryResponse struct {
	Memory              MemoryDetail `json:"memory"`
	DuplicateCandidates []uuid.UUID  `json:"duplicate_candidates,omitempty"`
	LatestCursor        string       `json:"latest_cursor"`
}

// 7.5 memory_update
type MemoryPatch struct {
	Category   *string               `json:"category,omitempty"`
	Title      *string               `json:"title,omitempty"`
	Content    *string               `json:"content,omitempty"`
	Tags       *[]string             `json:"tags,omitempty"`
	SourceRefs *[]security.SourceRef `json:"source_refs,omitempty"`
	Status     *string               `json:"status,omitempty"`
	IsPinned   *bool                 `json:"is_pinned,omitempty"`
}

type UpdateRequest struct {
	AgentName       string      `json:"agent_name"`
	ProjectContext  string      `json:"project_context"`
	MemoryID        string      `json:"memory_id"`
	ExpectedVersion int64       `json:"expected_version"`
	Patch           MemoryPatch `json:"patch"`
	IdempotencyKey  string      `json:"idempotency_key"`
}

// 7.6 memory_delete
type DeleteRequest struct {
	AgentName       string `json:"agent_name"`
	ProjectContext  string `json:"project_context"`
	MemoryID        string `json:"memory_id"`
	ExpectedVersion int64  `json:"expected_version"`
	IdempotencyKey  string `json:"idempotency_key"`
}

type DeleteResponse struct {
	MemoryID     uuid.UUID `json:"memory_id"`
	Version      int64     `json:"version"`
	DeletedAt    time.Time `json:"deleted_at"`
	LatestCursor string    `json:"latest_cursor"`
}

// 7.7 memory_changes
type ChangesRequest struct {
	ProjectContext string `json:"project_context"`
	Cursor         string `json:"cursor"`
	Limit          int    `json:"limit"`
}

type ChangeEvent struct {
	Revision      int64      `json:"revision"`
	Scope         string     `json:"scope"`
	ProjectID     *uuid.UUID `json:"project_id,omitempty"`
	MemoryID      uuid.UUID  `json:"memory_id"`
	Operation     string     `json:"operation"`
	MemoryVersion int64      `json:"memory_version"`
	ActorID       uuid.UUID  `json:"actor_id"`
	CreatedAt     time.Time  `json:"created_at"`
}

type ChangesResponse struct {
	Events       []ChangeEvent `json:"events"`
	NextCursor   string        `json:"next_cursor"`
	HasMore      bool          `json:"has_more"`
	LatestCursor string        `json:"latest_cursor"`
}

// 7.8 memory_promote
type PromoteRequest struct {
	AgentName       string   `json:"agent_name"`
	ProjectContext  string   `json:"project_context"`
	MemoryID        string   `json:"memory_id"`
	ExpectedVersion int64    `json:"expected_version"`
	Category        string   `json:"category,omitempty"`
	Title           string   `json:"title,omitempty"`
	Tags            []string `json:"tags,omitempty"`
	IsPinned        *bool    `json:"is_pinned,omitempty"`
	IdempotencyKey  string   `json:"idempotency_key"`
}

// Management: Restore soft-deleted memory
type RestoreRequest struct {
	TenantID        uuid.UUID `json:"tenant_id"`
	ActorID         uuid.UUID `json:"actor_id"`
	MemoryID        uuid.UUID `json:"memory_id"`
	ExpectedVersion int64     `json:"expected_version"`
	RequestID       string    `json:"request_id"`
}

// AdminDeleteRequest soft-deletes a memory from the management console.
type AdminDeleteRequest RestoreRequest

// AdminPurgeRequest soft-deletes every active memory in a tenant, a tenant's global scope, or one project,
// provided the set still matches the digest of the backup the console downloaded first.
//
// Mode selects what happens to the targets: PurgeSoft moves active memories to the recycle bin,
// PurgeHard permanently deletes active and recycled memories, and PurgeTrash permanently deletes
// only recycled ones. MemoryID narrows the purge to a single memory.
type AdminPurgeRequest struct {
	TenantID  uuid.UUID
	ActorID   uuid.UUID
	Scope     string
	ProjectID *uuid.UUID
	MemoryID  *uuid.UUID
	Mode      string
	Digest    string
	RequestID string
}

// Purge modes accepted by AdminPurge.
const (
	PurgeSoft  = "soft"
	PurgeHard  = "hard"
	PurgeTrash = "trash"
)

// MemoryVersion pairs a memory with the version a backup captured.
type MemoryVersion struct {
	ID      uuid.UUID
	Version int64
}

// AdminPinRequest sets or clears the pinned flag of a memory from the management console.
type AdminPinRequest struct {
	TenantID        uuid.UUID `json:"tenant_id"`
	ActorID         uuid.UUID `json:"actor_id"`
	MemoryID        uuid.UUID `json:"memory_id"`
	ExpectedVersion int64     `json:"expected_version"`
	IsPinned        bool      `json:"is_pinned"`
	RequestID       string    `json:"request_id"`
}

// AdminCreateRequest creates a new memory from the management console.
type AdminCreateRequest struct {
	TenantID  uuid.UUID
	ActorID   uuid.UUID
	Scope     string
	ProjectID *uuid.UUID
	Category  string
	Title     string
	Content   string
	Tags      []string
	IsPinned  bool
	AgentName string
	RequestID string
}

// AdminUpdateRequest updates an existing active memory from the management console.
type AdminUpdateRequest struct {
	TenantID        uuid.UUID
	ActorID         uuid.UUID
	MemoryID        uuid.UUID
	ExpectedVersion int64
	Patch           MemoryPatch
	AgentName       string
	RequestID       string
}

// AdminBatchDeleteRequest soft-deletes a selected set of memories in one tenant transaction.
type AdminBatchDeleteRequest struct {
	TenantID  uuid.UUID
	ActorID   uuid.UUID
	MemoryIDs []uuid.UUID
	RequestID string
}
