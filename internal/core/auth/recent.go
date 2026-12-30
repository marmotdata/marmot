package auth

import "time"

// RecentSignInWindow is how long a sign-in counts as recent for an action that asks the person to prove who they are again, such as changing a password without knowing the old one. An hour keeps the asking to once a sitting.
const RecentSignInWindow = time.Hour

// SignedInRecently reports whether a sign-in at signedInAt, which Claims.SignInTime gives, is within RecentSignInWindow of now. A zero time, or one more than a minute ahead of now, is not recent: a clock a little fast is tolerated, anything else is a token to distrust.
func SignedInRecently(signedInAt, now time.Time) bool {
	if signedInAt.IsZero() || signedInAt.After(now.Add(time.Minute)) {
		return false
	}
	return now.Sub(signedInAt) <= RecentSignInWindow
}
