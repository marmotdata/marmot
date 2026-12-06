package auth

import "time"

// RecentSignInWindow is how long a sign-in counts as recent for an action that asks the person to prove who they are again, such as changing a password without knowing the old one. An hour keeps the asking to once a sitting.
const RecentSignInWindow = time.Hour

// SignedInRecently reports whether a session token issued at issuedAt came from a sign-in within RecentSignInWindow of now. Every session token is minted by a sign-in or a confirm-it's-you, never by a refresh, so its issue time is when the person last proved who they are. A zero time, or one more than a minute ahead of now, is not recent: a clock a little fast is tolerated, anything else is a token to distrust.
func SignedInRecently(issuedAt, now time.Time) bool {
	if issuedAt.IsZero() || issuedAt.After(now.Add(time.Minute)) {
		return false
	}
	return now.Sub(issuedAt) <= RecentSignInWindow
}
