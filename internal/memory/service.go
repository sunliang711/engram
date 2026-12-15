package memory

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"engram/internal/apperror"
	"engram/internal/auth"
	"engram/internal/config"
	"engram/internal/notify"
	"engram/internal/observability"
	"engram/internal/project"
	"engram/internal/security"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"
)

// Service implements all Engram Server core operations.
type Service struct {
	pool        *pgxpool.Pool
	cfg         config.Config
	auth        *auth.Authenticator
	signer      *auth.TokenSigner
	rateLimiter *auth.RateLimiter
	resolver    *project.Resolver
	hub         *notify.Hub
	metrics     *observability.Metrics
	log         zerolog.Logger
}

func NewService(
	pool *pgxpool.Pool,
	cfg config.Config,
	authenticator *auth.Authenticator,
	signer *auth.TokenSigner,
	rateLimiter *auth.RateLimiter,
	resolver *project.Resolver,
	hub *notify.Hub,
	metrics *observability.Metrics,
	log zerolog.Logger,
) *Service {
	return &Service{
		pool:        pool,
		cfg:         cfg,
		auth:        authenticator,
		signer:      signer,
		rateLimiter: rateLimiter,
		resolver:    resolver,
		hub:         hub,
		metrics:     metrics,
		log:         log,
	}
}

type verifiedAccess struct {
	principal   auth.Principal
	claims      *auth.ProjectContextClaims
	projectRole string
	perms       PermissionsInfo
}

// verifyAccess resolves live member grants for a signed project context.
func (s *Service) verifyAccess(ctx context.Context, projectContextToken string) (*verifiedAccess, error) {
	p, err := auth.FromContext(ctx)
	if err != nil {
		return nil, err
	}
	// Re-verify live tenant membership on every call (Section 6)
	p, err = s.auth.VerifyPrincipalMembership(ctx, p.TenantID, p.PrincipalID)
	if err != nil {
		return nil, err
	}
	claims, err := s.signer.VerifyProjectContext(projectContextToken, p.TenantID, p.PrincipalID)
	if err != nil {
		return nil, err
	}

	var projRole string
	if claims.Mode == auth.ModeProject && claims.ProjectID != nil {
		projRole, err = s.auth.GetProjectRole(ctx, p.TenantID, *claims.ProjectID, p.PrincipalID)
		if err != nil {
			return nil, err
		}
	}

	perms := PermissionsInfo{
		CanCreateProject:   p.CanCreateProject,
		TenantRole:         p.TenantRole,
		ProjectRole:        projRole,
		CanReadGlobal:      auth.CanReadGlobal(p.TenantRole),
		CanWriteGlobal:     auth.CanWriteGlobal(p.TenantRole),
		CanReadProject:     auth.CanReadProject(projRole),
		CanWriteProject:    auth.CanWriteProject(projRole),
		CanMaintainProject: false,
	}

	return &verifiedAccess{
		principal:   p,
		claims:      claims,
		projectRole: projRole,
		perms:       perms,
	}, nil
}

// Discover implements Section 7.1 memory_discover.
func (s *Service) Discover(ctx context.Context, req DiscoverRequest) (*DiscoverResponse, error) {
	p, err := auth.FromContext(ctx)
	if err != nil {
		return nil, err
	}
	p, err = s.auth.VerifyPrincipalMembership(ctx, p.TenantID, p.PrincipalID)
	if err != nil {
		return nil, err
	}

	wsPath, err := project.NormalizeRelPath(req.WorkspacePath)
	if err != nil {
		return nil, err
	}
	markerPath, err := project.NormalizeRelPath(req.MarkerPath)
	if err != nil {
		return nil, err
	}

	var resolvedProj *project.ResolvedProject
	var projRole string
	mode := auth.ModeGlobalOnly

	hasIdentityInput := strings.TrimSpace(req.ProjectID) != "" || strings.TrimSpace(req.ProjectName) != "" || strings.TrimSpace(req.ProjectMarker) != "" || len(req.Remotes) > 0
	if !hasIdentityInput && (wsPath != "" || markerPath != "") && !req.AllowGlobalOnly {
		return nil, apperror.New(apperror.CodeInvalidArgument, "cannot identify project from workspace_path or marker_path alone; provide remotes, project_marker, project_name, or project_id, or set allow_global_only=true")
	}
	if hasIdentityInput {
		proj, err := s.resolver.Resolve(ctx, p.TenantID, project.DiscoverInput{
			ProjectID:       req.ProjectID,
			ProjectName:     req.ProjectName,
			ProjectMarker:   req.ProjectMarker,
			MarkerPath:      req.MarkerPath,
			Remotes:         req.Remotes,
			WorkspacePath:   req.WorkspacePath,
			AllowGlobalOnly: req.AllowGlobalOnly,
		})
		if err != nil {
			var appErr *apperror.Error
			if errors.As(err, &appErr) && appErr.Code == apperror.CodeProjectNotRegistered && req.AllowGlobalOnly {
				resolvedProj = nil
				mode = auth.ModeGlobalOnly
			} else {
				if appErr != nil && appErr.Code == apperror.CodeProjectNotRegistered {
					return nil, appErr.WithDetails(map[string]any{
						"can_create_project": p.CanCreateProject,
						"hint":               "For a Git repository call project_register; for non-repository, ops, or troubleshooting tasks call project_list(kind='space') or register a space with project_register(kind='space').",
					})
				}
				return nil, err
			}
		} else {
			role, err := s.auth.GetProjectRole(ctx, p.TenantID, proj.ID, p.PrincipalID)
			if err != nil {
				return nil, err
			}
			if auth.CanReadProject(role) {
				resolvedProj = proj
				projRole = role
				mode = auth.ModeProject
			} else {
				// Valid tenant member without access to this specific project falls back to global_only mode (Section 5.1 Rule 6).
				resolvedProj = nil
				projRole = ""
				mode = auth.ModeGlobalOnly
			}
		}
	}

	var projIDPtr *uuid.UUID
	if resolvedProj != nil {
		id := resolvedProj.ID
		projIDPtr = &id
	}

	ctxToken, err := s.signer.SignProjectContext(p.TenantID, projIDPtr, p.PrincipalID, mode)
	if err != nil {
		return nil, err
	}

	indexSettings, err := s.GetIndexSettings(ctx)
	if err != nil {
		return nil, err
	}

	var globalIdx *ScopeIndex
	if !req.SkipGlobalIndex {
		globalIdx = &ScopeIndex{Pinned: []IndexItem{}, CategoryStats: map[string]int{}, Recent: []IndexItem{}}
		// Do not expose global titles, categories, or pinned content to project-only members.
		if auth.CanReadGlobal(p.TenantRole) {
			idx, err := s.buildScopeIndex(ctx, p.TenantID, "global", nil, indexSettings, req.IncludePinnedContent)
			if err != nil {
				return nil, err
			}
			globalIdx = &idx
		}
	}

	var projectIdx *ScopeIndex
	var relatedProjects []RelatedProjectIndex
	var availableSpaces *SpaceDirectorySummary
	if mode == auth.ModeProject && projIDPtr != nil {
		idx, err := s.buildScopeIndex(ctx, p.TenantID, "project", projIDPtr, indexSettings, req.IncludePinnedContent)
		if err != nil {
			return nil, err
		}
		projectIdx = &idx

		relatedProjects, err = s.loadRelatedProjects(ctx, p.TenantID, p.PrincipalID, *projIDPtr, indexSettings)
		if err != nil {
			return nil, err
		}
	} else {
		spaces, err := s.loadAvailableSpaces(ctx, p.TenantID, p.PrincipalID, indexSettings.DiscoverGlobalSpacesLimit)
		if err != nil {
			return nil, err
		}
		if spaces != nil && spaces.TotalCount > 0 {
			availableSpaces = spaces
		}
	}

	// A member with no readable scope receives a valid zero cursor, without tenant activity metadata.
	var latestCursor string
	if auth.CanReadGlobal(p.TenantRole) || auth.CanReadProject(projRole) {
		latestCursor, err = s.getLatestCursor(ctx, p.TenantID, projIDPtr)
	} else {
		latestCursor, err = s.signer.SignCursor(p.TenantID, projIDPtr, 0)
	}
	if err != nil {
		return nil, err
	}

	return &DiscoverResponse{
		ProjectContext: ctxToken,
		Mode:           mode,
		Project:        resolvedProj,
		Permissions: PermissionsInfo{
			CanCreateProject:   p.CanCreateProject,
			TenantRole:         p.TenantRole,
			ProjectRole:        projRole,
			CanReadGlobal:      auth.CanReadGlobal(p.TenantRole),
			CanWriteGlobal:     auth.CanWriteGlobal(p.TenantRole),
			CanReadProject:     auth.CanReadProject(projRole),
			CanWriteProject:    auth.CanWriteProject(projRole),
			CanMaintainProject: false,
		},
		GlobalIndex:     globalIdx,
		ProjectIndex:    projectIdx,
		RelatedProjects: relatedProjects,
		Spaces:          availableSpaces,
		LatestCursor:    latestCursor,
	}, nil
}

const indexContentMaxChars = 8192

func scopeIndexFilter(scope string, tenantID uuid.UUID, projectID *uuid.UUID) (string, []any, error) {
	switch scope {
	case "global":
		if projectID != nil {
			return "", nil, apperror.New(apperror.CodeInternalError, "global scope index cannot accept project_id")
		}
		return "tenant_id = $1 AND scope = 'global' AND project_id IS NULL AND status = 'active' AND deleted_at IS NULL", []any{tenantID}, nil
	case "project":
		if projectID == nil {
			return "", nil, apperror.New(apperror.CodeInternalError, "project scope index requires project_id")
		}
		return "tenant_id = $1 AND scope = 'project' AND project_id = $2 AND status = 'active' AND deleted_at IS NULL", []any{tenantID, *projectID}, nil
	default:
		return "", nil, apperror.New(apperror.CodeInternalError, "invalid scope for index")
	}
}

func resolveScopeIndexLimits(scope string, settings IndexSettings) (pinnedLimit, recentLimit, summaryRunes int) {
	pinnedLimit = settings.DiscoverPinnedLimit
	if pinnedLimit <= 0 {
		pinnedLimit = DefaultDiscoverPinnedLimit
	}
	recentLimit = settings.DiscoverGlobalRecentLimit
	if scope == "project" {
		recentLimit = settings.DiscoverProjectRecentLimit
		if recentLimit <= 0 {
			recentLimit = DefaultDiscoverProjectRecentLimit
		}
	} else if recentLimit <= 0 {
		recentLimit = DefaultDiscoverGlobalRecentLimit
	}
	summaryRunes = settings.IndexSummaryMaxRunes
	if summaryRunes < 0 {
		summaryRunes = 0
	}
	return pinnedLimit, recentLimit, summaryRunes
}

// buildScopeIndex reads one scope's discover catalog in a single snapshot. pinnedContent
// replaces the summaries of the listed pinned entries with their full bodies.
func (s *Service) buildScopeIndex(ctx context.Context, tenantID uuid.UUID, scope string, projectID *uuid.UUID, settings IndexSettings, pinnedContent bool) (ScopeIndex, error) {
	idx := ScopeIndex{
		Pinned:        []IndexItem{},
		CategoryStats: map[string]int{},
		Recent:        []IndexItem{},
	}

	scopeWhere, baseArgs, err := scopeIndexFilter(scope, tenantID, projectID)
	if err != nil {
		return idx, err
	}
	pinnedLimit, recentLimit, summaryRunes := resolveScopeIndexLimits(scope, settings)

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return idx, apperror.Wrap(apperror.CodeInternalError, "begin scope index tx", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// 1. Category counts
	stats, err := queryIndexStats(ctx, tx, scopeWhere, baseArgs)
	if err != nil {
		return idx, err
	}
	idx.CategoryStats = stats.categories
	idx.TotalCount = stats.total
	idx.PinnedTotalCount = stats.pinned

	// 2. Pinned items
	pinnedBody := indexSummaryBody(summaryRunes)
	if pinnedContent {
		pinnedBody = indexBody{full: true}
	}
	pinned, err := queryIndexItems(ctx, tx, scopeWhere, baseArgs, true, pinnedLimit, pinnedBody)
	if err != nil {
		return idx, err
	}
	idx.Pinned = pinned
	idx.PinnedTruncated = len(idx.Pinned) < idx.PinnedTotalCount

	// 3. Recent non-pinned items
	recent, err := queryIndexItems(ctx, tx, scopeWhere, baseArgs, false, recentLimit, indexSummaryBody(summaryRunes))
	if err != nil {
		return idx, err
	}
	idx.Recent = recent
	idx.Truncated = len(idx.Pinned)+len(idx.Recent) < idx.TotalCount

	return idx, nil
}

// indexStats counts the active memories of one index scope: per category, in total, and pinned.
type indexStats struct {
	categories map[string]int
	total      int
	pinned     int
}

func queryIndexStats(ctx context.Context, tx pgx.Tx, scopeWhere string, baseArgs []any) (indexStats, error) {
	stats := indexStats{categories: map[string]int{}}
	rows, err := tx.Query(ctx, fmt.Sprintf(`
		SELECT category, count(*)::int, count(*) FILTER (WHERE is_pinned)::int
		FROM memories
		WHERE %s
		GROUP BY category
	`, scopeWhere), baseArgs...)
	if err != nil {
		return stats, apperror.Wrap(apperror.CodeInternalError, "query category stats", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cat string
		var cnt, pinnedCnt int
		if err := rows.Scan(&cat, &cnt, &pinnedCnt); err != nil {
			return stats, apperror.Wrap(apperror.CodeInternalError, "scan category stats", err)
		}
		stats.categories[cat] = cnt
		stats.total += cnt
		stats.pinned += pinnedCnt
	}
	if err := rows.Err(); err != nil {
		return stats, apperror.Wrap(apperror.CodeInternalError, "iterate category stats", err)
	}
	return stats, nil
}

// indexBody selects what an index item carries of its memory's body: nothing, a summary of
// at most summaryRunes runes, or the full Markdown.
type indexBody struct {
	summaryRunes int
	full         bool
}

func indexSummaryBody(summaryRunes int) indexBody {
	return indexBody{summaryRunes: summaryRunes}
}

func queryIndexItems(ctx context.Context, tx pgx.Tx, scopeWhere string, baseArgs []any, pinned bool, limit int, body indexBody) ([]IndexItem, error) {
	pinnedPlaceholder := fmt.Sprintf("$%d", len(baseArgs)+1)
	limitPlaceholder := fmt.Sprintf("$%d", len(baseArgs)+2)
	contentExpr := "''"
	args := append(append([]any{}, baseArgs...), pinned, limit)
	switch {
	case body.full:
		contentExpr = "content_md"
	case body.summaryRunes > 0:
		contentPlaceholder := fmt.Sprintf("$%d", len(baseArgs)+3)
		contentExpr = fmt.Sprintf("left(content_md, %s)", contentPlaceholder)
		args = append(args, indexContentMaxChars)
	}

	rows, err := tx.Query(ctx, fmt.Sprintf(`
		SELECT id, category, title, %s, tags, updated_at
		FROM memories
		WHERE %s
		  AND is_pinned = %s
		ORDER BY updated_at DESC, id ASC
		LIMIT %s
	`, contentExpr, scopeWhere, pinnedPlaceholder, limitPlaceholder), args...)
	if err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "query scope index items", err)
	}
	defer rows.Close()

	items := []IndexItem{}
	for rows.Next() {
		item, err := scanIndexItem(rows, body)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "iterate scope index items", err)
	}
	return items, nil
}

