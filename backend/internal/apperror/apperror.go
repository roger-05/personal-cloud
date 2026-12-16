// Package apperror defines the single error type that carries an HTTP status, a stable machine-readable code and a safe, user-facing message.

package apperror

import (
	"errors"
	"fmt"
	"net/http"
)

// Error is an application error that can be rendered directly to API clients.
type Error struct {
	Status  int
	Code    string
	Message string
	Details map[string]string
	Err     error
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.Err)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *Error) Unwrap() error { return e.Err }

func (e *Error) WithCause(err error) *Error {
	cp := *e
	cp.Err = err
	return &cp
}

func New(status int, code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

func BadRequest(code, message string) *Error {
	return New(http.StatusBadRequest, code, message)
}

func Validation(details map[string]string) *Error {
	e := New(http.StatusUnprocessableEntity, "validation_failed", "One or more fields are invalid")
	e.Details = details
	return e
}

func Unauthorized(code, message string) *Error {
	return New(http.StatusUnauthorized, code, message)
}

func Forbidden(code, message string) *Error {
	return New(http.StatusForbidden, code, message)
}

func NotFound(code, message string) *Error {
	return New(http.StatusNotFound, code, message)
}

func Conflict(code, message string) *Error {
	return New(http.StatusConflict, code, message)
}

func TooManyRequests(code, message string) *Error {
	return New(http.StatusTooManyRequests, code, message)
}

// Internal wraps an unexpected error.
func Internal(err error) *Error {
	return &Error{
		Status:  http.StatusInternalServerError,
		Code:    "internal_error",
		Message: "Internal server error",
		Err:     err,
	}
}

func From(err error) *Error {
	var ae *Error
	if errors.As(err, &ae) {
		return ae
	}
	return Internal(err)
}

// Rule says which API error a domain sentinel surfaces as.
type Rule struct {
	Target  error
	Status  int
	Code    string
	Message string
}

// Map builds a Rule.
func Map(target error, status int, code, message string) Rule {
	return Rule{Target: target, Status: status, Code: code, Message: message}
}

// Translate converts a domain error into an API error: nil stays nil, an existing *Error passes through, the first
// rule whose Target matches wins, and anything else becomes an internal error.
func Translate(err error, rules []Rule) error {
	var ae *Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ae):
		return err
	}
	for _, r := range rules {
		if errors.Is(err, r.Target) {
			return New(r.Status, r.Code, r.Message)
		}
	}
	return Internal(err)
}
