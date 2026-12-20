package dataform

import (
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const testProvider = "projects/123456789/locations/global/workloadIdentityPools/marmot/providers/marmot"

// The plugin offers Marmot's identity as its sign-in, at the credentials object GCPConfig keeps the cloud's settings in.
func TestSignInWithMarmotsIdentity(t *testing.T) {
	meta := Meta()
	if err := pluginsdk.ValidateSignIn(meta.SignIn, meta.ConfigSpec); err != nil {
		t.Fatal(err)
	}
	out, err := (&Source{}).Validate(baseConfig(map[string]any{"credentials": map[string]any{"workload_identity_provider": testProvider}}))
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if got := pluginsdk.Audience(out); got != "https://iam.googleapis.com/"+testProvider {
		t.Errorf("audience %q", got)
	}
}

func TestValidateRefusesProviderWithKey(t *testing.T) {
	_, err := (&Source{}).Validate(baseConfig(map[string]any{"credentials": map[string]any{"workload_identity_provider": testProvider, "credentials_json": "{}"}}))
	if err == nil || !strings.Contains(err.Error(), "excludes credentials_json") {
		t.Fatalf("got %v, want a refusal", err)
	}
}

func TestValidateWithKeyDoesNotFederate(t *testing.T) {
	out, err := (&Source{}).Validate(baseConfig(map[string]any{"credentials": map[string]any{"credentials_json": "{}"}}))
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if pluginsdk.Federated(out) {
		t.Errorf("config federates without a provider: %v", out)
	}
}

func TestMetaFederatesAndDeclaresVersion(t *testing.T) {
	meta := Meta()
	if !meta.Federates || meta.MarmotVersion != ">=0.13.0" || meta.IdentityScope != pluginsdk.IdentityScopeAccount {
		t.Fatalf("meta %+v", meta)
	}
}
