package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"engram/internal/apperror"
	"engram/internal/auth"
	"engram/internal/project"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

const (
	defaultProjectListLimit = 50
	maxProjectListLimit     = 200
)

// ProjectLinkSummary describes an outbound link from one project/space to another.
type ProjectLinkSummary struct {
	TargetProjectID   uuid.UUID `json:"target_project_id"`
	TargetProjectName string    `json:"target_project_name"`
	TargetProjectKind string    `json:"target_project_kind"`
	TargetDescription string    `json:"target_description,omitempty"`
	RelationNote      string    `json:"relation_note,omitempty"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// ProjectDirectoryItem is one entry in the caller's readable project/space directory.
type ProjectDirectoryItem struct {
	ID                 uuid.UUID            `json:"id"`
	Name               string               `json:"name"`
	Kind               string               `json:"kind"`
	Description        string               `json:"description,omitempty"`
	Role               string               `json:"role"`
	MemoriesCount      int                  `json:"memories_count"`
	PinnedCount        int                  `json:"pinned_count"`
	LastMemoryAt       *time.Time           `json:"last_memory_at,omitempty"`
	UpdatedAt          time.Time            `json:"updated_at"`
	RelatedProjects    []ProjectLinkSummary `json:"related_projects,omitempty"`
	IncomingLinksCount int                  `json:"incoming_links_count,omitempty"`
}

// ListProjectsRequest lists active projects and spaces readable by the authenticated principal.
type ListProjectsRequest struct {
	Kind   string `json:"kind"`
	Query  string `json:"query"`
	Limit  int    `json:"limit"`
	Offset int    `json:"offset"`
}

// ListProjectsResponse returns the caller's readable projects/spaces directory.
type ListProjectsResponse struct {
	Items      []ProjectDirectoryItem `json:"items"`
	TotalCount int                    `json:"total_count"`
	HasMore    bool                   `json:"has_more"`
}

// UpdateProjectRequest updates the current project/space's name and/or description.
type UpdateProjectRequest struct {
	AgentName      string  `json:"agent_name"`
	ProjectContext string  `json:"project_context"`
	Name           *string `json:"name,omitempty"`
	Description    *string `json:"description,omitempty"`
	IdempotencyKey string  `json:"idempotency_key"`
}

// UpdateProjectResponse returns the updated project/space metadata.
type UpdateProjectResponse struct {
	Project project.ResolvedProject `json:"project"`
}

// LinkProjectRequest adds, updates, or deletes a directed (or bidirectional) link from the current project/space.
type LinkProjectRequest struct {
	AgentName         string `json:"agent_name"`
	ProjectContext    string `json:"project_context"`
	Action            string `json:"action"`
	TargetProjectID   string `json:"target_project_id"`
	TargetProjectName string `json:"target_project_name"`
	RelationNote      string `json:"relation_note"`
	Bidirectional     bool   `json:"bidirectional"`
	IdempotencyKey    string `json:"idempotency_key"`
}

// LinkProjectResponse confirms the link change and lists current readable outbound links.
type LinkProjectResponse struct {
	SourceProjectID uuid.UUID               `json:"source_project_id"`
	TargetProject   project.ResolvedProject `json:"target_project"`
	Action          string                  `json:"action"`
	Bidirectional   bool                    `json:"bidirectional"`
	Links           []ProjectLinkSummary    `json:"links"`
}

// ListProjects returns all active projects and spaces in the tenant readable by the caller.
func (s *Service) ListProjects(ctx context.Context, req ListProjectsRequest) (*ListProjectsResponse, error) {
	p, err := auth.FromContext(ctx)
	if err != nil {
		return nil, err
	}
	p, err = s.auth.VerifyPrincipalMembership(ctx, p.TenantID, p.PrincipalID)
	if err != nil {
		return nil, err
	}

	kindFilter := ""
	if strings.TrimSpace(req.Kind) != "" {
		kindFilter, err = project.NormalizeKind(req.Kind)
		if err != nil {
			return nil, err
		}
	}
	limit := req.Limit
	if limit <= 0 {
		limit = defaultProjectListLimit
	}
	if limit > maxProjectListLimit {
		limit = maxProjectListLimit
	}
	if req.Offset < 0 {
		return nil, apperror.New(apperror.CodeInvalidArgument, "offset must be >= 0")
	}

	args := []any{p.TenantID, p.PrincipalID}
	where := []string{
		"p.tenant_id = $1",
		"p.status = 'active'",
		"pm.principal_id = $2",
		"pm.role IN ('reader', 'writer')",
	}
	addArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	if kindFilter != "" {
		where = append(where, fmt.Sprintf("p.kind = %s", addArg(kindFilter)))
	}
	if q := strings.TrimSpace(req.Query); q != "" {
		pat := addArg("%" + escapeLike(q) + "%")
		where = append(where, fmt.Sprintf("(p.name ILIKE %s OR p.description ILIKE %s)", pat, pat))
	}
	whereSQL := strings.Join(where, " AND ")

	var totalCount int
	countSQL := fmt.Sprintf(`
		SELECT count(*)::int
		FROM projects p
		JOIN project_members pm ON pm.project_id = p.id
		WHERE %s
	`, whereSQL)
	if err := s.pool.QueryRow(ctx, countSQL, args...).Scan(&totalCount); err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "count readable projects", err)
	}

	limitPH := addArg(limit)
	offsetPH := addArg(req.Offset)
	listSQL := fmt.Sprintf(`
		SELECT
			p.id,
			p.name,
			p.kind,
			p.description,
			pm.role,
			COALESCE(ms.mem_count, 0)::int,
			COALESCE(ms.pin_count, 0)::int,
			ms.last_mem_at,
			p.updated_at
		FROM projects p
		JOIN project_members pm ON pm.project_id = p.id
		LEFT JOIN (
			SELECT
				project_id,
				count(*)::int AS mem_count,
				count(*) FILTER (WHERE is_pinned)::int AS pin_count,
				max(updated_at) AS last_mem_at
			FROM memories
			WHERE tenant_id = $1 AND scope = 'project' AND status = 'active' AND deleted_at IS NULL
			GROUP BY project_id
		) ms ON ms.project_id = p.id
		WHERE %s
		ORDER BY COALESCE(ms.last_mem_at, p.updated_at) DESC, p.name ASC, p.id ASC
		LIMIT %s OFFSET %s
	`, whereSQL, limitPH, offsetPH)

	rows, err := s.pool.Query(ctx, listSQL, args...)
	if err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "list readable projects", err)
	}
	defer rows.Close()

	items := make([]ProjectDirectoryItem, 0, limit)
	ids := make([]uuid.UUID, 0, limit)
	byID := make(map[uuid.UUID]int, limit)
	for rows.Next() {
		var item ProjectDirectoryItem
		var lastMem pgtype.Timestamptz
		if err := rows.Scan(
			&item.ID, &item.Name, &item.Kind, &item.Description, &item.Role,
			&item.MemoriesCount, &item.PinnedCount, &lastMem, &item.UpdatedAt,
		); err != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "scan readable project", err)
		}
		if lastMem.Valid {
			t := lastMem.Time
			item.LastMemoryAt = &t
		}
		byID[item.ID] = len(items)
		ids = append(ids, item.ID)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "iterate readable projects", err)
	}

	if len(ids) > 0 {
		// Load readable outbound links for listed projects
		linkRows, err := s.pool.Query(ctx, `
			SELECT pl.source_project_id, tp.id, tp.name, tp.kind, tp.description, pl.relation_note, pl.updated_at
			FROM project_links pl
			JOIN projects tp ON tp.id = pl.target_project_id AND tp.tenant_id = pl.tenant_id
			JOIN project_members tpm ON tpm.project_id = tp.id AND tpm.principal_id = $2
			WHERE pl.tenant_id = $1
			  AND pl.source_project_id = ANY($3)
			  AND tp.status = 'active'
			  AND tpm.role IN ('reader', 'writer')
			ORDER BY tp.name ASC, tp.id ASC
		`, p.TenantID, p.PrincipalID, ids)
		if err != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "query project links for directory", err)
		}
		defer linkRows.Close()
		for linkRows.Next() {
			var srcID uuid.UUID
			var ls ProjectLinkSummary
			if err := linkRows.Scan(&srcID, &ls.TargetProjectID, &ls.TargetProjectName, &ls.TargetProjectKind, &ls.TargetDescription, &ls.RelationNote, &ls.UpdatedAt); err != nil {
				return nil, apperror.Wrap(apperror.CodeInternalError, "scan project link", err)
			}
			if idx, ok := byID[srcID]; ok {
				items[idx].RelatedProjects = append(items[idx].RelatedProjects, ls)
			}
		}
		if err := linkRows.Err(); err != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "iterate project links", err)
		}

		// Load incoming readable link counts
		inRows, err := s.pool.Query(ctx, `
			SELECT pl.target_project_id, count(*)::int
			FROM project_links pl
			JOIN projects sp ON sp.id = pl.source_project_id AND sp.tenant_id = pl.tenant_id
			JOIN project_members spm ON spm.project_id = sp.id AND spm.principal_id = $2
			WHERE pl.tenant_id = $1
			  AND pl.target_project_id = ANY($3)
			  AND sp.status = 'active'
			  AND spm.role IN ('reader', 'writer')
			GROUP BY pl.target_project_id
		`, p.TenantID, p.PrincipalID, ids)
		if err != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "query incoming project link counts", err)
		}
		defer inRows.Close()
		for inRows.Next() {
			var tid uuid.UUID
			var cnt int
			if err := inRows.Scan(&tid, &cnt); err != nil {
				return nil, apperror.Wrap(apperror.CodeInternalError, "scan incoming link count", err)
			}
			if idx, ok := byID[tid]; ok {
				items[idx].IncomingLinksCount = cnt
			}
		}
		if err := inRows.Err(); err != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "iterate incoming link counts", err)
		}
	}

	return &ListProjectsResponse{
		Items:      items,
		TotalCount: totalCount,
		HasMore:    req.Offset+len(items) < totalCount,
	}, nil
}

// UpdateProject updates the name and/or description of the currently discovered project/space.
func (s *Service) UpdateProject(ctx context.Context, req UpdateProjectRequest) (*UpdateProjectResponse, error) {
	access, err := s.verifyAccess(ctx, req.ProjectContext)
	if err != nil {
		return nil, err
	}
	if err := s.rateLimiter.Allow(access.principal.PrincipalID); err != nil {
		return nil, err
	}
	agentName, err := normalizeAgentName(req.AgentName)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.IdempotencyKey) == "" || len(req.IdempotencyKey) > 128 {
		return nil, apperror.New(apperror.CodeInvalidArgument, "idempotency_key is required and must be <= 128 chars")
	}
	if access.claims.Mode != auth.ModeProject || access.claims.ProjectID == nil || !access.perms.CanWriteProject {
		return nil, apperror.New(apperror.CodeUnauthorized, "project writer permission required; call memory_discover to enter the target project or space first")
	}
	if req.Name == nil && req.Description == nil {
		return nil, apperror.New(apperror.CodeInvalidArgument, "provide at least one of name or description")
	}

	var newName *string
	if req.Name != nil {
		trimmed := strings.TrimSpace(*req.Name)
		if trimmed == "" || utf8.RuneCountInString(trimmed) > maxProjectNameChars {
			return nil, apperror.New(apperror.CodeInvalidArgument, "name must be non-empty and <= 200 chars")
		}
		newName = &trimmed
	}
	var newDesc *string
	if req.Description != nil {
		d, err := project.NormalizeDescription(*req.Description)
		if err != nil {
			return nil, err
		}
		newDesc = &d
	}

	projID := *access.claims.ProjectID
	reqHash := computeAgentRequestHash("project_update", agentName, map[string]any{
		"project_id":  projID,
		"name":        newName,
		"description": newDesc,
	})

	var resp UpdateProjectResponse
	err = s.runIdempotentWriteTx(ctx, access, "project_update", req.IdempotencyKey, reqHash, &resp, func(tx pgx.Tx) error {
		if err := project.LockRegistration(ctx, tx, access.principal.TenantID); err != nil {
			return err
		}
		var current project.ResolvedProject
		err := tx.QueryRow(ctx, `
			SELECT id, tenant_id, name, kind, description, marker
			FROM projects
			WHERE tenant_id = $1 AND id = $2 AND status = 'active'
			FOR UPDATE
		`, access.principal.TenantID, projID).Scan(
			&current.ID, &current.TenantID, &current.Name, &current.Kind, &current.Description, &current.Marker,
		)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return apperror.New(apperror.CodeProjectNotRegistered, "project or space not found")
			}
			return apperror.Wrap(apperror.CodeInternalError, "lock project for update", err)
		}

		updatedName := current.Name
		if newName != nil {
			updatedName = *newName
			var dup bool
			err := tx.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM projects
					WHERE tenant_id = $1 AND lower(btrim(name)) = lower(btrim($2)) AND id <> $3
				)
			`, access.principal.TenantID, updatedName, projID).Scan(&dup)
			if err != nil {
				return apperror.Wrap(apperror.CodeInternalError, "check duplicate project name", err)
			}
			if dup {
				return apperror.New(apperror.CodeProjectExists, "another project or space in this tenant already uses that name")
			}
		}
		updatedDesc := current.Description
		if newDesc != nil {
			updatedDesc = *newDesc
		}

		if _, err := tx.Exec(ctx, `
			UPDATE projects
			SET name = $1, description = $2, updated_at = now()
			WHERE tenant_id = $3 AND id = $4
		`, updatedName, updatedDesc, access.principal.TenantID, projID); err != nil {
			return registrationWriteError(err)
		}

		current.Name = updatedName
		current.Description = updatedDesc
		current.MatchedBy = "id"
		resp.Project = current
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

