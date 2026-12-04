package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"engram/internal/scheduler"
)

func TestHandleSchedulerSettings_ValidationAndDefaults(t *testing.T) {
	// nil scheduler GET returns built-in defaults cleanly.
	hNil := &Handler{}
	rec := httptest.NewRecorder()
	hNil.handleSchedulerSettings(rec, httptest.NewRequest(http.MethodGet, "/api/admin/settings/scheduler", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for GET with nil scheduler, got %d: %s", rec.Code, rec.Body.String())
	}
	var defaults scheduler.SchedulerSettings
	if err := json.Unmarshal(rec.Body.Bytes(), &defaults); err != nil {
		t.Fatalf("decode defaults: %v", err)
	}
	if defaults != scheduler.DefaultSettings() {
		t.Fatalf("expected defaults %+v, got %+v", scheduler.DefaultSettings(), defaults)
	}

	h := &Handler{scheduler: &scheduler.Scheduler{}}

	// Unknown JSON field must be rejected with 400.
	recUnknown := httptest.NewRecorder()
	reqUnknown := httptest.NewRequest(http.MethodPut, "/api/admin/settings/scheduler", bytes.NewBufferString(`{"unknown_field": "UTC"}`))
	h.handleSchedulerSettings(recUnknown, reqUnknown)
	if recUnknown.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for unknown field, got %d: %s", recUnknown.Code, recUnknown.Body.String())
	}

	// Empty payload must be rejected with 400.
	recEmpty := httptest.NewRecorder()
	reqEmpty := httptest.NewRequest(http.MethodPut, "/api/admin/settings/scheduler", bytes.NewBufferString(`{}`))
	h.handleSchedulerSettings(recEmpty, reqEmpty)
	if recEmpty.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for empty update, got %d: %s", recEmpty.Code, recEmpty.Body.String())
	}

	// Invalid timezones must be rejected with 400.
	for _, raw := range []string{`{"timezone":"bad/zone"}`, `{"timezone":"Local"}`, `{"timezone":""}`} {
		recBadTZ := httptest.NewRecorder()
		reqBadTZ := httptest.NewRequest(http.MethodPut, "/api/admin/settings/scheduler", bytes.NewBufferString(raw))
		h.handleSchedulerSettings(recBadTZ, reqBadTZ)
		if recBadTZ.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 Bad Request for %s, got %d: %s", raw, recBadTZ.Code, recBadTZ.Body.String())
		}
	}

	// Valid non-default IANA timezones (e.g. Asia/Shanghai) pass validation (reaching nil-pool 500 rather than 400).
	recValidOther := httptest.NewRecorder()
	reqValidOther := httptest.NewRequest(http.MethodPut, "/api/admin/settings/scheduler", bytes.NewBufferString(`{"timezone":"Asia/Shanghai"}`))
	h.handleSchedulerSettings(recValidOther, reqValidOther)
	if recValidOther.Code == http.StatusBadRequest {
		t.Fatalf("expected valid IANA timezone Asia/Shanghai to pass validation, got 400: %s", recValidOther.Body.String())
	}

	// Unsupported HTTP method must return 405.
	recMethod := httptest.NewRecorder()
	h.handleSchedulerSettings(recMethod, httptest.NewRequest(http.MethodDelete, "/api/admin/settings/scheduler", nil))
	if recMethod.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 Method Not Allowed for DELETE, got %d", recMethod.Code)
	}

	// Viewer role may read settings but cannot mutate them.
	if !canAccessConsole("viewer", http.MethodGet, "/api/admin/settings/scheduler") {
		t.Fatal("viewer should be allowed to GET /api/admin/settings/scheduler")
	}
	if canAccessConsole("viewer", http.MethodPut, "/api/admin/settings/scheduler") {
		t.Fatal("viewer must not be allowed to PUT /api/admin/settings/scheduler")
	}
}