// Query implements Section 7.2 memory_query and Section 11 Search Design.
func (s *Service) Query(ctx context.Context, req QueryRequest) (*QueryResponse, error) {
	access, err := s.verifyAccess(ctx, req.ProjectContext)
	if err != nil {
		return nil, err
	}

	projectScope := strings.ToLower(strings.TrimSpace(req.ProjectScope))
	if projectScope == "" {
		projectScope = "current"
	}
	switch projectScope {
	case "current", "related", "all_readable":
	default:
		return nil, apperror.New(apperror.CodeInvalidArgument, "project_scope must be 'current', 'related', or 'all_readable'")
	}
	if len(req.ProjectIDs) > 0 && projectScope != "current" {
		return nil, apperror.New(apperror.CodeInvalidArgument, "project_ids cannot be combined with project_scope='related' or 'all_readable'")
	}
	// project_ids and a non-default project_scope only select project containers, so they need project scope.
	projectSelectionRequested := len(req.ProjectIDs) > 0 || projectScope != "current"

	scopes := req.Scopes
	if len(scopes) == 0 {
		// Default searches include only scopes the member can currently read.
		if access.perms.CanReadGlobal {
			scopes = append(scopes, "global")
		}
		if projectSelectionRequested || (access.claims.Mode == auth.ModeProject && access.perms.CanReadProject) {
			scopes = append(scopes, "project")
		}
		if len(scopes) == 0 {
			return nil, apperror.New(apperror.CodeUnauthorized, "no readable memory scope")
		}
	}

	includeGlobal := false
	includeProject := false
	for _, sc := range scopes {
		switch sc {
		case "global":
			if !access.perms.CanReadGlobal {
				return nil, apperror.New(apperror.CodeUnauthorized, "no permission to read global memory")
			}
			includeGlobal = true
		case "project":
			// Explicit project selections are authorized per container by resolveQueryProjectIDs.
			if !projectSelectionRequested && (access.claims.Mode != auth.ModeProject || access.claims.ProjectID == nil || !access.perms.CanReadProject) {
				return nil, apperror.New(apperror.CodeUnauthorized, "no permission to read project memory")
			}
			includeProject = true
		default:
			return nil, apperror.New(apperror.CodeInvalidArgument, "invalid scope in scopes")
		}
	}
	if projectSelectionRequested && !includeProject {
		return nil, apperror.New(apperror.CodeInvalidArgument, "project_ids and project_scope require 'project' in scopes")
	}

	var targetProjectIDs []uuid.UUID
	if includeProject {
		targetProjectIDs, err = s.resolveQueryProjectIDs(ctx, access, projectScope, req.ProjectIDs)
		if err != nil {
			return nil, err
		}
	}

	statuses := req.Status
	if len(statuses) == 0 {
		statuses = []string{"active"}
	}
	for _, st := range statuses {
		if err := security.ValidateStatus(st); err != nil {
			return nil, err
		}
	}
	for _, cat := range req.Categories {
		if err := security.ValidateCategory(cat); err != nil {
			return nil, err
		}
	}

	limit := req.Limit
	if limit <= 0 {
		limit = s.cfg.Limits.DefaultQueryLimit
	}
	if limit > s.cfg.Limits.MaxQueryLimit {
		limit = s.cfg.Limits.MaxQueryLimit
	}

	q := strings.TrimSpace(req.Query)

	var qCur queryCursor
	if req.Cursor != nil && strings.TrimSpace(*req.Cursor) != "" {
		parsedCur, err := decodeQueryCursor(strings.TrimSpace(*req.Cursor))
		if err != nil {
			return nil, err
		}
		qCur = parsedCur
	}

	// If querying only project scope and the caller has no readable projects in the selected set, return empty cleanly.
	if !includeGlobal && len(targetProjectIDs) == 0 {
		var latestCursor string
		if access.perms.CanReadGlobal || access.perms.CanReadProject {
			latestCursor, err = s.getLatestCursor(ctx, access.principal.TenantID, access.claims.ProjectID)
		} else {
			latestCursor, err = s.signer.SignCursor(access.principal.TenantID, access.claims.ProjectID, 0)
		}
		if err != nil {
			return nil, err
		}
		return &QueryResponse{
			Items:        []MemorySummary{},
			LatestCursor: latestCursor,
		}, nil
	}

	var (
		args  []any
		where []string
	)
	addArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}

	// Mandatory scope condition (Section 11)
	tenantPlaceholder := addArg(access.principal.TenantID)
	where = append(where, fmt.Sprintf("m.tenant_id = %s", tenantPlaceholder))
	where = append(where, "m.deleted_at IS NULL")

	switch {
	case includeGlobal && len(targetProjectIDs) > 0:
		projPlaceholder := addArg(targetProjectIDs)
		where = append(where, fmt.Sprintf("(m.scope = 'global' OR (m.scope = 'project' AND m.project_id = ANY(%s)))", projPlaceholder))
	case includeGlobal:
		where = append(where, "m.scope = 'global'")
	case len(targetProjectIDs) > 0:
		projPlaceholder := addArg(targetProjectIDs)
		where = append(where, fmt.Sprintf("(m.scope = 'project' AND m.project_id = ANY(%s))", projPlaceholder))
	default:
		return nil, apperror.New(apperror.CodeInvalidArgument, "at least one scope must be specified")
	}

	statusPlaceholder := addArg(statuses)
	where = append(where, fmt.Sprintf("m.status = ANY(%s)", statusPlaceholder))

	if len(req.Categories) > 0 {
		catPlaceholder := addArg(req.Categories)
		where = append(where, fmt.Sprintf("m.category = ANY(%s)", catPlaceholder))
	}
	if len(req.Tags) > 0 {
		tagPlaceholder := addArg(req.Tags)
		where = append(where, fmt.Sprintf("m.tags @> %s", tagPlaceholder))
	}

	orderBy := "m.is_pinned DESC, m.updated_at DESC, m.id ASC"
	sqlOffset := 0
	if q == "" && qCur.IsPinned != nil && qCur.UpdatedAt != nil && qCur.ID != nil {
		// Keyset pagination for empty-query listing to avoid OFFSET drift
		pPin := addArg(*qCur.IsPinned)
		pUpd := addArg(*qCur.UpdatedAt)
		pID := addArg(*qCur.ID)
		where = append(where, fmt.Sprintf(`(
			(m.is_pinned = false AND %[1]s::boolean = true)
			OR (m.is_pinned = %[1]s::boolean AND m.updated_at < %[2]s)
			OR (m.is_pinned = %[1]s::boolean AND m.updated_at = %[2]s AND m.id > %[3]s)
		)`, pPin, pUpd, pID))
	} else {
		sqlOffset = qCur.Offset
	}

	if q != "" {
		qPlaceholder := addArg(q)
		likeEscaped := escapeLike(q)
		subPlaceholder := addArg("%" + likeEscaped + "%")
		prefixPlaceholder := addArg(likeEscaped + "%")
		runeCount := utf8.RuneCountInString(q)

		// Split multi-term queries into individual tokens for substring fallback
		tokens := strings.Fields(q)
		var tokenChecks []string
		for _, tok := range tokens {
			if tok == q {
				continue
			}
			tp := addArg("%" + escapeLike(tok) + "%")
			tokenChecks = append(tokenChecks, fmt.Sprintf("(m.title ILIKE %s OR m.content_md ILIKE %s)", tp, tp))
		}
		allTokensExpr := "false"
		if len(tokenChecks) > 0 {
			allTokensExpr = "(" + strings.Join(tokenChecks, " AND ") + ")"
		}

		if runeCount < 3 {
			// Short keyword (< 3 Unicode chars): FTS + exact/prefix + ILIKE substring fallback (Section 11 Step 5)
			where = append(where, fmt.Sprintf(`(
				lower(m.title) = lower(%s)
				OR m.title ILIKE %s
				OR m.content_md ILIKE %s
				OR m.fts_doc @@ websearch_to_tsquery('english', %s)
				OR %s
			)`, qPlaceholder, subPlaceholder, subPlaceholder, qPlaceholder, allTokensExpr))

			orderBy = fmt.Sprintf(`(
				(CASE WHEN lower(m.title) = lower(%[1]s) THEN 100.0 ELSE 0.0 END)
				+ (CASE WHEN m.title ILIKE %[3]s THEN 50.0 ELSE 0.0 END)
				+ (CASE WHEN m.title ILIKE %[2]s THEN 30.0 ELSE 0.0 END)
				+ (CASE WHEN m.content_md ILIKE %[2]s THEN 10.0 ELSE 0.0 END)
				+ coalesce(ts_rank_cd(m.fts_doc, websearch_to_tsquery('english', %[1]s)), 0.0) * 20.0
			) DESC, m.is_pinned DESC, m.updated_at DESC, m.id ASC`, qPlaceholder, subPlaceholder, prefixPlaceholder)
		} else {
			// >= 3 Unicode chars: Title exact/prefix + FTS + pg_trgm similarity + ILIKE fallback (Section 11 Steps 1, 3, 4, 6)
			where = append(where, fmt.Sprintf(`(
				lower(m.title) = lower(%[1]s)
				OR m.title ILIKE %[2]s
				OR m.content_md ILIKE %[2]s
				OR m.fts_doc @@ websearch_to_tsquery('english', %[1]s)
				OR similarity(m.title, %[1]s) >= 0.15
				OR word_similarity(%[1]s, m.content_md) >= 0.25
				OR %[3]s
			)`, qPlaceholder, subPlaceholder, allTokensExpr))

			orderBy = fmt.Sprintf(`(
				(CASE WHEN lower(m.title) = lower(%[1]s) THEN 100.0 ELSE 0.0 END)
				+ (CASE WHEN m.title ILIKE %[3]s THEN 50.0 ELSE 0.0 END)
				+ (CASE WHEN m.title ILIKE %[2]s THEN 25.0 ELSE 0.0 END)
				+ (CASE WHEN m.content_md ILIKE %[2]s THEN 10.0 ELSE 0.0 END)
				+ coalesce(ts_rank_cd(m.fts_doc, websearch_to_tsquery('english', %[1]s)), 0.0) * 20.0
				+ similarity(m.title, %[1]s) * 30.0
				+ word_similarity(%[1]s, m.content_md) * 15.0
			) DESC, m.is_pinned DESC, m.updated_at DESC, m.id ASC`, qPlaceholder, subPlaceholder, prefixPlaceholder)
		}
	}

	limitPlaceholder := addArg(limit + 1)
	offsetPlaceholder := addArg(sqlOffset)

	contentCol := "m.content_md"
	if req.OmitSummary {
		contentCol = "''"
	}
	sqlStr := fmt.Sprintf(`
		SELECT m.id, m.scope, m.project_id, COALESCE(p.name, ''), COALESCE(p.kind, ''),
		       m.category, m.title, %s, m.tags, m.is_pinned, m.status, m.version, m.updated_at
		FROM memories m
		LEFT JOIN projects p ON p.id = m.project_id
		WHERE %s
		ORDER BY %s
		LIMIT %s OFFSET %s
	`, contentCol, strings.Join(where, " AND "), orderBy, limitPlaceholder, offsetPlaceholder)

	rows, err := s.pool.Query(ctx, sqlStr, args...)
	if err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "execute memory query", err)
	}
	defer rows.Close()

	items := make([]MemorySummary, 0, limit)
	for rows.Next() {
		sum, err := scanMemorySummary(rows, q, req.OmitSummary)
		if err != nil {
			return nil, err
		}
		items = append(items, sum)
	}
	if err := rows.Err(); err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "iterate memory query rows", err)
	}

	var nextCursor *string
	if len(items) > limit {
		items = items[:limit]
		last := items[len(items)-1]
		nc := encodeQueryCursor(queryCursor{
			Offset:    qCur.Offset + limit,
			IsPinned:  &last.IsPinned,
			UpdatedAt: &last.UpdatedAt,
			ID:        &last.ID,
		})
		nextCursor = &nc
	}

	if q != "" && s.metrics != nil {
		s.metrics.ObserveSearch(len(items))
	}

	latestCursor, err := s.getLatestCursor(ctx, access.principal.TenantID, access.claims.ProjectID)
	if err != nil {
		return nil, err
	}

	return &QueryResponse{
		Items:        items,
		NextCursor:   nextCursor,
		LatestCursor: latestCursor,
	}, nil
}

