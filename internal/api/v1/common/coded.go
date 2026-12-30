package common

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"
)

// CodedError is an error a client acts on by its code, which never changes, while the text is for people and may.
type CodedError struct {
	Error string `json:"error"`
	Code  string `json:"code"`
	// RequestID matches the X-Request-Id header and the server log line.
	RequestID string `json:"request_id,omitempty"`
} // @name CodedError

// Option is one thing the person looking could do. When they cannot, Code is the code the route would refuse with and Reason says why in words that can be shown.
type Option struct {
	Allowed bool   `json:"allowed"`
	Code    string `json:"code,omitempty"`
	Reason  string `json:"reason,omitempty"`
	// Needs is what an allowed one still asks for: recent_sign_in is confirming it is them, since they signed in too long ago, confirm_name is typing the target's name, and reason is saying why.
	Needs []string `json:"needs,omitempty" enums:"recent_sign_in,confirm_name,reason"`
} // @name AllowedOption

// RespondCoded sends an error with its code.
func RespondCoded(w http.ResponseWriter, status int, code, message string) {
	RespondJSON(w, status, CodedError{Error: Sentence(message), Code: code, RequestID: w.Header().Get(RequestIDHeader)})
}

// Sentence starts s with a capital, since Go's errors do not and people read them.
func Sentence(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 || !unicode.IsLower(r) {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

// DecodeStrict reads a JSON body of at most limit bytes into v and answers the request itself when it cannot. A field v does not have is refused, so a misspelt one is never quietly left out. optional accepts no body at all.
func DecodeStrict(w http.ResponseWriter, r *http.Request, limit int64, v any, optional bool) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if err == nil {
		// Whatever follows was not read as part of the request, so it is not one Marmot understood.
		if _, err = dec.Token(); errors.Is(err, io.EOF) {
			return true
		}
		err = errors.Join(errors.New("more than one JSON value"), err)
	} else if optional && errors.Is(err, io.EOF) {
		return true
	}
	if tooLarge := new(http.MaxBytesError); errors.As(err, &tooLarge) {
		RespondCoded(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("The request is over %d KiB", limit>>10))
		return false
	}
	message := "Invalid request body"
	if name, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		message += ": there is no field " + name
	}
	RespondCoded(w, http.StatusBadRequest, "invalid", message)
	return false
}
