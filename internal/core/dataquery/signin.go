package dataquery

import (
	"regexp"
	"strings"
)

// signInRefused finds a system that did not accept who asked, as opposed to one that knows them and does not let them. Plugins pass both on with one code or none, and with the system's own words.
var signInRefused = regexp.MustCompile(`(?i)\b(?:unauthori[sz]ed|unauthenticated|401|invalid_grant|authentication (?:failed|failure)|access denied for user|login failed|(?:invalid|incorrect|wrong|bad) (?:credentials|password|api[ _-]?key|username or password|user(?:name)?/password))\b`)

// SignInRefused reports whether what a system said means that it did not accept the account or secret it was sent. asked is what it was asked, whose own words it may quote and which prove nothing.
func SignInRefused(said, asked string) bool {
	asked = strings.ToLower(asked)
	for _, found := range signInRefused.FindAllString(said, -1) {
		if !strings.Contains(asked, strings.ToLower(found)) {
			return true
		}
	}
	return false
}

// SignInError is a query a source did not accept Marmot's sign-in for. It reads as the error it holds.
type SignInError struct{ Err error }

func (e *SignInError) Error() string { return e.Err.Error() }

func (e *SignInError) Unwrap() error { return e.Err }
