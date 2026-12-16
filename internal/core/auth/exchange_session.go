package auth

import (
	"time"

	"github.com/marmotdata/marmot/internal/core/user"
)

// OpaqueTokenAssumedLifetime is how long an access token Marmot cannot read is assumed to live. Such a token says nothing about when it was issued, so after a person is signed out everywhere it is refused for this long, by which time any token from before has expired.
const OpaqueTokenAssumedLifetime = 24 * time.Hour

// checkExchangedSession refuses a provider token issued before the person was signed out everywhere, as CheckUserSession does for Marmot's own tokens. A token with no issue time is refused for OpaqueTokenAssumedLifetime after a sign-out-all. Whether the account is active is left to the caller, which answers that in its own words.
func checkExchangedSession(u *user.User, issuedAt, now time.Time) error {
	if u.SessionsInvalidatedAt == nil {
		return nil
	}
	if issuedAt.IsZero() {
		if now.Sub(*u.SessionsInvalidatedAt) < OpaqueTokenAssumedLifetime {
			return ErrSessionRevoked
		}
		return nil
	}
	if issuedAt.Before(u.SessionsInvalidatedAt.Truncate(time.Second)) {
		return ErrSessionRevoked
	}
	return nil
}
