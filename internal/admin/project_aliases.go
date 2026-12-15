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

// handleProjectAliases releases a former project name so another project may use it again.
func (h *Handler) handleProjectAliases(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	ctx := r.Context()
	var req struct {
		ProjectID string `json:"project_id"`
		Alias     string `json:"alias"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, apperror.New(apperror.CodeInvalidArgument, "invalid json body"))
		return
	}
	pid, err := uuid.Parse(strings.TrimSpace(req.ProjectID))
	if err != nil {
		writeJSONError(w, apperror.New(apperror.CodeInvalidArgument, "invalid project_id"))
		return
	}
	if strings.TrimSpace(req.Alias) == "" {
		writeJSONError(w, apperror.New(apperror.CodeInvalidArgument, "alias is required"))
		return
	}

	tx, err := h.pool.Begin(ctx)
	if err != nil {
		writeJSONError(w, apperror.Wrap(apperror.CodeInternalError, "begin project alias tx", err))
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var tid uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT tenant_id FROM projects WHERE id = $1`, pid).Scan(&tid); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeJSONError(w, apperror.New(apperror.CodeInvalidArgument, "project not found"))
			return
		}
		writeJSONError(w, apperror.Wrap(apperror.CodeInternalError, "load project tenant", err))
		return
	}
	if err := project.LockRegistration(ctx, tx, tid); err != nil {
		writeJSONError(w, err)
		return
	}
	var removed string
	err = tx.QueryRow(ctx, `
		DELETE FROM project_name_aliases
		WHERE tenant_id = $1 AND project_id = $2 AND `+project.NameMatchSQL("alias", "$3")+`
		RETURNING alias
	`, tid, pid, req.Alias).Scan(&removed)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSONError(w, apperror.New(apperror.CodeInvalidArgument, "project alias not found"))
		return
	}
	if err != nil {
		writeJSONError(w, apperror.Wrap(apperror.CodeInternalError, "delete project alias", err))
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeJSONError(w, apperror.Wrap(apperror.CodeInternalError, "commit project alias delete", err))
		return
	}

	h.recordAdminAudit(r, audit.Entry{
		TenantID:     &tid,
		ProjectID:    &pid,
		Action:       "project.alias_delete",
		ResourceType: "project",
		ResourceID:   pid.String(),
		Details:      map[string]any{"alias": removed},
	})
	writeJSON(w, http.StatusOK, map[string]any{"status": "removed", "project_id": pid, "alias": removed})
}