// LinkProject creates, updates, or deletes a link between the current project/space and another project/space.
func (s *Service) LinkProject(ctx context.Context, req LinkProjectRequest) (*LinkProjectResponse, error) {
	access, err := s.verifyAccess(ctx, req.ProjectContext)
	if err != nil {
		return nil, err
	}
	if err := s.rateLimiter.Allow(access.principal.PrincipalID); err != nil {
		return nil, err
	}
	agentName, err := normalizeAgentName(req.AgentName)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.IdempotencyKey) == "" || len(req.IdempotencyKey) > 128 {
		return nil, apperror.New(apperror.CodeInvalidArgument, "idempotency_key is required and must be <= 128 chars")
	}
	if access.claims.Mode != auth.ModeProject || access.claims.ProjectID == nil || !access.perms.CanWriteProject {
		return nil, apperror.New(apperror.CodeUnauthorized, "project writer permission required; call memory_discover to enter the source project or space first")
	}

	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action == "" {
		action = "upsert"
	}
	if action != "upsert" && action != "delete" {
		return nil, apperror.New(apperror.CodeInvalidArgument, "action must be 'upsert' or 'delete'")
	}

	note, err := project.NormalizeRelationNote(req.RelationNote)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.TargetProjectID) == "" && strings.TrimSpace(req.TargetProjectName) == "" {
		return nil, apperror.New(apperror.CodeInvalidArgument, "provide target_project_id or target_project_name")
	}
	if strings.TrimSpace(req.TargetProjectID) != "" && strings.TrimSpace(req.TargetProjectName) != "" {
		return nil, apperror.New(apperror.CodeInvalidArgument, "provide either target_project_id or target_project_name, not both")
	}

	sourceID := *access.claims.ProjectID
	reqHash := computeAgentRequestHash("project_link", agentName, map[string]any{
		"source_project_id":   sourceID,
		"action":              action,
		"target_project_id":   strings.TrimSpace(req.TargetProjectID),
		"target_project_name": strings.TrimSpace(req.TargetProjectName),
		"relation_note":       note,
		"bidirectional":       req.Bidirectional,
	})

	var resp LinkProjectResponse
	err = s.runIdempotentWriteTx(ctx, access, "project_link", req.IdempotencyKey, reqHash, &resp, func(tx pgx.Tx) error {
		target, err := resolveActiveProjectInTx(ctx, tx, access.principal.TenantID, req.TargetProjectID, req.TargetProjectName)
		if err != nil {
			return err
		}
		if target.ID == sourceID {
			return apperror.New(apperror.CodeInvalidArgument, "cannot link a project or space to itself")
		}
		targetRole, err := getProjectRoleInTx(ctx, tx, access.principal.TenantID, target.ID, access.principal.PrincipalID)
		if err != nil {
			return err
		}
		if !auth.CanReadProject(targetRole) {
			return apperror.New(apperror.CodeProjectNotRegistered, "target project or space not found")
		}
		if req.Bidirectional && !auth.CanWriteProject(targetRole) {
			return apperror.New(apperror.CodeUnauthorized, "writer permission on target project or space is required for bidirectional links")
		}

		switch action {
		case "upsert":
			if _, err := tx.Exec(ctx, `
				INSERT INTO project_links (tenant_id, source_project_id, target_project_id, relation_note)
				VALUES ($1, $2, $3, $4)
				ON CONFLICT (source_project_id, target_project_id)
				DO UPDATE SET relation_note = EXCLUDED.relation_note, updated_at = now()
			`, access.principal.TenantID, sourceID, target.ID, note); err != nil {
				return apperror.Wrap(apperror.CodeInternalError, "upsert project link", err)
			}
			if req.Bidirectional {
				if _, err := tx.Exec(ctx, `
					INSERT INTO project_links (tenant_id, source_project_id, target_project_id, relation_note)
					VALUES ($1, $2, $3, $4)
					ON CONFLICT (source_project_id, target_project_id)
					DO UPDATE SET relation_note = EXCLUDED.relation_note, updated_at = now()
				`, access.principal.TenantID, target.ID, sourceID, note); err != nil {
					return apperror.Wrap(apperror.CodeInternalError, "upsert reverse project link", err)
				}
			}
		case "delete":
			if _, err := tx.Exec(ctx, `
				DELETE FROM project_links
				WHERE tenant_id = $1 AND source_project_id = $2 AND target_project_id = $3
			`, access.principal.TenantID, sourceID, target.ID); err != nil {
				return apperror.Wrap(apperror.CodeInternalError, "delete project link", err)
			}
			if req.Bidirectional {
				if _, err := tx.Exec(ctx, `
					DELETE FROM project_links
					WHERE tenant_id = $1 AND source_project_id = $2 AND target_project_id = $3
				`, access.principal.TenantID, target.ID, sourceID); err != nil {
					return apperror.Wrap(apperror.CodeInternalError, "delete reverse project link", err)
				}
			}
		}

		links, err := loadOutboundLinksInTx(ctx, tx, access.principal.TenantID, access.principal.PrincipalID, sourceID)
		if err != nil {
			return err
		}

		resp = LinkProjectResponse{
			SourceProjectID: sourceID,
			TargetProject:   *target,
			Action:          action,
			Bidirectional:   req.Bidirectional,
			Links:           links,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

// loadRelatedProjects builds lightweight navigation cards for projects/spaces linked from sourceProjectID.
func (s *Service) loadRelatedProjects(ctx context.Context, tenantID, principalID, sourceProjectID uuid.UUID, settings IndexSettings) ([]RelatedProjectIndex, error) {
	maxProjects := settings.DiscoverRelatedProjectsLimit
	if maxProjects <= 0 {
		return nil, nil
	}
	pinnedLimit := settings.DiscoverRelatedPinnedLimit
	summaryRunes := settings.IndexSummaryMaxRunes
	if summaryRunes < 0 {
		summaryRunes = 0
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "begin related projects tx", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, `
		SELECT tp.id, tp.name, tp.kind, tp.description, pl.relation_note
		FROM project_links pl
		JOIN projects tp ON tp.id = pl.target_project_id AND tp.tenant_id = pl.tenant_id
		JOIN project_members tpm ON tpm.project_id = tp.id AND tpm.principal_id = $2
		WHERE pl.tenant_id = $1
		  AND pl.source_project_id = $3
		  AND tp.status = 'active'
		  AND tpm.role IN ('reader', 'writer')
		ORDER BY pl.updated_at DESC, tp.name ASC, tp.id ASC
		LIMIT $4
	`, tenantID, principalID, sourceProjectID, maxProjects)
	if err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "query related projects", err)
	}
	defer rows.Close()

	related := make([]RelatedProjectIndex, 0)
	for rows.Next() {
		var r RelatedProjectIndex
		if err := rows.Scan(&r.ID, &r.Name, &r.Kind, &r.Description, &r.RelationNote); err != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "scan related project", err)
		}
		r.CategoryStats = map[string]int{}
		r.Pinned = []IndexItem{}
		related = append(related, r)
	}
	if err := rows.Err(); err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "iterate related projects", err)
	}
	rows.Close()

	for i := range related {
		pid := related[i].ID
		scopeWhere, baseArgs, err := scopeIndexFilter("project", tenantID, &pid)
		if err != nil {
			return nil, err
		}
		catRows, err := tx.Query(ctx, fmt.Sprintf(`
			SELECT category, count(*)::int
			FROM memories
			WHERE %s
			GROUP BY category
		`, scopeWhere), baseArgs...)
		if err != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "query related project category stats", err)
		}
		for catRows.Next() {
			var cat string
			var cnt int
			if err := catRows.Scan(&cat, &cnt); err != nil {
				catRows.Close()
				return nil, apperror.Wrap(apperror.CodeInternalError, "scan related project category stats", err)
			}
			related[i].CategoryStats[cat] = cnt
			related[i].TotalCount += cnt
		}
		catErr := catRows.Err()
		catRows.Close()
		if catErr != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "iterate related project category stats", catErr)
		}

		if pinnedLimit > 0 {
			pinned, err := queryIndexItems(ctx, tx, scopeWhere, baseArgs, true, pinnedLimit, summaryRunes)
			if err != nil {
				return nil, err
			}
			related[i].Pinned = pinned
		}
	}

	return related, nil
}

