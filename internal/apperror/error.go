package apperror

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
)

// Code represents a standard Engram Server error code.
type Code string

const (
	CodeUnauthenticated       Code = "UNAUTHENTICATED"
	CodeUnauthorized          Code = "UNAUTHORIZED"
	CodeProjectExists         Code = "PROJECT_EXISTS"
	CodeSimilarSpacesExist    Code = "SIMILAR_SPACES_EXIST"
	CodeProjectNotRegistered  Code = "PROJECT_NOT_REGISTERED"
	CodeProjectAmbiguous      Code = "PROJECT_AMBIGUOUS"
	CodeProjectContextInvalid Code = "PROJECT_CONTEXT_INVALID"
	CodeMemoryNotFound        Code = "MEMORY_NOT_FOUND"
	CodeVersionConflict       Code = "VERSION_CONFLICT"
	CodeDuplicateMemory       Code = "DUPLICATE_MEMORY"
	CodeIdempotencyConflict   Code = "IDEMPOTENCY_CONFLICT"
	CodeIdempotencyInProgress Code = "IDEMPOTENCY_IN_PROGRESS"
	CodeInvalidArgument       Code = "INVALID_ARGUMENT"
	CodeNotFound              Code = "NOT_FOUND"
	CodeRateLimited           Code = "RATE_LIMITED"
	CodeLockTimeout           Code = "LOCK_TIMEOUT"
	CodeInternalError         Code = "INTERNAL_ERROR"
)

// Error is the structured domain error returned across tools and HTTP responses.
type Error struct {
	Code      Code           `json:"code"`
	Message   string         `json:"message"`
	Retryable bool           `json:"retryable"`
	RequestID string         `json:"request_id,omitempty"`
	Details   map[string]any `json:"details,omitempty"`
	Cause     error          `json:"-"`
}

func (e *Error) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: %s (%v)", e.Code, e.Message, e.Cause)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *Error) Unwrap() error {
	return e.Cause
}

// WithRequestID returns a shallow copy of Error with RequestID populated.
func (e *Error) WithRequestID(reqID string) *Error {
	cp := *e
	cp.RequestID = reqID
	return &cp
}

// WithDetails attaches structured metadata to the error.
func (e *Error) WithDetails(details map[string]any) *Error {
	cp := *e
	cp.Details = details
	return &cp
}

// RetryAfterDetail is the details key that tells a client how many seconds to wait before
// retrying, set on RATE_LIMITED errors.
const RetryAfterDetail = "retry_after_seconds"

// WithRetryAfter records how many whole seconds a client should wait before retrying.
func (e *Error) WithRetryAfter(seconds int) *Error {
	details := make(map[string]any, len(e.Details)+1)
	for k, v := range e.Details {
		details[k] = v
	}
	details[RetryAfterDetail] = seconds
	return e.WithDetails(details)
}

// RetryAfter returns the wait recorded by WithRetryAfter, or 0 when the error carries none.
func (e *Error) RetryAfter() int {
	if seconds, ok := e.Details[RetryAfterDetail].(int); ok && seconds > 0 {
		return seconds
	}
	return 0
}

// SetRetryAfterHeader sets the HTTP Retry-After header when the error carries a wait.
func SetRetryAfterHeader(h http.Header, e *Error) {
	if e == nil {
		return
	}
	if seconds := e.RetryAfter(); seconds > 0 {
		h.Set("Retry-After", strconv.Itoa(seconds))
	}
}

// New constructs a standard Error with default retryability for the given Code.
func New(code Code, message string) *Error {
	return &Error{
		Code:      code,
		Message:   message,
		Retryable: isRetryableByDefault(code),
	}
}

// Wrap constructs a standard Error wrapping an underlying error.
func Wrap(code Code, message string, err error) *Error {
	return &Error{
		Code:      code,
		Message:   message,
		Retryable: isRetryableByDefault(code),
		Cause:     err,
	}
}

// AsError converts any error into an *Error, defaulting to INTERNAL_ERROR.
func AsError(err error, reqID string) *Error {
	if err == nil {
		return nil
	}
	var appErr *Error
	if errors.As(err, &appErr) {
		return appErr.WithRequestID(reqID)
	}
	return &Error{
		Code:      CodeInternalError,
		Message:   "internal server error",
		Retryable: true,
		RequestID: reqID,
		Cause:     err,
	}
}

// HTTPStatus maps a standard error code to an HTTP status code when needed.
func (e *Error) HTTPStatus() int {
	switch e.Code {
	case CodeUnauthenticated:
		return http.StatusUnauthorized
	case CodeUnauthorized:
		return http.StatusForbidden
	case CodeProjectNotRegistered, CodeMemoryNotFound, CodeNotFound:
		return http.StatusNotFound
	case CodeProjectExists, CodeSimilarSpacesExist, CodeVersionConflict, CodeDuplicateMemory, CodeIdempotencyConflict, CodeIdempotencyInProgress, CodeProjectAmbiguous:
		return http.StatusConflict
	case CodeInvalidArgument, CodeProjectContextInvalid:
		return http.StatusBadRequest
	case CodeRateLimited:
		return http.StatusTooManyRequests
	case CodeLockTimeout:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

func isRetryableByDefault(code Code) bool {
	switch code {
	case CodeVersionConflict, CodeIdempotencyInProgress, CodeRateLimited, CodeLockTimeout, CodeInternalError:
		return true
	default:
		return false
	}
}
