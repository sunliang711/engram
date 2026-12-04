package admin

import (
	"io"
	"net/http"

	"engram/internal/apperror"
	"engram/internal/audit"
	"engram/internal/memory"
	"engram/internal/scheduler"
)

// handleSchedulerSettings reads or updates persisted global scheduler timezone settings.
func (h *Handler) handleSchedulerSettings(w http.ResponseWriter, r *http.Request) {
	if h.scheduler == nil {
		if r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, scheduler.DefaultSettings())
			return
		}
		writeJSONError(w, apperror.New(apperror.CodeInternalError, "scheduler not initialized"))
		return
	}

	switch r.Method {
	case http.MethodGet:
		settings, err := h.scheduler.GetSettings(r.Context())
		if err != nil {
			writeJSONError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, settings)

	case http.MethodPut, http.MethodPatch, http.MethodPost:
		body, err := io.ReadAll(io.LimitReader(r.Body, 64*1024))
		if err != nil {
			writeJSONError(w, apperror.Wrap(apperror.CodeInvalidArgument, "read request body", err))
			return
		}
		var req scheduler.UpdateSchedulerSettingsRequest
		if err := memory.DecodeStrictJSON(body, &req); err != nil {
			writeJSONError(w, err)
			return
		}
		updated, err := h.scheduler.UpdateSettings(r.Context(), req)
		if err != nil {
			writeJSONError(w, err)
			return
		}
		h.recordAdminAudit(r, audit.Entry{
			Action:       "settings.scheduler_update",
			ResourceType: "settings",
			ResourceID:   "scheduler",
			Details: map[string]any{
				"timezone": updated.Timezone,
			},
		})
		writeJSON(w, http.StatusOK, updated)

	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}