// loadAvailableSpaces returns compact descriptors of readable spaces for global_only discovery.
func (s *Service) loadAvailableSpaces(ctx context.Context, tenantID, principalID uuid.UUID, limit int) (*SpaceDirectorySummary, error) {
	if limit <= 0 {
		return nil, nil
	}

	var totalCount int
	err := s.pool.QueryRow(ctx, `
		SELECT count(*)::int
		FROM projects p
		JOIN project_members pm ON pm.project_id = p.id
		WHERE p.tenant_id = $1
		  AND p.kind = 'space'
		  AND p.status = 'active'
		  AND pm.principal_id = $2
		  AND pm.role IN ('reader', 'writer')
	`, tenantID, principalID).Scan(&totalCount)
	if err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "count available spaces", err)
	}

	rows, err := s.pool.Query(ctx, `
		SELECT
			p.id,
			p.name,
			p.description,
			pm.role,
			COALESCE(ms.mem_count, 0)::int,
			p.updated_at,
			ms.last_mem_at
		FROM projects p
		JOIN project_members pm ON pm.project_id = p.id
		LEFT JOIN (
			SELECT project_id, count(*)::int AS mem_count, max(updated_at) AS last_mem_at
			FROM memories
			WHERE tenant_id = $1 AND scope = 'project' AND status = 'active' AND deleted_at IS NULL
			GROUP BY project_id
		) ms ON ms.project_id = p.id
		WHERE p.tenant_id = $1
		  AND p.kind = 'space'
		  AND p.status = 'active'
		  AND pm.principal_id = $2
		  AND pm.role IN ('reader', 'writer')
		ORDER BY COALESCE(ms.last_mem_at, p.updated_at) DESC, p.name ASC, p.id ASC
		LIMIT $3
	`, tenantID, principalID, limit)
	if err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "query available spaces", err)
	}
	defer rows.Close()

	items := make([]SpaceSummary, 0)
	for rows.Next() {
		var sp SpaceSummary
		var lastMem pgtype.Timestamptz
		if err := rows.Scan(&sp.ID, &sp.Name, &sp.Description, &sp.Role, &sp.MemoriesCount, &sp.UpdatedAt, &lastMem); err != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "scan available space", err)
		}
		if lastMem.Valid {
			t := lastMem.Time
			sp.LastMemoryAt = &t
		}
		items = append(items, sp)
	}
	if err := rows.Err(); err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "iterate available spaces", err)
	}

	return &SpaceDirectorySummary{
		Items:      items,
		TotalCount: totalCount,
		Truncated:  len(items) < totalCount,
	}, nil
}