// Read implements Section 7.3 memory_read.
func (s *Service) Read(ctx context.Context, req ReadRequest) (*ReadResponse, error) {
	access, err := s.verifyAccess(ctx, req.ProjectContext)
	if err != nil {
		return nil, err
	}
	if len(req.MemoryIDs) > 0 {
		return nil, apperror.New(apperror.CodeInvalidArgument, "memory_ids is answered by a batch read; use ReadMany")
	}
	memID, err := uuid.Parse(strings.TrimSpace(req.MemoryID))
	if err != nil {
		return nil, apperror.New(apperror.CodeInvalidArgument, "invalid memory_id uuid")
	}

	detail, err := s.loadReadableMemory(ctx, access, memID)
	if err != nil {
		return nil, err
	}

	if req.Version != nil {
		if *req.Version <= 0 {
			return nil, apperror.New(apperror.CodeInvalidArgument, "version must be positive")
		}
		var snapshotBytes []byte
		err := s.pool.QueryRow(ctx, `
			SELECT snapshot
			FROM memory_revisions
			WHERE tenant_id = $1 AND memory_id = $2 AND version = $3
		`, access.principal.TenantID, memID, *req.Version).Scan(&snapshotBytes)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, apperror.New(apperror.CodeMemoryNotFound, "requested memory version not found")
			}
			return nil, apperror.Wrap(apperror.CodeInternalError, "query memory revision", err)
		}
		var snapDetail MemoryDetail
		if err := json.Unmarshal(snapshotBytes, &snapDetail); err != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "unmarshal revision snapshot", err)
		}
		if snapDetail.ProjectName == "" && snapDetail.ProjectID != nil && detail.ProjectID != nil && *snapDetail.ProjectID == *detail.ProjectID {
			snapDetail.ProjectName = detail.ProjectName
			snapDetail.ProjectKind = detail.ProjectKind
		}
		latestCursor, err := s.getLatestCursor(ctx, access.principal.TenantID, access.claims.ProjectID)
		if err != nil {
			return nil, err
		}
		return &ReadResponse{
			Memory:       snapDetail,
			LatestCursor: latestCursor,
		}, nil
	}

	if detail.DeletedAt != nil {
		return nil, apperror.New(apperror.CodeMemoryNotFound, "memory not found")
	}

	latestCursor, err := s.getLatestCursor(ctx, access.principal.TenantID, access.claims.ProjectID)
	if err != nil {
		return nil, err
	}

	return &ReadResponse{
		Memory:       *detail,
		LatestCursor: latestCursor,
	}, nil
}

