package marmot

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"github.com/go-openapi/runtime"
)

// APIError is the base type embedded in every typed SDK error.
type APIError struct {
	StatusCode int
	Message    string
	// Code is the server's name for this error, such as not_eligible. It never changes, while Message is for people and may. Empty when the server gave none.
	Code string
}

func (e *APIError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("marmot: HTTP %d", e.StatusCode)
	}
	return fmt.Sprintf("marmot: %s", e.Message)
}

// AuthError is returned for 401 and 403 responses.
type AuthError struct{ *APIError }

// NotFoundError is returned for 404 responses.
type NotFoundError struct{ *APIError }

// ValidationError is returned for 400 responses.
type ValidationError struct{ *APIError }

// RateLimitError is returned for 429 responses.
type RateLimitError struct{ *APIError }

// ServerError is returned for 5xx responses.
type ServerError struct{ *APIError }

// IsNotFound reports whether err is a *NotFoundError.
func IsNotFound(err error) bool {
	var e *NotFoundError
	return errors.As(err, &e)
}

// IsRateLimit reports whether err is a *RateLimitError.
func IsRateLimit(err error) bool {
	var e *RateLimitError
	return errors.As(err, &e)
}

func (e *APIError) errorCode() string { return e.Code }

// ErrorCode returns the server's code for err, whichever typed error it is, or an empty string when it has none.
func ErrorCode(err error) string {
	var e interface{ errorCode() string }
	if errors.As(err, &e) {
		return e.errorCode()
	}
	return ""
}

func mapErr(err error) error {
	if err == nil {
		return nil
	}
	code, hasCode := statusCode(err)
	msg := payloadField(err, "Message", "Error")
	if !hasCode {
		var apiErr *runtime.APIError
		if errors.As(err, &apiErr) {
			code, hasCode = apiErr.Code, true
		}
	}
	if !hasCode {
		return err
	}
	if msg == "" {
		// A body-less response would otherwise surface go-swagger's "[GET /x][401] {}" wrapper.
		msg = strings.ToLower(http.StatusText(code))
		if msg == "" {
			msg = err.Error()
		}
	}
	return typed(code, msg, payloadField(err, "Code"))
}

func statusCode(err error) (int, bool) {
	type coder interface{ Code() int }
	var c coder
	if errors.As(err, &c) {
		return c.Code(), true
	}
	return 0, false
}

func typed(status int, msg, code string) error {
	base := &APIError{StatusCode: status, Message: msg, Code: code}
	switch {
	case status == 400:
		return &ValidationError{APIError: base}
	case status == 401, status == 403:
		return &AuthError{APIError: base}
	case status == 404:
		return &NotFoundError{APIError: base}
	case status == 429:
		return &RateLimitError{APIError: base}
	case status >= 500:
		return &ServerError{APIError: base}
	default:
		return base
	}
}

// payloadField returns the first of the named string fields that is set in the go-swagger error's Payload, read by reflection because every operation has error types of its own. It surfaces what the server said instead of the framework's "[GET /x][404] body=..." wrapper.
func payloadField(err error, names ...string) string {
	v := reflect.ValueOf(err)
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return ""
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return ""
	}
	payload := v.FieldByName("Payload")
	if !payload.IsValid() {
		return ""
	}
	for payload.Kind() == reflect.Pointer {
		if payload.IsNil() {
			return ""
		}
		payload = payload.Elem()
	}
	if payload.Kind() != reflect.Struct {
		return ""
	}
	for _, name := range names {
		if f := payload.FieldByName(name); f.IsValid() && f.Kind() == reflect.String {
			if s := f.String(); s != "" {
				return s
			}
		}
	}
	return ""
}
