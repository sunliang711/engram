package admin

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"engram/internal/apperror"
	"engram/internal/audit"
	"engram/internal/project"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// handleProjectLinks manages directed or bidirectional links between projects/spaces in the same tenant.
func (h *Handler) handleProjectLinks(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	switch r.Method {
	case http.MethodPost:
		var req struct {
			SourceProjectID string `json:"source_project_id"`
			TargetProjectID string `json:"target_project_id"`
			RelationNote    string `json:"relation_note"`
			Bidirectional   bool   `json:"bidirectional"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, apperror.New(apperror.CodeInvalidArgument, "invalid json body"))
			return
		}
		srcID, err := uuid.Parse(strings.TrimSpace(req.SourceProjectID))
		if err != nil {
			writeJSONError(w, apperror.New(apperror.CodeInvalidArgument, "invalid source_project_id"))
			return
		}
		dstID, err := uuid.Parse(strings.TrimSpace(req.TargetProjectID))
		if err != nil {
			writeJSONError(w, apperror.New(apperror.CodeInvalidArgument, "invalid target_project_id"))
			return
		}
		if srcID == dstID {
			writeJSONError(w, apperror.New(apperror.CodeInvalidArgument, "cannot link a project or space to itself"))
			return
		}
		note, err := project.NormalizeRelationNote(req.RelationNote)
		if err != nil {
			writeJSONError(w, err)
			return
		}

		tx, err := h.pool.Begin(ctx)
		if err != nil {
			writeJSONError(w, apperror.Wrap(apperror.CodeInternalError, "begin project link tx", err))
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var srcTenant, dstTenant uuid.UUID
		var srcName, dstName string
		if err := tx.QueryRow(ctx, `SELECT tenant_id, name FROM projects WHERE id = $1 AND status = 'active'`, srcID).Scan(&srcTenant, &srcName); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeJSONError(w, apperror.New(apperror.CodeInvalidArgument, "source project not found"))
				return
			}
			writeJSONError(w, apperror.Wrap(apperror.CodeInternalError, "load source project", err))
			return
		}
		if err := tx.QueryRow(ctx, `SELECT tenant_id, name FROM projects WHERE id = $1 AND status = 'active'`, dstID).Scan(&dstTenant, &dstName); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeJSONError(w, apperror.New(apperror.CodeInvalidArgument, "target project not found"))
				return
			}
			writeJSONError(w, apperror.Wrap(apperror.CodeInternalError, "load target project", err))
			return
		}
		if srcTenant != dstTenant {
			writeJSONError(w, apperror.New(apperror.CodeInvalidArgument, "linked projects must belong to the same tenant"))
			return
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO project_links (tenant_id, source_project_id, target_project_id, relation_note)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (source_project_id, target_project_id)
			DO UPDATE SET relation_note = EXCLUDED.relation_note, updated_at = now()
		`, srcTenant, srcID, dstID, note); err != nil {
			writeJSONError(w, apperror.Wrap(apperror.CodeInternalError, "upsert project link", err))
			return
		}
		if req.Bidirectional {
			if _, err := tx.Exec(ctx, `
				INSERT INTO project_links (tenant_id, source_project_id, target_project_id, relation_note)
				VALUES ($1, $2, $3, $4)
				ON CONFLICT (source_project_id, target_project_id)
				DO UPDATE SET relation_note = EXCLUDED.relation_note, updated_at = now()
			`, srcTenant, dstID, srcID, note); err != nil {
				writeJSONError(w, apperror.Wrap(apperror.CodeInternalError, "upsert reverse project link", err))
				return
			}
		}

		if err := tx.Commit(ctx); err != nil {
			writeJSONError(w, apperror.Wrap(apperror.CodeInternalError, "commit project link", err))
			return
		}

		h.recordAdminAudit(r, audit.Entry{
			TenantID:     &srcTenant,
			ProjectID:    &srcID,
			Action:       "project.link_upsert",
			ResourceType: "project",
			ResourceID:   srcID.String(),
			Details: map[string]any{
				"source_name":       srcName,
				"target_project_id": dstID.String(),
				"target_name":       dstName,
				"relation_note":     note,
				"bidirectional":     req.Bidirectional,
			},
		})
		writeJSON(w, http.StatusOK, map[string]any{
			"status":            "linked",
			"source_project_id": srcID,
			"target_project_id": dstID,
			"relation_note":     note,
			"bidirectional":     req.Bidirectional,
		})

	case http.MethodDelete:
		var req struct {
			SourceProjectID string `json:"source_project_id"`
			TargetProjectID string `json:"target_project_id"`
			Bidirectional   bool   `json:"bidirectional"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, apperror.New(apperror.CodeInvalidArgument, "invalid json body"))
			return
		}
		srcID, err := uuid.Parse(strings.TrimSpace(req.SourceProjectID))
		if err != nil {
			writeJSONError(w, apperror.New(apperror.CodeInvalidArgument, "invalid source_project_id"))
			return
		}
		dstID, err := uuid.Parse(strings.TrimSpace(req.TargetProjectID))
		if err != nil {
			writeJSONError(w, apperror.New(apperror.CodeInvalidArgument, "invalid target_project_id"))
			return
		}

		tx, err := h.pool.Begin(ctx)
		if err != nil {
			writeJSONError(w, apperror.Wrap(apperror.CodeInternalError, "begin project unlink tx", err))
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		var tid uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT tenant_id FROM projects WHERE id = $1`, srcID).Scan(&tid); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeJSONError(w, apperror.New(apperror.CodeInvalidArgument, "source project not found"))
				return
			}
			writeJSONError(w, apperror.Wrap(apperror.CodeInternalError, "load source project", err))
			return
		}
		if _, err := tx.Exec(ctx, `DELETE FROM project_links WHERE source_project_id = $1 AND target_project_id = $2`, srcID, dstID); err != nil {
			writeJSONError(w, apperror.Wrap(apperror.CodeInternalError, "delete project link", err))
			return
		}
		if req.Bidirectional {
			if _, err := tx.Exec(ctx, `DELETE FROM project_links WHERE source_project_id = $1 AND target_project_id = $2`, dstID, srcID); err != nil {
				writeJSONError(w, apperror.Wrap(apperror.CodeInternalError, "delete reverse project link", err))
				return
			}
		}
		if err := tx.Commit(ctx); err != nil {
			writeJSONError(w, apperror.Wrap(apperror.CodeInternalError, "commit project unlink", err))
			return
		}

		h.recordAdminAudit(r, audit.Entry{
			TenantID:     &tid,
			ProjectID:    &srcID,
			Action:       "project.link_delete",
			ResourceType: "project",
			ResourceID:   srcID.String(),
			Details: map[string]any{
				"target_project_id": dstID.String(),
				"bidirectional":     req.Bidirectional,
			},
		})
		writeJSON(w, http.StatusOK, map[string]any{"status": "unlinked"})

	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}