// Create implements Section 7.4 memory_create.
func (s *Service) Create(ctx context.Context, req CreateRequest, reqID string) (*WriteMemoryResponse, error) {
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
	if err := security.ValidateScope(req.Scope); err != nil {
		return nil, err
	}
	if err := security.ValidateCategory(req.Category); err != nil {
		return nil, err
	}
	tags := normalizeTags(req.Tags)
	refs := req.SourceRefs
	if refs == nil {
		refs = []security.SourceRef{}
	}
	if err := security.ValidateMemoryContent(s.cfg.Limits, req.Title, req.Content, tags, refs); err != nil {
		return nil, err
	}

	targetProjectID, err := s.resolveCreateTarget(ctx, access, req)
	if err != nil {
		return nil, err
	}

	reqHash := computeAgentRequestHash("memory_create", agentName, map[string]any{
		"scope":       req.Scope,
		"project_id":  targetProjectID,
		"category":    req.Category,
		"title":       strings.TrimSpace(req.Title),
		"content":     req.Content,
		"tags":        tags,
		"is_pinned":   req.IsPinned,
		"source_refs": refs,
	})

	var resp WriteMemoryResponse
	err = s.runIdempotentWriteTx(ctx, access, "memory_create", req.IdempotencyKey, reqHash, &resp, func(tx pgx.Tx) error {
		if err := s.requireLiveWriteAccess(ctx, tx, access, req.Scope, targetProjectID); err != nil {
			return err
		}
		now := time.Now().UTC()
		memID := uuid.New()
		cHash := security.ContentHash(req.Content)
		refsJSON, err := json.Marshal(refs)
		if err != nil {
			return apperror.Wrap(apperror.CodeInternalError, "marshal source_refs", err)
		}

		detail := MemoryDetail{
			ID:          memID,
			TenantID:    access.principal.TenantID,
			Scope:       req.Scope,
			ProjectID:   targetProjectID,
			Category:    req.Category,
			Title:       strings.TrimSpace(req.Title),
			Content:     req.Content,
			Tags:        tags,
			SourceRefs:  refs,
			IsPinned:    req.IsPinned,
			Status:      "active",
			Version:     1,
			ContentHash: cHash,
			CreatedBy:   access.principal.PrincipalID,
			UpdatedBy:   access.principal.PrincipalID,
			CreatedAt:   now,
			UpdatedAt:   now,

			CreatedAgent: agentName,
			UpdatedAgent: agentName,
		}

		_, err = tx.Exec(ctx, `
			INSERT INTO memories (
				id, tenant_id, scope, project_id, category, title, content_md,
				tags, source_refs, is_pinned, status, version, content_hash,
				created_by, updated_by, created_at, updated_at, created_agent, updated_agent
			) VALUES (
				$1, $2, $3, $4, $5, $6, $7,
				$8, $9, $10, $11, $12, $13,
				$14, $15, $16, $17, $18, $19
			)
		`,
			detail.ID, detail.TenantID, detail.Scope, detail.ProjectID, detail.Category, detail.Title, detail.Content,
			detail.Tags, refsJSON, detail.IsPinned, detail.Status, detail.Version, detail.ContentHash,
			detail.CreatedBy, detail.UpdatedBy, detail.CreatedAt, detail.UpdatedAt, detail.CreatedAgent, detail.UpdatedAgent,
		)
		if err != nil {
			return apperror.Wrap(apperror.CodeInternalError, "insert memory", err)
		}

		dups, err := findDuplicateCandidates(ctx, tx, detail.TenantID, detail.Scope, detail.ProjectID, detail.ContentHash, detail.ID)
		if err != nil {
			return err
		}

		if err := insertRevision(ctx, tx, detail, "create", access.principal.PrincipalID, reqID); err != nil {
			return err
		}

		evRev, err := s.appendEventLocked(ctx, tx, detail.TenantID, detail.ProjectID, detail.ID, "create", detail.Version, access.principal.PrincipalID)
		if err != nil {
			return err
		}

		latestCur, err := s.signer.SignCursor(access.principal.TenantID, access.claims.ProjectID, evRev)
		if err != nil {
			return err
		}

		resp = WriteMemoryResponse{
			Memory:              detail,
			DuplicateCandidates: dups,
			LatestCursor:        latestCur,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

// Update implements Section 7.5 memory_update and Section 9 Optimistic Locking.
func (s *Service) Update(ctx context.Context, req UpdateRequest, reqID string) (*WriteMemoryResponse, error) {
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
	memID, err := uuid.Parse(strings.TrimSpace(req.MemoryID))
	if err != nil {
		return nil, apperror.New(apperror.CodeInvalidArgument, "invalid memory_id uuid")
	}
	if req.ExpectedVersion <= 0 {
		return nil, apperror.New(apperror.CodeInvalidArgument, "expected_version must be > 0")
	}
	if isPatchEmpty(req.Patch) {
		return nil, apperror.New(apperror.CodeInvalidArgument, "patch must contain at least one field")
	}

	// Pre-validate patch fields before entering DB transaction
	if req.Patch.Category != nil {
		if err := security.ValidateCategory(*req.Patch.Category); err != nil {
			return nil, err
		}
	}
	if req.Patch.Status != nil {
		if err := security.ValidateStatus(*req.Patch.Status); err != nil {
			return nil, err
		}
	}
	if req.Patch.Title != nil {
		t := strings.TrimSpace(*req.Patch.Title)
		if t == "" || len(t) > s.cfg.Limits.MaxTitleBytes {
			return nil, apperror.New(apperror.CodeInvalidArgument, "invalid title length in patch")
		}
		if err := security.CheckTextSafety(t); err != nil {
			return nil, err
		}
	}
	if req.Patch.Content != nil {
		c := *req.Patch.Content
		if strings.TrimSpace(c) == "" || len(c) > s.cfg.Limits.MaxContentBytes {
			return nil, apperror.New(apperror.CodeInvalidArgument, "invalid content size in patch")
		}
		if err := security.CheckTextSafety(c); err != nil {
			return nil, err
		}
	}
	if req.Patch.Tags != nil {
		if err := security.ValidateTags(s.cfg.Limits, *req.Patch.Tags); err != nil {
			return nil, err
		}
	}
	if req.Patch.SourceRefs != nil {
		if err := security.ValidateSourceRefs(s.cfg.Limits, *req.Patch.SourceRefs); err != nil {
			return nil, err
		}
	}

	reqHash := computeAgentRequestHash("memory_update", agentName, map[string]any{
		"memory_id":        memID,
		"expected_version": req.ExpectedVersion,
		"patch":            req.Patch,
	})

	var resp WriteMemoryResponse
	err = s.runIdempotentWriteTx(ctx, access, "memory_update", req.IdempotencyKey, reqHash, &resp, func(tx pgx.Tx) error {
		current, err := s.loadMemoryForWriteCheck(ctx, tx, access, memID)
		if err != nil {
			return err
		}

		// Merge patch onto current values
		updated := *current
		if req.Patch.Category != nil {
			updated.Category = *req.Patch.Category
		}
		if req.Patch.Title != nil {
			updated.Title = strings.TrimSpace(*req.Patch.Title)
		}
		if req.Patch.Content != nil {
			updated.Content = *req.Patch.Content
			updated.ContentHash = security.ContentHash(updated.Content)
		}
		if req.Patch.Tags != nil {
			updated.Tags = normalizeTags(*req.Patch.Tags)
		}
		if req.Patch.SourceRefs != nil {
			updated.SourceRefs = *req.Patch.SourceRefs
		}
		if req.Patch.IsPinned != nil {
			updated.IsPinned = *req.Patch.IsPinned
		}
		if req.Patch.Status != nil {
			updated.Status = *req.Patch.Status
		}
		updated.UpdatedAgent = agentName
		updated.UpdatedBy = access.principal.PrincipalID
		updated.UpdatedAt = time.Now().UTC()

		refsJSON, err := json.Marshal(updated.SourceRefs)
		if err != nil {
			return apperror.Wrap(apperror.CodeInternalError, "marshal source_refs", err)
		}

		// Conditional SQL update with optimistic lock (Section 9)
		var newVersion int64
		err = tx.QueryRow(ctx, `
			UPDATE memories
			SET category = $1,
				title = $2,
				content_md = $3,
				tags = $4,
				source_refs = $5,
				is_pinned = $6,
				status = $7,
				content_hash = $8,
				version = version + 1,
				updated_by = $9,
				updated_at = $10,
				updated_agent = $14
			WHERE id = $11
			  AND tenant_id = $12
			  AND version = $13
			  AND deleted_at IS NULL
			RETURNING version
		`,
			updated.Category, updated.Title, updated.Content, updated.Tags,
			refsJSON, updated.IsPinned, updated.Status, updated.ContentHash,
			updated.UpdatedBy, updated.UpdatedAt,
			memID, access.principal.TenantID, req.ExpectedVersion, updated.UpdatedAgent,
		).Scan(&newVersion)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return s.conflictOrNotFoundError(ctx, tx, access, memID)
			}
			return apperror.Wrap(apperror.CodeInternalError, "update memory", err)
		}
		updated.Version = newVersion

		dups, err := findDuplicateCandidates(ctx, tx, updated.TenantID, updated.Scope, updated.ProjectID, updated.ContentHash, updated.ID)
		if err != nil {
			return err
		}

		if err := insertRevision(ctx, tx, updated, "update", access.principal.PrincipalID, reqID); err != nil {
			return err
		}

		evRev, err := s.appendEventLocked(ctx, tx, updated.TenantID, updated.ProjectID, updated.ID, "update", updated.Version, access.principal.PrincipalID)
		if err != nil {
			return err
		}

		latestCur, err := s.signer.SignCursor(access.principal.TenantID, access.claims.ProjectID, evRev)
		if err != nil {
			return err
		}

		resp = WriteMemoryResponse{
			Memory:              updated,
			DuplicateCandidates: dups,
			LatestCursor:        latestCur,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

// Delete implements Section 7.6 memory_delete (soft delete with optimistic lock).
func (s *Service) Delete(ctx context.Context, req DeleteRequest, reqID string) (*DeleteResponse, error) {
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
	memID, err := uuid.Parse(strings.TrimSpace(req.MemoryID))
	if err != nil {
		return nil, apperror.New(apperror.CodeInvalidArgument, "invalid memory_id uuid")
	}
	if req.ExpectedVersion <= 0 {
		return nil, apperror.New(apperror.CodeInvalidArgument, "expected_version must be > 0")
	}

	reqHash := computeAgentRequestHash("memory_delete", agentName, map[string]any{
		"memory_id":        memID,
		"expected_version": req.ExpectedVersion,
	})

	var resp DeleteResponse
	err = s.runIdempotentWriteTx(ctx, access, "memory_delete", req.IdempotencyKey, reqHash, &resp, func(tx pgx.Tx) error {
		current, err := s.loadMemoryForWriteCheck(ctx, tx, access, memID)
		if err != nil {
			return err
		}

		now := time.Now().UTC()
		var newVersion int64
		err = tx.QueryRow(ctx, `
			UPDATE memories
			SET deleted_at = $1,
				version = version + 1,
				updated_by = $2,
				updated_at = $1,
				updated_agent = $6
			WHERE id = $3
			  AND tenant_id = $4
			  AND version = $5
			  AND deleted_at IS NULL
			RETURNING version
		`, now, access.principal.PrincipalID, memID, access.principal.TenantID, req.ExpectedVersion, agentName).Scan(&newVersion)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return s.conflictOrNotFoundError(ctx, tx, access, memID)
			}
			return apperror.Wrap(apperror.CodeInternalError, "soft delete memory", err)
		}

		deletedSnap := *current
		deletedSnap.Version = newVersion
		deletedSnap.UpdatedAgent = agentName
		deletedSnap.UpdatedBy = access.principal.PrincipalID
		deletedSnap.UpdatedAt = now
		deletedSnap.DeletedAt = &now

		if err := insertRevision(ctx, tx, deletedSnap, "delete", access.principal.PrincipalID, reqID); err != nil {
			return err
		}

		evRev, err := s.appendEventLocked(ctx, tx, deletedSnap.TenantID, deletedSnap.ProjectID, deletedSnap.ID, "delete", deletedSnap.Version, access.principal.PrincipalID)
		if err != nil {
			return err
		}

		latestCur, err := s.signer.SignCursor(access.principal.TenantID, access.claims.ProjectID, evRev)
		if err != nil {
			return err
		}

		resp = DeleteResponse{
			MemoryID:     memID,
			Version:      newVersion,
			DeletedAt:    now,
			LatestCursor: latestCur,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

// Changes implements Section 7.7 memory_changes.
func (s *Service) Changes(ctx context.Context, req ChangesRequest) (*ChangesResponse, error) {
	access, err := s.verifyAccess(ctx, req.ProjectContext)
	if err != nil {
		return nil, err
	}

	var scopeProjID *uuid.UUID
	if access.claims.Mode == auth.ModeProject && access.claims.ProjectID != nil {
		if !access.perms.CanReadProject {
			return nil, apperror.New(apperror.CodeUnauthorized, "no permission to read project changes")
		}
		scopeProjID = access.claims.ProjectID
	}
	if scopeProjID == nil && !access.perms.CanReadGlobal {
		return nil, apperror.New(apperror.CodeUnauthorized, "no readable changes scope")
	}

	sinceRev, err := s.signer.VerifyCursor(strings.TrimSpace(req.Cursor), access.principal.TenantID, scopeProjID)
	if err != nil {
		return nil, err
	}

	limit := req.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}

	// Read current tenant high-water mark before scanning events so advancing cursor is safe.
	highWaterRev, err := s.getTenantHighWaterRevision(ctx, access.principal.TenantID)
	if err != nil {
		return nil, err
	}

	rows, err := s.pool.Query(ctx, `
		SELECT revision, project_id, memory_id, operation, memory_version, actor_id, created_at
		FROM memory_events
		WHERE tenant_id = $1
		  AND revision > $2
		  AND (($5::boolean AND project_id IS NULL) OR ($3::uuid IS NOT NULL AND project_id = $3))
		ORDER BY revision ASC
		LIMIT $4
	`, access.principal.TenantID, sinceRev, scopeProjID, limit+1, access.perms.CanReadGlobal)
	if err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "query memory_events", err)
	}
	defer rows.Close()

	events := make([]ChangeEvent, 0, limit)
	for rows.Next() {
		var ev ChangeEvent
		if err := rows.Scan(&ev.Revision, &ev.ProjectID, &ev.MemoryID, &ev.Operation, &ev.MemoryVersion, &ev.ActorID, &ev.CreatedAt); err != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "scan memory_event", err)
		}
		if ev.ProjectID == nil {
			ev.Scope = "global"
		} else {
			ev.Scope = "project"
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "iterate memory_events", err)
	}

	hasMore := false
	nextRev := sinceRev
	if len(events) > limit {
		hasMore = true
		events = events[:limit]
		nextRev = events[len(events)-1].Revision
	} else {
		// Section 8.6: when results < limit, advance cursor to tenant committed high-water mark
		if len(events) > 0 && events[len(events)-1].Revision > nextRev {
			nextRev = events[len(events)-1].Revision
		}
		if highWaterRev > nextRev {
			nextRev = highWaterRev
		}
	}

	nextCursor, err := s.signer.SignCursor(access.principal.TenantID, scopeProjID, nextRev)
	if err != nil {
		return nil, err
	}
	latestRev := highWaterRev
	if nextRev > latestRev {
		latestRev = nextRev
	}
	latestCursor, err := s.signer.SignCursor(access.principal.TenantID, scopeProjID, latestRev)
	if err != nil {
		return nil, err
	}

	return &ChangesResponse{
		Events:       events,
		NextCursor:   nextCursor,
		HasMore:      hasMore,
		LatestCursor: latestCursor,
	}, nil
}

// Promote implements Section 7.8 memory_promote.
func (s *Service) Promote(ctx context.Context, req PromoteRequest, reqID string) (*WriteMemoryResponse, error) {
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
	srcID, err := uuid.Parse(strings.TrimSpace(req.MemoryID))
	if err != nil {
		return nil, apperror.New(apperror.CodeInvalidArgument, "invalid memory_id uuid")
	}
	if req.ExpectedVersion <= 0 {
		return nil, apperror.New(apperror.CodeInvalidArgument, "expected_version must be > 0")
	}
	if req.Category != "" {
		if err := security.ValidateCategory(req.Category); err != nil {
			return nil, err
		}
	}
	if req.Title != "" {
		t := strings.TrimSpace(req.Title)
		if t == "" || len(t) > s.cfg.Limits.MaxTitleBytes {
			return nil, apperror.New(apperror.CodeInvalidArgument, "invalid title length")
		}
		if err := security.CheckTextSafety(t); err != nil {
			return nil, err
		}
	}
	if len(req.Tags) > 0 {
		if err := security.ValidateTags(s.cfg.Limits, req.Tags); err != nil {
			return nil, err
		}
	}

	reqHash := computeAgentRequestHash("memory_promote", agentName, map[string]any{
		"memory_id":        srcID,
		"expected_version": req.ExpectedVersion,
		"category":         req.Category,
		"title":            req.Title,
		"tags":             req.Tags,
		"is_pinned":        req.IsPinned,
	})

	var resp WriteMemoryResponse
	err = s.runIdempotentWriteTx(ctx, access, "memory_promote", req.IdempotencyKey, reqHash, &resp, func(tx pgx.Tx) error {
		srcMem, err := s.loadMemoryByID(ctx, tx, access.principal.TenantID, srcID)
		if err != nil {
			return err
		}
		if srcMem.DeletedAt != nil || !s.canReadMemory(access, srcMem) {
			return apperror.New(apperror.CodeMemoryNotFound, "memory not found")
		}
		if !access.perms.CanWriteGlobal {
			return apperror.New(apperror.CodeUnauthorized, "global write permission required to promote memory to global scope")
		}
		if srcMem.Scope != "project" {
			return apperror.New(apperror.CodeInvalidArgument, "only project memory can be promoted to global memory")
		}
		if srcMem.Version != req.ExpectedVersion {
			if s.metrics != nil {
				s.metrics.IncVersionConflict()
			}
			return apperror.New(apperror.CodeVersionConflict, "source memory version conflict").WithDetails(map[string]any{
				"memory_id":       srcMem.ID,
				"current_version": srcMem.Version,
			})
		}

		now := time.Now().UTC()
		newID := uuid.New()
		category := srcMem.Category
		if req.Category != "" {
			category = req.Category
		}
		title := srcMem.Title
		if req.Title != "" {
			title = strings.TrimSpace(req.Title)
		}
		tags := srcMem.Tags
		if len(req.Tags) > 0 {
			tags = normalizeTags(req.Tags)
		}
		isPinned := srcMem.IsPinned
		if req.IsPinned != nil {
			isPinned = *req.IsPinned
		}

		refsJSON, err := json.Marshal(srcMem.SourceRefs)
		if err != nil {
			return apperror.Wrap(apperror.CodeInternalError, "marshal source_refs", err)
		}

		srcIDCopy := srcMem.ID
		promoted := MemoryDetail{
			ID:             newID,
			TenantID:       access.principal.TenantID,
			Scope:          "global",
			ProjectID:      nil,
			Category:       category,
			Title:          title,
			Content:        srcMem.Content,
			Tags:           tags,
			SourceRefs:     srcMem.SourceRefs,
			IsPinned:       isPinned,
			Status:         "active",
			Version:        1,
			SourceMemoryID: &srcIDCopy,
			ContentHash:    srcMem.ContentHash,
			CreatedAgent:   agentName,
			UpdatedAgent:   agentName,
			CreatedBy:      access.principal.PrincipalID,
			UpdatedBy:      access.principal.PrincipalID,
			CreatedAt:      now,
			UpdatedAt:      now,
		}

		_, err = tx.Exec(ctx, `
			INSERT INTO memories (
				id, tenant_id, scope, project_id, category, title, content_md,
				tags, source_refs, is_pinned, status, version, source_memory_id,
				content_hash, created_by, updated_by, created_at, updated_at, created_agent, updated_agent
			) VALUES (
				$1, $2, 'global', NULL, $3, $4, $5,
				$6, $7, $8, 'active', 1, $9,
				$10, $11, $12, $13, $14, $15, $16
			)
		`,
			promoted.ID, promoted.TenantID, promoted.Category, promoted.Title, promoted.Content,
			promoted.Tags, refsJSON, promoted.IsPinned, promoted.SourceMemoryID,
			promoted.ContentHash, promoted.CreatedBy, promoted.UpdatedBy, promoted.CreatedAt, promoted.UpdatedAt, promoted.CreatedAgent, promoted.UpdatedAgent,
		)
		if err != nil {
			return apperror.Wrap(apperror.CodeInternalError, "insert promoted global memory", err)
		}

		// Section 7.8: only check duplicates within target Global scope; source Project Memory is not a duplicate
		dups, err := findDuplicateCandidates(ctx, tx, promoted.TenantID, "global", nil, promoted.ContentHash, promoted.ID)
		if err != nil {
			return err
		}

		if err := insertRevision(ctx, tx, promoted, "promote", access.principal.PrincipalID, reqID); err != nil {
			return err
		}

		evRev, err := s.appendEventLocked(ctx, tx, promoted.TenantID, nil, promoted.ID, "promote", promoted.Version, access.principal.PrincipalID)
		if err != nil {
			return err
		}

		latestCur, err := s.signer.SignCursor(access.principal.TenantID, access.claims.ProjectID, evRev)
		if err != nil {
			return err
		}

		resp = WriteMemoryResponse{
			Memory:              promoted,
			DuplicateCandidates: dups,
			LatestCursor:        latestCur,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &resp, nil
}

// Restore restores a soft-deleted memory (management operation for `memoryctl memory restore`, Section 7.6).
func (s *Service) Restore(ctx context.Context, req RestoreRequest) (*MemoryDetail, error) {
	return s.adminWrite(ctx, adminWriteSpec{
		tenantID: req.TenantID, actorID: req.ActorID, memoryID: req.MemoryID,
		expectedVersion: req.ExpectedVersion, requestID: req.RequestID,
		operation: "restore",
		check: func(current *MemoryDetail) error {
			if current.DeletedAt == nil {
				return apperror.New(apperror.CodeInvalidArgument, "memory is not deleted")
			}
			return nil
		},
		setSQL: "deleted_at = NULL",
		apply:  func(m *MemoryDetail, _ time.Time) { m.DeletedAt = nil },
	})
}

// AdminDelete soft-deletes a memory on behalf of the authenticated console admin.
func (s *Service) AdminDelete(ctx context.Context, req AdminDeleteRequest) (*MemoryDetail, error) {
	return s.adminWrite(ctx, adminWriteSpec{
		tenantID: req.TenantID, actorID: req.ActorID, memoryID: req.MemoryID,
		expectedVersion: req.ExpectedVersion, requestID: req.RequestID,
		operation: "delete",
		check: func(current *MemoryDetail) error {
			if current.DeletedAt != nil {
				return apperror.New(apperror.CodeInvalidArgument, "memory is already deleted")
			}
			return nil
		},
		setSQL: "deleted_at = $2",
		apply:  func(m *MemoryDetail, now time.Time) { m.DeletedAt = &now },
	})
}

// AdminSetPinned changes the pinned flag of an active memory from the management console.
func (s *Service) AdminSetPinned(ctx context.Context, req AdminPinRequest) (*MemoryDetail, error) {
	return s.adminWrite(ctx, adminWriteSpec{
		tenantID: req.TenantID, actorID: req.ActorID, memoryID: req.MemoryID,
		expectedVersion: req.ExpectedVersion, requestID: req.RequestID,
		operation: "update",
		check: func(current *MemoryDetail) error {
			if current.DeletedAt != nil {
				return apperror.New(apperror.CodeInvalidArgument, "memory is deleted")
			}
			if current.IsPinned == req.IsPinned {
				return apperror.New(apperror.CodeInvalidArgument, "memory pinned state is unchanged")
			}
			return nil
		},
		setSQL:  "is_pinned = $7",
		setArgs: []any{req.IsPinned},
		apply:   func(m *MemoryDetail, _ time.Time) { m.IsPinned = req.IsPinned },
	})
}

// AdminCreate creates a new global or project memory on behalf of the authenticated console admin.
func (s *Service) AdminCreate(ctx context.Context, req AdminCreateRequest) (*MemoryDetail, error) {
	p, err := s.auth.VerifyAdminActor(ctx, req.TenantID, req.ActorID)
	if err != nil {
		return nil, err
	}
	if err := security.ValidateScope(req.Scope); err != nil {
		return nil, err
	}
	if err := security.ValidateCategory(req.Category); err != nil {
		return nil, err
	}
	tags := normalizeTags(req.Tags)
	refs := []security.SourceRef{}
	if err := security.ValidateMemoryContent(s.cfg.Limits, req.Title, req.Content, tags, refs); err != nil {
		return nil, err
	}
	agentName := strings.TrimSpace(req.AgentName)
	if agentName == "" {
		agentName = "WebUI"
	}
	agentName, err = normalizeAgentName(agentName)
	if err != nil {
		return nil, err
	}
	if req.Scope == "global" {
		req.ProjectID = nil
	} else if req.ProjectID == nil {
		return nil, apperror.New(apperror.CodeInvalidArgument, "project_id is required for project scope")
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "begin admin create transaction", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if req.Scope == "project" {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE id = $1 AND tenant_id = $2)`, *req.ProjectID, req.TenantID).Scan(&exists); err != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "check project for admin create", err)
		}
		if !exists {
			return nil, apperror.New(apperror.CodeInvalidArgument, "project not found in tenant")
		}
	}

	now := time.Now().UTC()
	memID := uuid.New()
	cHash := security.ContentHash(req.Content)
	refsJSON, err := json.Marshal(refs)
	if err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "marshal source_refs", err)
	}
	detail := MemoryDetail{
		ID:           memID,
		TenantID:     req.TenantID,
		Scope:        req.Scope,
		ProjectID:    req.ProjectID,
		Category:     req.Category,
		Title:        strings.TrimSpace(req.Title),
		Content:      req.Content,
		Tags:         tags,
		SourceRefs:   refs,
		IsPinned:     req.IsPinned,
		Status:       "active",
		Version:      1,
		ContentHash:  cHash,
		CreatedBy:    p.PrincipalID,
		UpdatedBy:    p.PrincipalID,
		CreatedAt:    now,
		UpdatedAt:    now,
		CreatedAgent: agentName,
		UpdatedAgent: agentName,
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO memories (
			id, tenant_id, scope, project_id, category, title, content_md,
			tags, source_refs, is_pinned, status, version, content_hash,
			created_by, updated_by, created_at, updated_at, created_agent, updated_agent
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7,
			$8, $9, $10, $11, $12, $13,
			$14, $15, $16, $17, $18, $19
		)
	`,
		detail.ID, detail.TenantID, detail.Scope, detail.ProjectID, detail.Category, detail.Title, detail.Content,
		detail.Tags, refsJSON, detail.IsPinned, detail.Status, detail.Version, detail.ContentHash,
		detail.CreatedBy, detail.UpdatedBy, detail.CreatedAt, detail.UpdatedAt, detail.CreatedAgent, detail.UpdatedAgent,
	); err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "insert admin memory", err)
	}

	reqID := req.RequestID
	if reqID == "" {
		reqID = "webui-create-" + uuid.NewString()
	}
	if err := insertRevision(ctx, tx, detail, "create", p.PrincipalID, reqID); err != nil {
		return nil, err
	}
	if _, err := s.appendEventLocked(ctx, tx, detail.TenantID, detail.ProjectID, detail.ID, "create", detail.Version, p.PrincipalID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "commit admin create transaction", err)
	}
	return &detail, nil
}

// AdminUpdate edits an active memory on behalf of the authenticated console admin with optimistic locking.
func (s *Service) AdminUpdate(ctx context.Context, req AdminUpdateRequest) (*MemoryDetail, error) {
	if req.ExpectedVersion <= 0 {
		return nil, apperror.New(apperror.CodeInvalidArgument, "expected_version must be > 0")
	}
	if isPatchEmpty(req.Patch) {
		return nil, apperror.New(apperror.CodeInvalidArgument, "patch must contain at least one field")
	}
	p, err := s.auth.VerifyAdminActor(ctx, req.TenantID, req.ActorID)
	if err != nil {
		return nil, err
	}
	agentName := strings.TrimSpace(req.AgentName)
	if agentName == "" {
		agentName = "WebUI"
	}
	agentName, err = normalizeAgentName(agentName)
	if err != nil {
		return nil, err
	}
	if req.Patch.Category != nil {
		if err := security.ValidateCategory(*req.Patch.Category); err != nil {
			return nil, err
		}
	}
	if req.Patch.Status != nil {
		if err := security.ValidateStatus(*req.Patch.Status); err != nil {
			return nil, err
		}
	}
	if req.Patch.Title != nil {
		t := strings.TrimSpace(*req.Patch.Title)
		if t == "" || len(t) > s.cfg.Limits.MaxTitleBytes {
			return nil, apperror.New(apperror.CodeInvalidArgument, "invalid title length in patch")
		}
		if err := security.CheckTextSafety(t); err != nil {
			return nil, err
		}
	}
	if req.Patch.Content != nil {
		c := *req.Patch.Content
		if strings.TrimSpace(c) == "" || len(c) > s.cfg.Limits.MaxContentBytes {
			return nil, apperror.New(apperror.CodeInvalidArgument, "invalid content size in patch")
		}
		if err := security.CheckTextSafety(c); err != nil {
			return nil, err
		}
	}
	if req.Patch.Tags != nil {
		if err := security.ValidateTags(s.cfg.Limits, normalizeTags(*req.Patch.Tags)); err != nil {
			return nil, err
		}
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "begin admin update transaction", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	current, err := s.loadMemoryByID(ctx, tx, req.TenantID, req.MemoryID)
	if err != nil {
		return nil, err
	}
	if current.DeletedAt != nil {
		return nil, apperror.New(apperror.CodeInvalidArgument, "cannot edit a deleted memory; restore it first")
	}

	updated := *current
	if req.Patch.Category != nil {
		updated.Category = *req.Patch.Category
	}
	if req.Patch.Title != nil {
		updated.Title = strings.TrimSpace(*req.Patch.Title)
	}
	if req.Patch.Content != nil {
		updated.Content = *req.Patch.Content
		updated.ContentHash = security.ContentHash(updated.Content)
	}
	if req.Patch.Tags != nil {
		updated.Tags = normalizeTags(*req.Patch.Tags)
	}
	if req.Patch.IsPinned != nil {
		updated.IsPinned = *req.Patch.IsPinned
	}
	if req.Patch.Status != nil {
		updated.Status = *req.Patch.Status
	}
	updated.UpdatedAgent = agentName
	updated.UpdatedBy = p.PrincipalID
	updated.UpdatedAt = time.Now().UTC()

	var newVersion int64
	err = tx.QueryRow(ctx, `
		UPDATE memories
		SET category = $1,
			title = $2,
			content_md = $3,
			tags = $4,
			is_pinned = $5,
			status = $6,
			content_hash = $7,
			version = version + 1,
			updated_by = $8,
			updated_at = $9,
			updated_agent = $10
		WHERE id = $11 AND tenant_id = $12 AND version = $13 AND deleted_at IS NULL
		RETURNING version
	`,
		updated.Category, updated.Title, updated.Content, updated.Tags,
		updated.IsPinned, updated.Status, updated.ContentHash,
		updated.UpdatedBy, updated.UpdatedAt, updated.UpdatedAgent,
		req.MemoryID, req.TenantID, req.ExpectedVersion,
	).Scan(&newVersion)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, apperror.New(apperror.CodeVersionConflict, "version mismatch: memory was modified concurrently")
		}
		return nil, apperror.Wrap(apperror.CodeInternalError, "update admin memory", err)
	}
	updated.Version = newVersion

	reqID := req.RequestID
	if reqID == "" {
		reqID = "webui-update-" + uuid.NewString()
	}
	if err := insertRevision(ctx, tx, updated, "update", p.PrincipalID, reqID); err != nil {
		return nil, err
	}
	if _, err := s.appendEventLocked(ctx, tx, updated.TenantID, updated.ProjectID, updated.ID, "update", updated.Version, p.PrincipalID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "commit admin update transaction", err)
	}
	return &updated, nil
}

// AdminBatchDelete soft-deletes selected active memories within a tenant in one transaction.
func (s *Service) AdminBatchDelete(ctx context.Context, req AdminBatchDeleteRequest) (int, error) {
	if len(req.MemoryIDs) == 0 {
		return 0, nil
	}
	p, err := s.auth.VerifyAdminActor(ctx, req.TenantID, req.ActorID)
	if err != nil {
		return 0, err
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, apperror.Wrap(apperror.CodeInternalError, "begin batch delete transaction", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	rows, err := tx.Query(ctx, `
		SELECT id, version
		FROM memories
		WHERE tenant_id = $1 AND id = ANY($2) AND deleted_at IS NULL
		ORDER BY id
		FOR UPDATE
	`, req.TenantID, req.MemoryIDs)
	if err != nil {
		return 0, apperror.Wrap(apperror.CodeInternalError, "lock memories for batch delete", err)
	}
	var targets []MemoryVersion
	for rows.Next() {
		var mv MemoryVersion
		if err := rows.Scan(&mv.ID, &mv.Version); err != nil {
			rows.Close()
			return 0, apperror.Wrap(apperror.CodeInternalError, "scan batch delete target", err)
		}
		targets = append(targets, mv)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, apperror.Wrap(apperror.CodeInternalError, "iterate batch delete targets", err)
	}
	if len(targets) == 0 {
		return 0, nil
	}

	now := time.Now().UTC()
	reqID := req.RequestID
	if reqID == "" {
		reqID = "webui-batch-delete-" + uuid.NewString()
	}
	for _, target := range targets {
		current, err := s.loadMemoryByID(ctx, tx, req.TenantID, target.ID)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE memories
			SET deleted_at = $1, version = version + 1, updated_by = $2, updated_at = $1, updated_agent = ''
			WHERE id = $3 AND tenant_id = $4 AND version = $5 AND deleted_at IS NULL
		`, now, p.PrincipalID, target.ID, req.TenantID, target.Version); err != nil {
			return 0, apperror.Wrap(apperror.CodeInternalError, "batch delete memory", err)
		}
		deleted := *current
		deleted.Version = target.Version + 1
		deleted.UpdatedAgent = ""
		deleted.UpdatedBy = p.PrincipalID
		deleted.UpdatedAt = now
		deleted.DeletedAt = &now
		if err := insertRevision(ctx, tx, deleted, "delete", p.PrincipalID, reqID+"-"+target.ID.String()); err != nil {
			return 0, err
		}
		if _, err := s.appendEventLocked(ctx, tx, deleted.TenantID, deleted.ProjectID, deleted.ID, "delete", deleted.Version, p.PrincipalID); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, apperror.Wrap(apperror.CodeInternalError, "commit batch delete transaction", err)
	}
	return len(targets), nil
}

// PurgeDigest fingerprints a set of memory versions independent of order, so a purge can prove
// it removes exactly what a backup contained.
func PurgeDigest(items []MemoryVersion) string {
	lines := make([]string, 0, len(items))
	for _, item := range items {
		lines = append(lines, fmt.Sprintf("%s:%d", item.ID, item.Version))
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

// AdminPurge removes every memory matching the request in one transaction, after proving the
// target set still matches the digest of the backup taken beforehand. Soft purges record a delete
// revision and event per memory. Permanent purges remove the memory rows, their revision snapshots,
// and cached idempotent responses carrying their content; memories that were still active get a
// final delete event so change-feed clients observe the removal.
func (s *Service) AdminPurge(ctx context.Context, req AdminPurgeRequest) (int, error) {
	if req.Mode == "" {
		req.Mode = PurgeSoft
	}
	if req.Mode != PurgeSoft && req.Mode != PurgeHard && req.Mode != PurgeTrash {
		return 0, apperror.New(apperror.CodeInvalidArgument, "invalid purge mode")
	}
	if req.Scope != "" && req.Scope != "global" && req.Scope != "project" {
		return 0, apperror.New(apperror.CodeInvalidArgument, "invalid scope")
	}
	if req.ProjectID != nil && req.Scope != "project" {
		return 0, apperror.New(apperror.CodeInvalidArgument, "project purge requires project scope")
	}
	p, err := s.auth.VerifyAdminActor(ctx, req.TenantID, req.ActorID)
	if err != nil {
		return 0, err
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, apperror.Wrap(apperror.CodeInternalError, "begin purge transaction", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	where := "tenant_id = $1"
	switch req.Mode {
	case PurgeSoft:
		where += " AND deleted_at IS NULL"
	case PurgeTrash:
		where += " AND deleted_at IS NOT NULL"
	}
	args := []any{req.TenantID}
	if req.Scope != "" {
		args = append(args, req.Scope)
		where += fmt.Sprintf(" AND scope = $%d", len(args))
	}
	if req.ProjectID != nil {
		args = append(args, *req.ProjectID)
		where += fmt.Sprintf(" AND project_id = $%d", len(args))
	}
	if req.MemoryID != nil {
		args = append(args, *req.MemoryID)
		where += fmt.Sprintf(" AND id = $%d", len(args))
	}
	type purgeTarget struct {
		MemoryVersion
		projectID *uuid.UUID
		active    bool
	}
	rows, err := tx.Query(ctx, `SELECT id, version, project_id, deleted_at IS NULL FROM memories WHERE `+where+` ORDER BY id FOR UPDATE`, args...)
	if err != nil {
		return 0, apperror.Wrap(apperror.CodeInternalError, "lock memories for purge", err)
	}
	var targets []purgeTarget
	var versions []MemoryVersion
	for rows.Next() {
		var item purgeTarget
		if err := rows.Scan(&item.ID, &item.Version, &item.projectID, &item.active); err != nil {
			rows.Close()
			return 0, apperror.Wrap(apperror.CodeInternalError, "scan purge target", err)
		}
		targets = append(targets, item)
		versions = append(versions, item.MemoryVersion)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, apperror.Wrap(apperror.CodeInternalError, "iterate purge targets", err)
	}
	if PurgeDigest(versions) != req.Digest {
		return 0, apperror.New(apperror.CodeVersionConflict, "memories changed after the backup was taken")
	}
	if len(targets) == 0 {
		return 0, nil
	}

	now := time.Now().UTC()
	reqID := req.RequestID
	if reqID == "" {
		reqID = "cli-purge-" + uuid.NewString()
	}
	if req.Mode == PurgeSoft {
		for _, target := range targets {
			current, err := s.loadMemoryByID(ctx, tx, req.TenantID, target.ID)
			if err != nil {
				return 0, err
			}
			if _, err := tx.Exec(ctx, `
				UPDATE memories
				SET deleted_at = $1, version = version + 1, updated_by = $2, updated_at = $1, updated_agent = ''
				WHERE id = $3 AND tenant_id = $4 AND version = $5 AND deleted_at IS NULL
			`, now, p.PrincipalID, target.ID, req.TenantID, target.Version); err != nil {
				return 0, apperror.Wrap(apperror.CodeInternalError, "purge memory", err)
			}
			deleted := *current
			deleted.Version = target.Version + 1
			deleted.UpdatedAgent = ""
			deleted.UpdatedBy = p.PrincipalID
			deleted.UpdatedAt = now
			deleted.DeletedAt = &now
			if err := insertRevision(ctx, tx, deleted, "delete", p.PrincipalID, reqID+"-"+target.ID.String()); err != nil {
				return 0, err
			}
			if _, err := s.appendEventLocked(ctx, tx, deleted.TenantID, deleted.ProjectID, deleted.ID, "delete", deleted.Version, p.PrincipalID); err != nil {
				return 0, err
			}
		}
	} else {
		ids := make([]uuid.UUID, 0, len(targets))
		idStrings := make([]string, 0, len(targets))
		for _, target := range targets {
			ids = append(ids, target.ID)
			idStrings = append(idStrings, target.ID.String())
		}
		for _, statement := range []struct {
			sql  string
			args []any
			what string
		}{
			// Promotion provenance pointing at a removed memory no longer resolves.
			{`UPDATE memories SET source_memory_id = NULL WHERE source_memory_id = ANY($1)`, []any{ids}, "clear promotion links"},
			{`DELETE FROM memory_revisions WHERE memory_id = ANY($1)`, []any{ids}, "delete memory revisions"},
			{`DELETE FROM idempotency_requests WHERE tenant_id = $1 AND (response_json->'memory'->>'id' = ANY($2) OR response_json->>'memory_id' = ANY($2))`, []any{req.TenantID, idStrings}, "delete cached responses"},
			{`DELETE FROM memories WHERE tenant_id = $1 AND id = ANY($2)`, []any{req.TenantID, ids}, "delete memories"},
		} {
			if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
				return 0, apperror.Wrap(apperror.CodeInternalError, statement.what, err)
			}
		}
		for _, target := range targets {
			if !target.active {
				continue
			}
			if _, err := s.appendEventLocked(ctx, tx, req.TenantID, target.projectID, target.ID, "delete", target.Version+1, p.PrincipalID); err != nil {
				return 0, err
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, apperror.Wrap(apperror.CodeInternalError, "commit purge transaction", err)
	}
	return len(targets), nil
}

// adminWriteSpec describes one management-console state change: the permission it needs,
// the precondition on the current row, and the column assignment that performs it.
type adminWriteSpec struct {
	tenantID, actorID, memoryID uuid.UUID
	expectedVersion             int64
	requestID                   string
	operation                   string
	check                       func(*MemoryDetail) error
	// setSQL is spliced into the UPDATE; $1 is the actor, $2 the timestamp, $7 onward are setArgs.
	setSQL  string
	setArgs []any
	apply   func(*MemoryDetail, time.Time)
}

// adminWrite applies a versioned change on behalf of the console admin, recording the
// revision snapshot and change event in the same transaction as the update.
func (s *Service) adminWrite(ctx context.Context, spec adminWriteSpec) (*MemoryDetail, error) {
	if spec.expectedVersion <= 0 {
		return nil, apperror.New(apperror.CodeInvalidArgument, "expected_version must be > 0")
	}
	p, err := s.auth.VerifyAdminActor(ctx, spec.tenantID, spec.actorID)
	if err != nil {
		return nil, err
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "begin "+spec.operation+" transaction", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	current, err := s.loadMemoryByID(ctx, tx, spec.tenantID, spec.memoryID)
	if err != nil {
		return nil, err
	}

	if err := spec.check(current); err != nil {
		return nil, err
	}
	if current.Version != spec.expectedVersion {
		if s.metrics != nil {
			s.metrics.IncVersionConflict()
		}
		return nil, apperror.New(apperror.CodeVersionConflict, "memory version conflict").WithDetails(map[string]any{
			"memory_id":       current.ID,
			"current_version": current.Version,
		})
	}

	now := time.Now().UTC()
	args := append([]any{p.PrincipalID, now, spec.memoryID, p.TenantID, spec.expectedVersion, current.DeletedAt != nil}, spec.setArgs...)
	var newVersion int64
	err = tx.QueryRow(ctx, `
		UPDATE memories
		SET `+spec.setSQL+`,
			version = version + 1,
			updated_by = $1,
			updated_agent = '',
			updated_at = $2
		WHERE id = $3
		  AND tenant_id = $4
		  AND version = $5
		  AND (deleted_at IS NOT NULL) = $6
		RETURNING version
	`, args...).Scan(&newVersion)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, apperror.New(apperror.CodeVersionConflict, "memory version conflict")
		}
		return nil, apperror.Wrap(apperror.CodeInternalError, spec.operation+" memory", err)
	}

	changed := *current
	spec.apply(&changed, now)
	changed.Version = newVersion
	changed.UpdatedAgent = ""
	changed.UpdatedBy = p.PrincipalID
	changed.UpdatedAt = now

	reqID := spec.requestID
	if reqID == "" {
		reqID = "cli-" + spec.operation + "-" + uuid.NewString()
	}
	if err := insertRevision(ctx, tx, changed, spec.operation, p.PrincipalID, reqID); err != nil {
		return nil, err
	}
	if _, err := s.appendEventLocked(ctx, tx, changed.TenantID, changed.ProjectID, changed.ID, spec.operation, changed.Version, p.PrincipalID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "commit "+spec.operation+" transaction", err)
	}
	return &changed, nil
}

// loadMemoryForWriteCheck enforces the Section 9 error decision matrix:
// 1. Not found, deleted, or no read permission -> MEMORY_NOT_FOUND
// 2. Has read permission, but lacks write permission -> UNAUTHORIZED
// 3. Version mismatch -> handled either here or on conditional UPDATE
func (s *Service) loadMemoryForWriteCheck(ctx context.Context, q rowQuerier, access *verifiedAccess, memID uuid.UUID) (*MemoryDetail, error) {
	mem, err := s.loadMemoryByID(ctx, q, access.principal.TenantID, memID)
	if err != nil {
		return nil, err
	}
	if mem.DeletedAt != nil || !s.canReadMemory(access, mem) {
		return nil, apperror.New(apperror.CodeMemoryNotFound, "memory not found")
	}

	if mem.Scope == "global" {
		if !access.perms.CanWriteGlobal {
			return nil, apperror.New(apperror.CodeUnauthorized, "global write permission required")
		}
	} else {
		if !access.perms.CanWriteProject {
			return nil, apperror.New(apperror.CodeUnauthorized, "project write permission required to change project memory")
		}
	}
	return mem, nil
}

func (s *Service) conflictOrNotFoundError(ctx context.Context, q rowQuerier, access *verifiedAccess, memID uuid.UUID) error {
	mem, err := s.loadMemoryByID(ctx, q, access.principal.TenantID, memID)
	if err != nil {
		return err
	}
	if mem.DeletedAt != nil || !s.canReadMemory(access, mem) {
		return apperror.New(apperror.CodeMemoryNotFound, "memory not found")
	}
	if s.metrics != nil {
		s.metrics.IncVersionConflict()
	}
	return apperror.New(apperror.CodeVersionConflict, "expected_version does not match current version").WithDetails(map[string]any{
		"memory_id":       mem.ID,
		"current_version": mem.Version,
	})
}

func (s *Service) canReadMemory(access *verifiedAccess, mem *MemoryDetail) bool {
	if mem.TenantID != access.principal.TenantID {
		return false
	}
	if mem.Scope == "global" {
		return access.perms.CanReadGlobal
	}
	if mem.Scope == "project" && mem.ProjectID != nil {
		if access.claims.Mode != auth.ModeProject || access.claims.ProjectID == nil {
			return false
		}
		if *access.claims.ProjectID != *mem.ProjectID {
			return false
		}
		return access.perms.CanReadProject
	}
	return false
}

// canReadMemoryAuthorized checks live read permission for any memory in the tenant (including cross-project reads).
func (s *Service) canReadMemoryAuthorized(ctx context.Context, q rowQuerier, access *verifiedAccess, mem *MemoryDetail) (bool, error) {
	if mem.TenantID != access.principal.TenantID {
		return false, nil
	}
	if mem.Scope == "global" {
		return access.perms.CanReadGlobal, nil
	}
	if mem.Scope == "project" && mem.ProjectID != nil {
		if access.claims.Mode == auth.ModeProject && access.claims.ProjectID != nil && *access.claims.ProjectID == *mem.ProjectID {
			return access.perms.CanReadProject, nil
		}
		role, err := getProjectRoleInTx(ctx, q, access.principal.TenantID, *mem.ProjectID, access.principal.PrincipalID)
		if err != nil {
			return false, err
		}
		return auth.CanReadProject(role), nil
	}
	return false, nil
}

// resolveQueryProjectIDs computes the active, authorized project IDs to search for memory_query.
func (s *Service) resolveQueryProjectIDs(ctx context.Context, access *verifiedAccess, projectScope string, rawIDs []string) ([]uuid.UUID, error) {
	tenantID := access.principal.TenantID
	principalID := access.principal.PrincipalID

	if len(rawIDs) > 0 {
		seen := make(map[uuid.UUID]bool, len(rawIDs))
		parsed := make([]uuid.UUID, 0, len(rawIDs))
		for _, raw := range rawIDs {
			pid, err := uuid.Parse(strings.TrimSpace(raw))
			if err != nil {
				return nil, apperror.New(apperror.CodeInvalidArgument, "invalid project_id in project_ids")
			}
			if !seen[pid] {
				seen[pid] = true
				parsed = append(parsed, pid)
			}
		}
		rows, err := s.pool.Query(ctx, `
			SELECT p.id
			FROM projects p
			JOIN project_members pm ON pm.project_id = p.id
			WHERE p.tenant_id = $1
			  AND p.id = ANY($2)
			  AND p.status = 'active'
			  AND pm.principal_id = $3
			  AND pm.role IN ('reader', 'writer')
		`, tenantID, parsed, principalID)
		if err != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "verify project_ids permissions", err)
		}
		defer rows.Close()
		allowed := make([]uuid.UUID, 0, len(parsed))
		for rows.Next() {
			var pid uuid.UUID
			if err := rows.Scan(&pid); err != nil {
				return nil, apperror.Wrap(apperror.CodeInternalError, "scan authorized project_id", err)
			}
			allowed = append(allowed, pid)
		}
		if err := rows.Err(); err != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "iterate authorized project_ids", err)
		}
		if len(allowed) != len(parsed) {
			return nil, apperror.New(apperror.CodeUnauthorized, "no permission to read one or more requested projects")
		}
		return allowed, nil
	}

	switch projectScope {
	case "current":
		if access.claims.Mode != auth.ModeProject || access.claims.ProjectID == nil || !access.perms.CanReadProject {
			return nil, apperror.New(apperror.CodeUnauthorized, "no permission to read project memory")
		}
		return []uuid.UUID{*access.claims.ProjectID}, nil

	case "related":
		if access.claims.Mode != auth.ModeProject || access.claims.ProjectID == nil || !access.perms.CanReadProject {
			return nil, apperror.New(apperror.CodeUnauthorized, "project_scope='related' requires a discovered project context")
		}
		currentID := *access.claims.ProjectID
		rows, err := s.pool.Query(ctx, `
			SELECT tp.id
			FROM project_links pl
			JOIN projects tp ON tp.id = pl.target_project_id AND tp.tenant_id = pl.tenant_id
			JOIN project_members tpm ON tpm.project_id = tp.id AND tpm.principal_id = $2
			WHERE pl.tenant_id = $1
			  AND pl.source_project_id = $3
			  AND tp.status = 'active'
			  AND tpm.role IN ('reader', 'writer')
		`, tenantID, principalID, currentID)
		if err != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "query related project_ids", err)
		}
		defer rows.Close()
		ids := []uuid.UUID{currentID}
		for rows.Next() {
			var pid uuid.UUID
			if err := rows.Scan(&pid); err != nil {
				return nil, apperror.Wrap(apperror.CodeInternalError, "scan related project_id", err)
			}
			if pid != currentID {
				ids = append(ids, pid)
			}
		}
		if err := rows.Err(); err != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "iterate related project_ids", err)
		}
		return ids, nil

	case "all_readable":
		rows, err := s.pool.Query(ctx, `
			SELECT p.id
			FROM projects p
			JOIN project_members pm ON pm.project_id = p.id
			WHERE p.tenant_id = $1
			  AND p.status = 'active'
			  AND pm.principal_id = $2
			  AND pm.role IN ('reader', 'writer')
		`, tenantID, principalID)
		if err != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "query all readable project_ids", err)
		}
		defer rows.Close()
		ids := make([]uuid.UUID, 0)
		for rows.Next() {
			var pid uuid.UUID
			if err := rows.Scan(&pid); err != nil {
				return nil, apperror.Wrap(apperror.CodeInternalError, "scan readable project_id", err)
			}
			ids = append(ids, pid)
		}
		if err := rows.Err(); err != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "iterate readable project_ids", err)
		}
		return ids, nil

	default:
		return nil, apperror.New(apperror.CodeInvalidArgument, "invalid project_scope")
	}
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// loadMemoryByID reads content and both member and self-reported agent attribution.
func (s *Service) loadMemoryByID(ctx context.Context, q rowQuerier, tenantID, memID uuid.UUID) (*MemoryDetail, error) {
	return s.scanMemoryByID(ctx, q, tenantID, memID, false)
}

func (s *Service) loadMemoryByIDForUpdate(ctx context.Context, q rowQuerier, tenantID, memID uuid.UUID) (*MemoryDetail, error) {
	return s.scanMemoryByID(ctx, q, tenantID, memID, true)
}

func (s *Service) scanMemoryByID(ctx context.Context, q rowQuerier, tenantID, memID uuid.UUID, forUpdate bool) (*MemoryDetail, error) {
	var (
		m        MemoryDetail
		refsJSON []byte
	)
	lockClause := ""
	if forUpdate {
		lockClause = " FOR UPDATE OF m"
	}
	err := q.QueryRow(ctx, `
		SELECT m.id, m.tenant_id, m.scope, m.project_id, COALESCE(p.name, ''), COALESCE(p.kind, ''),
		       m.category, m.title, m.content_md,
		       m.tags, m.source_refs, m.is_pinned, m.status, m.version, m.source_memory_id,
		       m.content_hash, m.created_by, m.updated_by, m.created_at, m.updated_at, m.deleted_at, m.created_agent, m.updated_agent
		FROM memories m
		LEFT JOIN projects p ON p.id = m.project_id
		WHERE m.id = $1 AND m.tenant_id = $2`+lockClause, memID, tenantID).Scan(
		&m.ID, &m.TenantID, &m.Scope, &m.ProjectID, &m.ProjectName, &m.ProjectKind,
		&m.Category, &m.Title, &m.Content,
		&m.Tags, &refsJSON, &m.IsPinned, &m.Status, &m.Version, &m.SourceMemoryID,
		&m.ContentHash, &m.CreatedBy, &m.UpdatedBy, &m.CreatedAt, &m.UpdatedAt, &m.DeletedAt, &m.CreatedAgent, &m.UpdatedAgent,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, apperror.New(apperror.CodeMemoryNotFound, "memory not found")
		}
		return nil, apperror.Wrap(apperror.CodeInternalError, "load memory by id", err)
	}
	if len(refsJSON) > 0 {
		if err := json.Unmarshal(refsJSON, &m.SourceRefs); err != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "unmarshal source_refs", err)
		}
	}
	if m.SourceRefs == nil {
		m.SourceRefs = []security.SourceRef{}
	}
	if m.Tags == nil {
		m.Tags = []string{}
	}
	return &m, nil
}

// appendEventLocked acquires the tenant-level transaction advisory lock (Section 8.6),
// inserts the memory_events row so revision order strictly matches commit order, and executes pg_notify.
func (s *Service) appendEventLocked(
	ctx context.Context,
	tx pgx.Tx,
	tenantID uuid.UUID,
	projectID *uuid.UUID,
	memoryID uuid.UUID,
	operation string,
	memoryVersion int64,
	actorID uuid.UUID,
) (int64, error) {
	start := time.Now()
	_, err := tx.Exec(ctx, `
		SELECT pg_advisory_xact_lock(
			hashtextextended('memory-events:' || $1::text, 0)
		)
	`, tenantID.String())
	if err != nil {
		return 0, apperror.Wrap(apperror.CodeInternalError, "acquire tenant event advisory lock", err)
	}

	var revision int64
	var createdAt time.Time
	err = tx.QueryRow(ctx, `
		INSERT INTO memory_events (
			tenant_id, project_id, memory_id, operation, memory_version, actor_id
		) VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING revision, created_at
	`, tenantID, projectID, memoryID, operation, memoryVersion, actorID).Scan(&revision, &createdAt)
	if err != nil {
		return 0, apperror.Wrap(apperror.CodeInternalError, "insert memory_event", err)
	}

	payload, err := json.Marshal(notify.EventPayload{
		TenantID:      tenantID,
		ProjectID:     projectID,
		EventRevision: revision,
		CommittedAt:   createdAt,
	})
	if err == nil {
		_, _ = tx.Exec(ctx, `SELECT pg_notify($1, $2)`, notify.ChannelName, string(payload))
	}

	if s.metrics != nil {
		s.metrics.ObserveEventLag(time.Since(start))
	}
	return revision, nil
}

// runIdempotentWriteTx executes fn inside a READ COMMITTED transaction guarded by idempotency_requests (Section 8.7 & 9).
func (s *Service) runIdempotentWriteTx(
	ctx context.Context,
	access *verifiedAccess,
	toolName string,
	idemKey string,
	reqHash string,
	outResp any,
	fn func(tx pgx.Tx) error,
) error {
	p := access.principal
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return apperror.Wrap(apperror.CodeInternalError, "begin transaction", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	lockTimeoutMs := s.cfg.Database.LockTimeout.Milliseconds()
	if lockTimeoutMs <= 0 {
		lockTimeoutMs = 3000
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL lock_timeout = '%dms'", lockTimeoutMs)); err != nil {
		return apperror.Wrap(apperror.CodeInternalError, "set lock_timeout", err)
	}

	// Clean up any expired idempotency row for this exact key
	_, err = tx.Exec(ctx, `
		DELETE FROM idempotency_requests
		WHERE tenant_id = $1
		  AND principal_id = $2
		  AND tool_name = $3
		  AND idempotency_key = $4
		  AND expires_at <= now()
	`, p.TenantID, p.PrincipalID, toolName, idemKey)
	if err != nil {
		if isLockTimeoutError(err) {
			return apperror.New(apperror.CodeIdempotencyInProgress, "another request with the same idempotency_key is currently in progress")
		}
		return apperror.Wrap(apperror.CodeInternalError, "cleanup expired idempotency key", err)
	}

	idemID := uuid.New()
	expiresAt := time.Now().UTC().Add(s.cfg.Limits.IdempotencyTTL)
	var insertedID uuid.UUID
	err = tx.QueryRow(ctx, `
		INSERT INTO idempotency_requests (
			id, tenant_id, principal_id, tool_name, idempotency_key, request_hash, status, expires_at
		) VALUES ($1, $2, $3, $4, $5, $6, 'in_progress', $7)
		ON CONFLICT (tenant_id, principal_id, tool_name, idempotency_key) DO NOTHING
		RETURNING id
	`, idemID, p.TenantID, p.PrincipalID, toolName, idemKey, reqHash, expiresAt).Scan(&insertedID)

	if err != nil {
		if isLockTimeoutError(err) {
			return apperror.New(apperror.CodeIdempotencyInProgress, "another request with the same idempotency_key is currently in progress")
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return apperror.Wrap(apperror.CodeInternalError, "insert idempotency_request", err)
		}

		// Conflict hit: another transaction already committed a record with this key
		var existingHash, existingStatus string
		var respBytes []byte
		qErr := tx.QueryRow(ctx, `
			SELECT request_hash, status, response_json
			FROM idempotency_requests
			WHERE tenant_id = $1
			  AND principal_id = $2
			  AND tool_name = $3
			  AND idempotency_key = $4
		`, p.TenantID, p.PrincipalID, toolName, idemKey).Scan(&existingHash, &existingStatus, &respBytes)
		if qErr != nil {
			return apperror.Wrap(apperror.CodeInternalError, "load existing idempotency_request", qErr)
		}
		if existingHash != reqHash {
			return apperror.New(apperror.CodeIdempotencyConflict, "idempotency_key was already used with different request parameters")
		}
		if existingStatus != "completed" || len(respBytes) == 0 {
			s.log.Error().
				Str("tenant_id", p.TenantID.String()).
				Str("tool", toolName).
				Str("idempotency_key", idemKey).
				Msg("detected abnormally committed in_progress idempotency record")
			return apperror.New(apperror.CodeIdempotencyInProgress, "idempotent request is in an incomplete state")
		}
		// Replays must obey current grants and project context, just like a new write.
		if err := s.authorizeCachedWrite(ctx, tx, access, toolName, respBytes); err != nil {
			return err
		}
		if s.metrics != nil {
			s.metrics.IncIdempotencyHit()
		}
		if err := json.Unmarshal(respBytes, outResp); err != nil {
			return apperror.Wrap(apperror.CodeInternalError, "unmarshal cached idempotent response", err)
		}
		return nil
	}

	if err := fn(tx); err != nil {
		return err
	}

	respBytes, err := json.Marshal(outResp)
	if err != nil {
		return apperror.Wrap(apperror.CodeInternalError, "marshal idempotent response", err)
	}

	_, err = tx.Exec(ctx, `
		UPDATE idempotency_requests
		SET status = 'completed',
			response_json = $1
		WHERE id = $2
	`, respBytes, insertedID)
	if err != nil {
		return apperror.Wrap(apperror.CodeInternalError, "complete idempotency_request", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return apperror.Wrap(apperror.CodeInternalError, "commit write transaction", err)
	}
	return nil
}

func insertRevision(ctx context.Context, tx pgx.Tx, detail MemoryDetail, operation string, actorID uuid.UUID, reqID string) error {
	if reqID == "" {
		reqID = uuid.NewString()
	}
	snapBytes, err := json.Marshal(detail)
	if err != nil {
		return apperror.Wrap(apperror.CodeInternalError, "marshal revision snapshot", err)
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO memory_revisions (
			tenant_id, memory_id, version, operation, snapshot, actor_id, request_id, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
	`, detail.TenantID, detail.ID, detail.Version, operation, snapBytes, actorID, reqID, detail.UpdatedAt)
	if err != nil {
		return apperror.Wrap(apperror.CodeInternalError, "insert memory_revision", err)
	}
	return nil
}

func findDuplicateCandidates(
	ctx context.Context,
	tx pgx.Tx,
	tenantID uuid.UUID,
	scope string,
	projectID *uuid.UUID,
	contentHash string,
	excludeID uuid.UUID,
) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `
		SELECT id
		FROM memories
		WHERE tenant_id = $1
		  AND scope = $2
		  AND ($3::uuid IS NULL OR project_id = $3)
		  AND content_hash = $4
		  AND id <> $5
		  AND deleted_at IS NULL
		ORDER BY updated_at DESC
		LIMIT 5
	`, tenantID, scope, projectID, contentHash, excludeID)
	if err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "query duplicate candidates", err)
	}
	defer rows.Close()

	var dups []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, apperror.Wrap(apperror.CodeInternalError, "scan duplicate candidate", err)
		}
		dups = append(dups, id)
	}
	return dups, rows.Err()
}

