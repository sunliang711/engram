package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"engram/internal/apperror"
	"engram/internal/auth"
)

// TestLoginRateLimitSetsRetryAfter checks that a throttled console login answers HTTP 429
// with a Retry-After header matching details.retry_after_seconds.
func TestLoginRateLimitSetsRetryAfter(t *testing.T) {
	h := &Handler{loginLimiter: auth.NewRateLimiter(20, 2)}
	login := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/admin/login", nil)
		req.RemoteAddr = "198.51.100.7:5000"
		rec := httptest.NewRecorder()
		h.handleLogin(rec, req)
		return rec
	}
	for i := 0; i < 2; i++ {
		if rec := login(); rec.Code != http.StatusBadRequest {
			t.Fatalf("attempt %d: expected 400 for the empty body, got %d", i+1, rec.Code)
		}
	}
	rec := login()
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d: %s", rec.Code, rec.Body.String())
	}
	var body apperror.Error
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	wait, ok := body.Details[apperror.RetryAfterDetail].(float64)
	if body.Code != apperror.CodeRateLimited || !ok || wait < 1 {
		t.Fatalf("expected RATE_LIMITED with retry_after_seconds, got %+v", body)
	}
	if got := rec.Header().Get("Retry-After"); got != strconv.Itoa(int(wait)) {
		t.Fatalf("Retry-After = %q, want %d", got, int(wait))
	}
}