// resolveActiveProjectInTx looks up an active project/space within tenantID by ID or case-insensitive name.
func resolveActiveProjectInTx(ctx context.Context, q rowQuerier, tenantID uuid.UUID, rawID, rawName string) (*project.ResolvedProject, error) {
	idStr := strings.TrimSpace(rawID)
	nameStr := strings.TrimSpace(rawName)
	var p project.ResolvedProject
	var err error
	if idStr != "" {
		pid, parseErr := uuid.Parse(idStr)
		if parseErr != nil {
			return nil, apperror.New(apperror.CodeInvalidArgument, "invalid target_project_id uuid")
		}
		err = q.QueryRow(ctx, `
			SELECT id, tenant_id, name, kind, description, marker
			FROM projects
			WHERE tenant_id = $1 AND id = $2 AND status = 'active'
		`, tenantID, pid).Scan(&p.ID, &p.TenantID, &p.Name, &p.Kind, &p.Description, &p.Marker)
		p.MatchedBy = "id"
	} else {
		err = q.QueryRow(ctx, `
			SELECT id, tenant_id, name, kind, description, marker
			FROM projects
			WHERE tenant_id = $1 AND lower(btrim(name)) = lower(btrim($2)) AND status = 'active'
		`, tenantID, nameStr).Scan(&p.ID, &p.TenantID, &p.Name, &p.Kind, &p.Description, &p.Marker)
		p.MatchedBy = "name"
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, apperror.New(apperror.CodeProjectNotRegistered, "target project or space not found")
		}
		return nil, apperror.Wrap(apperror.CodeInternalError, "resolve target project", err)
	}
	return &p, nil
}