func (s *Service) getTenantHighWaterRevision(ctx context.Context, tenantID uuid.UUID) (int64, error) {
	var rev int64
	err := s.pool.QueryRow(ctx, `
		SELECT coalesce(max(revision), 0)
		FROM memory_events
		WHERE tenant_id = $1
	`, tenantID).Scan(&rev)
	if err != nil {
		return 0, apperror.Wrap(apperror.CodeInternalError, "query high-water revision", err)
	}
	return rev, nil
}

func (s *Service) getLatestCursor(ctx context.Context, tenantID uuid.UUID, projectID *uuid.UUID) (string, error) {
	rev, err := s.getTenantHighWaterRevision(ctx, tenantID)
	if err != nil {
		return "", err
	}
	return s.signer.SignCursor(tenantID, projectID, rev)
}

func scanIndexItem(rows pgx.Rows, body indexBody) (IndexItem, error) {
	var (
		item    IndexItem
		content string
	)
	err := rows.Scan(
		&item.ID,
		&item.Category,
		&item.Title,
		&content,
		&item.Tags,
		&item.UpdatedAt,
	)
	if err != nil {
		return item, apperror.Wrap(apperror.CodeInternalError, "scan index item", err)
	}
	switch {
	case body.full:
		item.Content = content
	case body.summaryRunes > 0:
		item.Summary = summarizeContent(content, "", body.summaryRunes)
	}
	return item, nil
}

