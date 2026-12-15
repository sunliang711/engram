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
// or nil when none exists.
func FindActiveByName(ctx context.Context, q RowQuerier, tenantID uuid.UUID, name string) (*ResolvedProject, error) {
	p, err := scanResolvedProject(q.QueryRow(ctx, `
		SELECT `+resolvedProjectColumns+`
		FROM projects
		WHERE tenant_id = $1 AND `+NameMatchSQL("name", "$2")+` AND status = 'active'
		ORDER BY created_at ASC, id ASC
		LIMIT 1
	`, tenantID, name), "name")
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "query project by name", err)
	}
	return p, nil
}

// ActiveNameTaken reports whether another active project or space in tenantID already uses name
// under NameMatchSQL. excludeID (uuid.Nil for none) skips the project being renamed.
func ActiveNameTaken(ctx context.Context, q RowQuerier, tenantID uuid.UUID, name string, excludeID uuid.UUID) (bool, error) {
	var taken bool
	err := q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM projects
			WHERE tenant_id = $1 AND `+NameMatchSQL("name", "$2")+` AND status = 'active' AND id <> $3
		)
	`, tenantID, name, excludeID).Scan(&taken)
	if err != nil {
		return false, apperror.Wrap(apperror.CodeInternalError, "check duplicate project name", err)
	}
	return taken, nil
}
