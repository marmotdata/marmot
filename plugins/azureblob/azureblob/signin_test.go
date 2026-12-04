package azureblob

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
	config := pluginsdk.RawConfig{"audience": "marmot", "tenant_id": "11111111-2222-3333-4444-555555555555", "client_id": "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"}
	if got, _, err := pluginsdk.DeriveAudience(meta.SignIn, config); err != nil || got != "api://AzureADTokenExchange" {
		t.Fatalf("audience %q, %v", got, err)
	}
}