// scanMemorySummary scans one memory_query row; omitSummary leaves Summary empty.
func scanMemorySummary(rows pgx.Rows, query string, omitSummary bool) (MemorySummary, error) {
	var (
		sum     MemorySummary
		content string
	)
	err := rows.Scan(
		&sum.ID,
		&sum.Scope,
		&sum.ProjectID,
		&sum.ProjectName,
		&sum.ProjectKind,
		&sum.Category,
		&sum.Title,
		&content,
		&sum.Tags,
		&sum.IsPinned,
		&sum.Status,
		&sum.Version,
		&sum.UpdatedAt,
	)
	if err != nil {
		return sum, apperror.Wrap(apperror.CodeInternalError, "scan memory summary", err)
	}
	if !omitSummary {
		sum.Summary = summarizeContent(content, query, 220)
	}
	return sum, nil
}

func summarizeContent(md, query string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = 220
	}
	body, desc := stripYAMLFrontmatter(md)
	body = compactBlankLines(body)

	q := strings.TrimSpace(query)
	if q != "" {
		if body != "" {
			if start, end, ok := findBestQueryMatch([]rune(body), q, maxRunes); ok {
				return sliceRuneWindow([]rune(body), start, end, maxRunes)
			}
		}
		if desc != "" {
			if start, end, ok := findBestQueryMatch([]rune(desc), q, maxRunes); ok {
				return sliceRuneWindow([]rune(desc), start, end, maxRunes)
			}
		}
	}

	var combined string
	switch {
	case desc != "" && body != "":
		if strings.Contains(strings.ToLower(body), strings.ToLower(desc)) {
			combined = body
		} else {
			combined = desc + "\n" + body
		}
	case body != "":
		combined = body
	case desc != "":
		combined = desc
	default:
		combined = compactBlankLines(md)
	}

	runes := []rune(combined)
	if len(runes) <= maxRunes {
		return combined
	}
	return string(runes[:maxRunes]) + "..."
}

