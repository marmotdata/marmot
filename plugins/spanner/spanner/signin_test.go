package spanner

import (
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const testProvider = "projects/123456789012/locations/global/workloadIdentityPools/marmot/providers/marmot"

// The plugin offers Marmot's identity as its sign-in, at the settings its config keeps the cloud's credentials in.
func TestSignInWithMarmotsIdentity(t *testing.T) {
	meta := Meta()
	if err := pluginsdk.ValidateSignIn(meta.SignIn, meta.ConfigSpec); err != nil {
		t.Fatal(err)
	}
	config := pluginsdk.RawConfig{"audience": "marmot", "credentials": map[string]any{"workload_identity_provider": testProvider}}
	if got, _, err := pluginsdk.DeriveAudience(meta.SignIn, config); err != nil || got != "https://iam.googleapis.com/"+testProvider {
		t.Fatalf("audience %q, %v", got, err)
	}
}

func TestValidateWithProviderFederates(t *testing.T) {
	out, err := (&Source{}).Validate(pluginsdk.RawConfig{"project_id": "p", "credentials": map[string]any{"workload_identity_provider": testProvider}})
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if got := pluginsdk.Audience(out); got != "https://iam.googleapis.com/"+testProvider {
		t.Errorf("audience %q", got)
	}
}

func TestValidateRefusesProviderWithKey(t *testing.T) {
	_, err := (&Source{}).Validate(pluginsdk.RawConfig{"project_id": "p", "credentials": map[string]any{"workload_identity_provider": testProvider, "credentials_json": "{}"}})
	if err == nil || !strings.Contains(err.Error(), "excludes credentials_json") {
		t.Fatalf("got %v, want a refusal", err)
	}
}
