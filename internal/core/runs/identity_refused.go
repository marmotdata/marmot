package runs

import "regexp"

// What a source that takes the token itself says to one it does not trust, and what the token services of the clouds and the databases behind them say. Being signed in but not allowed something reads differently everywhere and is left out.
var (
	identityRefused = regexp.MustCompile(`(?i)\bunauthori[sz]ed\b|\b(?:http|status|status ?code|code|error)[ :=]{0,2}401\b|\(401\)|authentication ?failed|access denied for user|login failed for user|\bsts:AssumeRoleWithWebIdentity\b|\bInvalidIdentityToken\b|\biam\.serviceAccounts\.getAccessToken\b|\b(?:invalid_grant|unauthorized_client)\b`)
	// Entra ID gives its own numbers beside the OAuth errors, which also stand for an application or tenant that does not exist.
	entraError   = regexp.MustCompile(`AADSTS\d+`)
	entraRefused = regexp.MustCompile(`AADSTS(?:70021|700211|700212|700213)\b`)
)

// maxRefusalSearched is how much of an error is searched, as a source may answer anything at any length.
const maxRefusalSearched = 4 << 10

// IdentityRefused reports whether what a source answered to a pipeline that signed in with Marmot's identity says that it does not trust that pipeline, rather than that it cannot be reached or does not allow something.
func IdentityRefused(message string) bool {
	message = message[:min(len(message), maxRefusalSearched)]
	if entraError.MatchString(message) {
		return entraRefused.MatchString(message)
	}
	return identityRefused.MatchString(message)
}

// markIdentityRefused tells from what a failed run signed in with, not from what its pipeline has been changed to since.
func (r *JobRun) markIdentityRefused(usedIdentity bool) {
	r.IdentityRefused = usedIdentity && r.Status == JobStatusFailed && r.ErrorMessage != nil && IdentityRefused(*r.ErrorMessage)
}
