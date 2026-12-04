package googledrive

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The plugin offers Marmot's identity as its sign-in, at the settings its
// config keeps the cloud's credentials in.
func TestSignInWithMarmotsIdentity(t *testing.T) {
	meta := Meta()
	if err := pluginsdk.ValidateSignIn(meta.SignIn, meta.ConfigSpec); err != nil {
		t.Fatal(err)
	}
	const provider = "projects/123456789012/locations/global/workloadIdentityPools/marmot/providers/marmot"
	config := pluginsdk.RawConfig{"audience": "marmot", "credentials": map[string]any{"workload_identity_provider": provider}}
	if got, _, err := pluginsdk.DeriveAudience(meta.SignIn, config); err != nil || got != "https://iam.googleapis.com/"+provider {
		t.Fatalf("audience %q, %v", got, err)
	}
}