func stripYAMLFrontmatter(md string) (body, description string) {
	normalized := strings.ReplaceAll(strings.TrimPrefix(md, "\ufeff"), "\r\n", "\n")
	trimmed := strings.TrimLeft(normalized, " \t\n")
	lines := strings.Split(trimmed, "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return strings.TrimSpace(normalized), ""
	}

	closeIdx := -1
	for i := 1; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t == "---" || t == "..." {
			closeIdx = i
			break
		}
	}
	if closeIdx == -1 {
		return strings.TrimSpace(normalized), ""
	}

	fmLines := lines[1:closeIdx]
	for i := 0; i < len(fmLines); i++ {
		line := fmLines[i]
		trimmedLine := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmedLine, "description:") {
			continue
		}
		val := strings.TrimSpace(strings.TrimPrefix(trimmedLine, "description:"))
		if val == "|" || val == ">" || val == "|-" || val == ">-" {
			var multi []string
			for j := i + 1; j < len(fmLines); j++ {
				if fmLines[j] == "" {
					if len(multi) > 0 {
						multi = append(multi, "")
					}
					continue
				}
				if !strings.HasPrefix(fmLines[j], " ") && !strings.HasPrefix(fmLines[j], "\t") {
					break
				}
				multi = append(multi, strings.TrimSpace(fmLines[j]))
			}
			description = strings.TrimSpace(strings.Join(multi, " "))
		} else {
			description = unquoteYAMLValue(val)
		}
		break
	}

	body = strings.TrimSpace(strings.Join(lines[closeIdx+1:], "\n"))
	return body, strings.TrimSpace(description)
}

