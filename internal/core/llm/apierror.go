package llm

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ErrNotAModelAPI means something answered at the base URL, but not in the form of a model's API, such as a web page.
var ErrNotAModelAPI = errors.New("the answer is not one from a model's API")

// StatusError is an answer from the model's server that is an error.
type StatusError struct {
	// StatusCode is the HTTP status.
	StatusCode int
	// Message is what the server said, without the API key in case the server repeated it.
	Message string

	text string
	err  error
	// overflow is set when the server refused the request for being too long
	overflow bool
	// unreadableReasoning is set when OpenAI could not read the reasoning it was sent back
	unreadableReasoning bool
}

// newStatusError is err, a call answered with status, told as api and detail (see errorDetail). The text of err itself is left out, because it can hold the whole answer.
func newStatusError(api string, status int, request, detail string, err error) *StatusError {
	text := fmt.Sprintf("%s: status %d: %s", api, status, detail)
	if request != "" {
		text = fmt.Sprintf("%s: status %d (request %s): %s", api, status, request, detail)
	}
	return &StatusError{StatusCode: status, Message: detail, text: text, err: err}
}

func (e *StatusError) Error() string { return e.text }
func (e *StatusError) Unwrap() error { return e.err }

// Is makes a refusal of a request that is too long match ErrContextOverflow.
func (e *StatusError) Is(target error) bool { return e.overflow && target == ErrContextOverflow }

// accessToken is the form of the access tokens a workload identity gets, which only the client library holds.
var accessToken = regexp.MustCompile(`sk-ant-oat[A-Za-z0-9_-]*`)

// withoutKey is s with the API key and any access token replaced, since a server may repeat what it was sent in its error and errors are logged and shown.
func withoutKey(s, key string) string {
	s = accessToken.ReplaceAllString(s, "[redacted]")
	if key == "" {
		return s
	}
	return strings.ReplaceAll(s, key, "[redacted]")
}