// getProjectRoleInTx checks live project membership inside an active transaction.
func getProjectRoleInTx(ctx context.Context, q rowQuerier, tenantID, projectID, principalID uuid.UUID) (string, error) {
	var role string
	err := q.QueryRow(ctx, `
		SELECT pm.role
		FROM project_members pm
		JOIN projects p ON p.id = pm.project_id
		WHERE pm.project_id = $1
		  AND pm.principal_id = $2
		  AND p.tenant_id = $3
		  AND p.status = 'active'
	`, projectID, principalID, tenantID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", apperror.Wrap(apperror.CodeInternalError, "query project role", err)
	}
	return role, nil
}

func loadOutboundLinksInTx(ctx context.Context, tx pgx.Tx, tenantID, principalID, sourceProjectID uuid.UUID) ([]ProjectLinkSummary, error) {
	rows, err := tx.Query(ctx, `
		SELECT tp.id, tp.name, tp.kind, tp.description, pl.relation_note, pl.updated_at
		FROM project_links pl
		JOIN projects tp ON tp.id = pl.target_project_id AND tp.tenant_id = pl.tenant_id
		JOIN project_members tpm ON tpm.project_id = tp.id AND tpm.principal_id = $2
		WHERE pl.tenant_id = $1
		  AND pl.source_project_id = $3
		  AND tp.status = 'active'
		  AND tpm.role IN ('reader', 'writer')
		ORDER BY tp.name ASC, tp.id ASC
	`, tenantID, principalID, sourceProjectID)
	if err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "load outbound links", err)
	}
	defer rows.Close()
	links := make([]ProjectLinkSummary, 0)
	for rows.Next() {
		var ls ProjectLinkSummary
		if err := rows.Scan(&ls.TargetProjectID, &ls.TargetProjectName, &ls.TargetProjectKind, &ls.TargetDescription, &ls.RelationNote, &ls.UpdatedAt); err != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "scan outbound link", err)
		}
		links = append(links, ls)
	}
	if err := rows.Err(); err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "iterate outbound links", err)
	}
	return links, nil
}

