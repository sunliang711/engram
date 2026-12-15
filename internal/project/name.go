package project

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"engram/internal/apperror"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// RowQuerier is satisfied by *pgxpool.Pool, *pgx.Conn and pgx.Tx.
type RowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// MaxNameRunes bounds project and space names.
const MaxNameRunes = 200

// disambiguationSuffixRunes is the length of " (xxxxxxxx)" appended by DisambiguatedName.
const disambiguationSuffixRunes = 11

// NameMatchSQL returns the SQL predicate that compares a project name column with a bound
// parameter under the tenant name-uniqueness rule: case-insensitive, surrounding whitespace
// ignored. It must stay identical to the expression of idx_projects_tenant_active_name_lower
// (migration 017); every project name comparison goes through this helper.
func NameMatchSQL(column, param string) string {
	return "lower(btrim(" + column + ")) = lower(btrim(" + param + "))"
}

// DisambiguatedName derives a unique replacement for a name that collides with an existing
// active project: the trimmed name (shortened to keep the total within MaxNameRunes) followed
// by the first 8 characters of the project ID. Migration 017 applies the same rule in SQL to
// names that collided before the uniqueness rule existed.
func DisambiguatedName(name string, id uuid.UUID) string {
	base := strings.TrimSpace(name)
	if limit := MaxNameRunes - disambiguationSuffixRunes; utf8.RuneCountInString(base) > limit {
		base = string([]rune(base)[:limit])
	}
	return base + " (" + id.String()[:8] + ")"
}

const resolvedProjectColumns = `id, tenant_id, name, kind, description, marker`

func scanResolvedProject(row pgx.Row, matchedBy string) (*ResolvedProject, error) {
	var p ResolvedProject
	if err := row.Scan(&p.ID, &p.TenantID, &p.Name, &p.Kind, &p.Description, &p.Marker); err != nil {
		return nil, err
	}
	p.MatchedBy = matchedBy
	return &p, nil
}

// FindActiveByID returns the active project or space with id in tenantID, or nil when none exists.
func FindActiveByID(ctx context.Context, q RowQuerier, tenantID, id uuid.UUID) (*ResolvedProject, error) {
	p, err := scanResolvedProject(q.QueryRow(ctx, `
		SELECT `+resolvedProjectColumns+`
		FROM projects
		WHERE tenant_id = $1 AND id = $2 AND status = 'active'
	`, tenantID, id), "id")
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "query project by id", err)
	}
	return p, nil
}

// FindActiveByName returns the active project or space whose name matches under NameMatchSQL,
// falling back to a former name kept in project_name_aliases (MatchedBy "alias"), or nil when
// neither exists. A current name always wins over another project's alias.
func FindActiveByName(ctx context.Context, q RowQuerier, tenantID uuid.UUID, name string) (*ResolvedProject, error) {
	var (
		p         ResolvedProject
		matchedBy string
	)
	err := q.QueryRow(ctx, `
		SELECT id, tenant_id, name, kind, description, marker, matched_by
		FROM (
			SELECT `+resolvedProjectColumns+`, 'name' AS matched_by, 0 AS rank, created_at
			FROM projects
			WHERE tenant_id = $1 AND `+NameMatchSQL("name", "$2")+` AND status = 'active'
			UNION ALL
			SELECT p.id, p.tenant_id, p.name, p.kind, p.description, p.marker, 'alias', 1, p.created_at
			FROM project_name_aliases a
			JOIN projects p ON p.id = a.project_id AND p.tenant_id = a.tenant_id
			WHERE a.tenant_id = $1 AND `+NameMatchSQL("a.alias", "$2")+` AND p.status = 'active'
		) matches
		ORDER BY rank ASC, created_at ASC, id ASC
		LIMIT 1
	`, tenantID, name).Scan(&p.ID, &p.TenantID, &p.Name, &p.Kind, &p.Description, &p.Marker, &matchedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "query project by name", err)
	}
	p.MatchedBy = matchedBy
	return &p, nil
}

// ActiveNameTaken reports whether name is unavailable in tenantID under NameMatchSQL: another
// active project or space uses it, or it is a former name (alias) of another project, whatever
// that project's status. excludeID (uuid.Nil for none) skips the project being renamed, so a
// project may take back one of its own former names.
func ActiveNameTaken(ctx context.Context, q RowQuerier, tenantID uuid.UUID, name string, excludeID uuid.UUID) (bool, error) {
	var taken bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM projects
			WHERE tenant_id = $1 AND `+NameMatchSQL("name", "$2")+` AND status = 'active' AND id <> $3
			UNION ALL
			SELECT 1 FROM project_name_aliases
			WHERE tenant_id = $1 AND `+NameMatchSQL("alias", "$2")+` AND project_id <> $3
		)
	`, tenantID, name, excludeID).Scan(&taken)
	if err != nil {
		return false, apperror.Wrap(apperror.CodeInternalError, "check duplicate project name", err)
	}
	return taken, nil
}

// RecordRename keeps oldName as an alias of projectID after a rename to newName, and drops the
// alias equal to newName when a project takes back a former name. Callers hold the tenant
// registration lock and have checked newName with ActiveNameTaken.
func RecordRename(ctx context.Context, tx pgx.Tx, tenantID, projectID uuid.UUID, oldName, newName string) error {
	if _, err := tx.Exec(ctx, `
		DELETE FROM project_name_aliases
		WHERE tenant_id = $1 AND project_id = $2 AND `+NameMatchSQL("alias", "$3")+`
	`, tenantID, projectID, newName); err != nil {
		return apperror.Wrap(apperror.CodeInternalError, "drop reclaimed project alias", err)
	}
	var sameName bool
	if err := tx.QueryRow(ctx, `SELECT `+NameMatchSQL("$1::text", "$2::text"), oldName, newName).Scan(&sameName); err != nil {
		return apperror.Wrap(apperror.CodeInternalError, "compare project names", err)
	}
	if sameName {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO project_name_aliases (tenant_id, project_id, alias)
		VALUES ($1, $2, btrim($3))
		ON CONFLICT (tenant_id, lower(btrim(alias))) DO NOTHING
	`, tenantID, projectID, oldName); err != nil {
		return apperror.Wrap(apperror.CodeInternalError, "record former project name", err)
	}
	return nil
}

// ListAliases returns the former names of the given projects, keyed by project ID, oldest first.
func ListAliases(ctx context.Context, q interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, tenantID uuid.UUID, projectIDs []uuid.UUID) (map[uuid.UUID][]string, error) {
	out := make(map[uuid.UUID][]string, len(projectIDs))
	if len(projectIDs) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `
		SELECT project_id, alias FROM project_name_aliases
		WHERE tenant_id = $1 AND project_id = ANY($2)
		ORDER BY created_at ASC, alias ASC
	`, tenantID, projectIDs)
	if err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "list project aliases", err)
	}
	var (
		pid   uuid.UUID
		alias string
	)
	if _, err := pgx.ForEachRow(rows, []any{&pid, &alias}, func() error {
		out[pid] = append(out[pid], alias)
		return nil
	}); err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "scan project aliases", err)
	}
	return out, nil
}