func unquoteYAMLValue(v string) string {
	if len(v) >= 2 {
		if (v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'') {
			return strings.TrimSpace(v[1 : len(v)-1])
		}
	}
	return strings.TrimSpace(v)
}

func compactBlankLines(s string) string {
	normalized := strings.ReplaceAll(strings.TrimSpace(s), "\r\n", "\n")
	if normalized == "" {
		return ""
	}
	lines := strings.Split(normalized, "\n")
	out := make([]string, 0, len(lines))
	prevEmpty := false
	for _, line := range lines {
		t := strings.TrimRight(line, " \t")
		if strings.TrimSpace(t) == "" {
			if !prevEmpty && len(out) > 0 {
				out = append(out, "")
			}
			prevEmpty = true
			continue
		}
		prevEmpty = false
		out = append(out, t)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func findBestQueryMatch(haystack []rune, query string, windowRunes int) (start, end int, found bool) {
	if len(haystack) == 0 {
		return 0, 0, false
	}
	fullNeedle := []rune(strings.TrimSpace(query))
	if len(fullNeedle) > 0 {
		if idx := indexRunesFold(haystack, fullNeedle, 0); idx >= 0 {
			return idx, idx + len(fullNeedle), true
		}
	}

	fields := strings.Fields(query)
	if len(fields) == 0 {
		return 0, 0, false
	}

	type hit struct {
		tokenIdx int
		start    int
		end      int
	}
	var hits []hit
	for ti, f := range fields {
		needle := []rune(f)
		if len(needle) == 0 {
			continue
		}
		pos := 0
		for pos < len(haystack) {
			idx := indexRunesFold(haystack, needle, pos)
			if idx < 0 {
				break
			}
			hits = append(hits, hit{tokenIdx: ti, start: idx, end: idx + len(needle)})
			pos = idx + len(needle)
		}
	}
	if len(hits) == 0 {
		return 0, 0, false
	}

	bestScore := -1
	bestHit := hits[0]
	halfWin := windowRunes / 2
	for _, anchor := range hits {
		winLo := anchor.start - halfWin
		winHi := anchor.start + halfWin
		seenTokens := make(map[int]bool, len(fields))
		for _, other := range hits {
			if other.start >= winLo && other.start <= winHi {
				seenTokens[other.tokenIdx] = true
			}
		}
		score := len(seenTokens)
		if score > bestScore || (score == bestScore && anchor.start < bestHit.start) {
			bestScore = score
			bestHit = anchor
		}
	}
	return bestHit.start, bestHit.end, true
}

func indexRunesFold(haystack, needle []rune, from int) int {
	nLen := len(needle)
	if nLen == 0 || from < 0 || from+nLen > len(haystack) {
		return -1
	}
	limit := len(haystack) - nLen
	for i := from; i <= limit; i++ {
		matched := true
		for j := 0; j < nLen; j++ {
			if unicode.ToLower(haystack[i+j]) != unicode.ToLower(needle[j]) {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

func sliceRuneWindow(runes []rune, matchStart, matchEnd, maxRunes int) string {
	if len(runes) <= maxRunes {
		return string(runes)
	}
	// Reserve ~30% before the match and ~70% from matchStart onward so values after a matched label stay visible.
	preContext := maxRunes / 3
	winStart := matchStart - preContext
	if winStart < 0 {
		winStart = 0
	}
	winEnd := winStart + maxRunes
	if winEnd > len(runes) {
		winEnd = len(runes)
		winStart = winEnd - maxRunes
		if winStart < 0 {
			winStart = 0
		}
	}
	if matchEnd > winEnd && matchEnd-matchStart <= maxRunes {
		winEnd = matchEnd
		winStart = winEnd - maxRunes
		if winStart < 0 {
			winStart = 0
		}
	}

	var b strings.Builder
	if winStart > 0 {
		b.WriteString("...")
	}
	b.WriteString(strings.TrimSpace(string(runes[winStart:winEnd])))
	if winEnd < len(runes) {
		b.WriteString("...")
	}
	return b.String()
}

func normalizeTags(tags []string) []string {
	if len(tags) == 0 {
		return []string{}
	}
	seen := make(map[string]bool, len(tags))
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		t = strings.TrimSpace(t)
		if t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

func isPatchEmpty(p MemoryPatch) bool {
	return p.Category == nil &&
		p.Title == nil &&
		p.Content == nil &&
		p.Tags == nil &&
		p.SourceRefs == nil &&
		p.Status == nil &&
		p.IsPinned == nil
}

func computeRequestHash(tool string, payload any) string {
	b, _ := json.Marshal(map[string]any{
		"tool":    tool,
		"payload": payload,
	})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	s = strings.ReplaceAll(s, `_`, `\_`)
	return s
}

func isLockTimeoutError(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		// 55P03 = lock_not_available, 57014 = query_canceled
		return pgErr.Code == "55P03" || pgErr.Code == "57014"
	}
	return false
}

type queryCursor struct {
	Offset    int        `json:"o"`
	IsPinned  *bool      `json:"p,omitempty"`
	UpdatedAt *time.Time `json:"u,omitempty"`
	ID        *uuid.UUID `json:"i,omitempty"`
}

func encodeQueryCursor(c queryCursor) string {
	raw, _ := json.Marshal(c)
	return "qcur_" + base64.RawURLEncoding.EncodeToString(raw)
}

func decodeQueryCursor(s string) (queryCursor, error) {
	if strings.HasPrefix(s, "cur_") {
		return queryCursor{}, apperror.New(apperror.CodeInvalidArgument, "cursor with 'cur_' prefix is a change-feed cursor for memory_changes; pass next_cursor ('qcur_...') for memory_query pagination")
	}
	if strings.HasPrefix(s, "qcur_") {
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, "qcur_"))
		if err != nil {
			return queryCursor{}, apperror.New(apperror.CodeInvalidArgument, "invalid query pagination cursor encoding")
		}
		var c queryCursor
		if err := json.Unmarshal(raw, &c); err != nil || c.Offset < 0 {
			return queryCursor{}, apperror.New(apperror.CodeInvalidArgument, "malformed query pagination cursor")
		}
		return c, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return queryCursor{}, apperror.New(apperror.CodeInvalidArgument, "invalid query pagination cursor")
	}
	return queryCursor{Offset: n}, nil
}

// authorizeCachedWrite prevents old idempotent responses from bypassing revoked scope permissions.
func (s *Service) authorizeCachedWrite(ctx context.Context, tx pgx.Tx, access *verifiedAccess, tool string, raw []byte) error {
	switch tool {
	case "project_register":
		return authorizeCachedRegistration(ctx, tx, access.principal, raw)
	case "project_update":
		return authorizeCachedProjectUpdate(ctx, tx, access, raw)
	case "project_link":
		return authorizeCachedProjectLink(ctx, tx, access, raw)
	case "memory_move":
		return s.authorizeCachedMove(ctx, tx, access, raw)
	case "memory_create":
		return s.authorizeCachedCreate(ctx, tx, access, raw)
	}
	var cached struct {
		MemoryID uuid.UUID `json:"memory_id"`
		Memory   struct {
			ID             uuid.UUID  `json:"id"`
			SourceMemoryID *uuid.UUID `json:"source_memory_id"`
		} `json:"memory"`
	}
	if err := json.Unmarshal(raw, &cached); err != nil {
		return apperror.Wrap(apperror.CodeInternalError, "decode cached write scope", err)
	}
	id := cached.Memory.ID
	if id == uuid.Nil {
		id = cached.MemoryID
	}
	mem, err := s.loadMemoryByID(ctx, tx, access.principal.TenantID, id)
	if err != nil {
		return err
	}
	if !s.canReadMemory(access, mem) {
		return apperror.New(apperror.CodeMemoryNotFound, "memory not found")
	}
	if (mem.Scope == "global" && !access.perms.CanWriteGlobal) || (mem.Scope == "project" && !access.perms.CanWriteProject) {
		return apperror.New(apperror.CodeUnauthorized, "write permission required")
	}
	if tool == "memory_promote" && cached.Memory.SourceMemoryID != nil {
		source, err := s.loadMemoryByID(ctx, tx, access.principal.TenantID, *cached.Memory.SourceMemoryID)
		if err != nil {
			return err
		}
		if !s.canReadMemory(access, source) {
			return apperror.New(apperror.CodeMemoryNotFound, "memory not found")
		}
	}
	return nil
}