func authorizeCachedProjectUpdate(ctx context.Context, tx pgx.Tx, access *verifiedAccess, raw []byte) error {
	var cached UpdateProjectResponse
	if err := json.Unmarshal(raw, &cached); err != nil {
		return apperror.Wrap(apperror.CodeInternalError, "decode cached project_update", err)
	}
	if access.claims.Mode != auth.ModeProject || access.claims.ProjectID == nil || *access.claims.ProjectID != cached.Project.ID || !access.perms.CanWriteProject {
		return apperror.New(apperror.CodeUnauthorized, "project writer permission required")
	}
	role, err := getProjectRoleInTx(ctx, tx, access.principal.TenantID, cached.Project.ID, access.principal.PrincipalID)
	if err != nil {
		return err
	}
	if !auth.CanWriteProject(role) {
		return apperror.New(apperror.CodeUnauthorized, "project writer permission required")
	}
	return nil
}

func authorizeCachedProjectLink(ctx context.Context, tx pgx.Tx, access *verifiedAccess, raw []byte) error {
	var cached LinkProjectResponse
	if err := json.Unmarshal(raw, &cached); err != nil {
		return apperror.Wrap(apperror.CodeInternalError, "decode cached project_link", err)
	}
	if access.claims.Mode != auth.ModeProject || access.claims.ProjectID == nil || *access.claims.ProjectID != cached.SourceProjectID || !access.perms.CanWriteProject {
		return apperror.New(apperror.CodeUnauthorized, "project writer permission required")
	}
	srcRole, err := getProjectRoleInTx(ctx, tx, access.principal.TenantID, cached.SourceProjectID, access.principal.PrincipalID)
	if err != nil {
		return err
	}
	if !auth.CanWriteProject(srcRole) {
		return apperror.New(apperror.CodeUnauthorized, "project writer permission required")
	}
	targetRole, err := getProjectRoleInTx(ctx, tx, access.principal.TenantID, cached.TargetProject.ID, access.principal.PrincipalID)
	if err != nil {
		return err
	}
	if !auth.CanReadProject(targetRole) {
		return apperror.New(apperror.CodeProjectNotRegistered, "target project or space not found")
	}
	if cached.Bidirectional && !auth.CanWriteProject(targetRole) {
		return apperror.New(apperror.CodeUnauthorized, "writer permission on target project or space is required for bidirectional links")
	}
	return nil
}
