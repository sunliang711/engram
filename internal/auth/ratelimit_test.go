package auth

import (
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"engram/internal/apperror"

	"github.com/google/uuid"
)

// TestRateLimiterReportsRetryAfter checks that a rejected write says how long to wait and
// that waiting that long is enough to be admitted again.
func TestRateLimiterReportsRetryAfter(t *testing.T) {
	rl := NewRateLimiter(6, 1) // one token every 10 seconds, burst 1
	key := uuid.New()
	if err := rl.Allow(key); err != nil {
		t.Fatalf("first write should pass: %v", err)
	}
	err := rl.Allow(key)
	var appErr *apperror.Error
	if !errors.As(err, &appErr) || appErr.Code != apperror.CodeRateLimited || !appErr.Retryable {
		t.Fatalf("expected retryable RATE_LIMITED, got %v", err)
	}
	wait := appErr.RetryAfter()
	if wait != 10 {
		t.Fatalf("retry_after_seconds = %d, want 10", wait)
	}
	if appErr.Details[apperror.RetryAfterDetail] != wait {
		t.Fatalf("details missing %s: %v", apperror.RetryAfterDetail, appErr.Details)
	}

	rr := httptest.NewRecorder()
	apperror.SetRetryAfterHeader(rr.Header(), appErr)
	if got := rr.Header().Get("Retry-After"); got != "10" {
		t.Fatalf("Retry-After header = %q, want 10", got)
	}

	// Waiting the reported time refills the bucket.
	rl.mu.Lock()
	rl.buckets[key.String()].lastRefill = time.Now().Add(-time.Duration(wait) * time.Second)
	rl.mu.Unlock()
	if err := rl.Allow(key); err != nil {
		t.Fatalf("write after waiting retry_after_seconds should pass: %v", err)
	}
}

// TestRateLimiterRetryAfterIsAtLeastOneSecond keeps fast buckets from reporting a zero wait.
func TestRateLimiterRetryAfterIsAtLeastOneSecond(t *testing.T) {
	rl := NewRateLimiter(6000, 1)
	if got := rl.secondsUntilToken(0.99); got != 1 {
		t.Fatalf("secondsUntilToken = %d, want 1", got)
	}
	var plain *apperror.Error = apperror.New(apperror.CodeInternalError, "x")
	rr := httptest.NewRecorder()
	apperror.SetRetryAfterHeader(rr.Header(), plain)
	if rr.Header().Get("Retry-After") != "" {
		t.Fatal("errors without a wait must not set Retry-After")
	}
}
