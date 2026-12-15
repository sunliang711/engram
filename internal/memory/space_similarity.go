package memory

import (
	"context"

	"engram/internal/apperror"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const maxSimilarSpaces = 5

// SimilarSpace is an existing readable space that a new space registration may duplicate.
type SimilarSpace struct {
	ID          uuid.UUID `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Role        string    `json:"role"`
	Score       float64   `json:"score"`
}

// findSimilarSpaces returns active spaces readable by principalID whose name contains, is
// contained in, or is trigram-similar to name, or whose description is similar to description.
// Spaces the caller cannot read are never reported, so the check reveals nothing new.
func findSimilarSpaces(ctx context.Context, tx pgx.Tx, tenantID, principalID uuid.UUID, name, description string) ([]SimilarSpace, error) {
	rows, err := tx.Query(ctx, `
		WITH candidates AS (
			SELECT p.id, p.name, p.description, pm.role,
			       similarity(lower(p.name), lower(btrim($3))) AS name_sim,
			       GREATEST(word_similarity(lower(btrim($3)), lower(p.name)),
			                word_similarity(lower(p.name), lower(btrim($3)))) AS word_sim,
			       (strpos(lower(p.name), lower(btrim($3))) > 0
			        OR strpos(lower(btrim($3)), lower(p.name)) > 0) AS contains,
			       CASE WHEN btrim($4) <> '' AND p.description <> ''
			            THEN similarity(lower(p.description), lower(btrim($4))) ELSE 0 END AS desc_sim
			FROM projects p
			JOIN project_members pm ON pm.project_id = p.id
			WHERE p.tenant_id = $1
			  AND p.kind = 'space'
			  AND p.status = 'active'
			  AND pm.principal_id = $2
			  AND pm.role IN ('reader', 'writer')
		)
		SELECT id, name, description, role,
		       GREATEST(name_sim, word_sim, desc_sim, CASE WHEN contains THEN 1 ELSE 0 END)::float8 AS score
		FROM candidates
		WHERE contains OR name_sim >= 0.3 OR word_sim >= 0.5 OR desc_sim >= 0.4
		ORDER BY score DESC, name ASC, id ASC
		LIMIT $5
	`, tenantID, principalID, name, description, maxSimilarSpaces)
	if err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "query similar spaces", err)
	}
	similar, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (SimilarSpace, error) {
		var sp SimilarSpace
		err := row.Scan(&sp.ID, &sp.Name, &sp.Description, &sp.Role, &sp.Score)
		return sp, err
	})
	if err != nil {
		return nil, apperror.Wrap(apperror.CodeInternalError, "scan similar spaces", err)
	}
	return similar, nil
}
