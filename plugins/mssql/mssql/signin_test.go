package mssql

import (
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

func azureConfig() pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"host": "warehouse.database.windows.net", "audience": "marmot", "encrypt": false,
		"azure": map[string]any{"tenant_id": "11111111-2222-3333-4444-555555555555", "client_id": "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"}}
}

func TestSignInWithMarmotsIdentity(t *testing.T) {
	meta := Meta()
	if err := pluginsdk.ValidateSignIn(meta.SignIn, meta.ConfigSpec); err != nil {
		t.Fatal(err)
	}
	s := &Source{}
	out, err := s.Validate(azureConfig())
	if err != nil {
		t.Fatal(err)
	}
	derived, _, err := pluginsdk.DeriveAudience(meta.SignIn, out)
	if err != nil || derived != "api://AzureADTokenExchange" || pluginsdk.Audience(out) != derived {
		t.Fatalf("audience %q, derived %q %v", pluginsdk.Audience(out), derived, err)
	}
	if !s.config.Encrypt {
		t.Error("an Entra ID token is only sent encrypted")
	}
	if dsn := s.config.dsn("shop"); strings.Contains(dsn, "@") || !strings.Contains(dsn, "encrypt=true") {
		t.Errorf("dsn %s", dsn)
	}
}

func TestSignInWithMarmotsIdentityTakesNoLogin(t *testing.T) {
	raw := azureConfig()
	raw["user"], raw["password"] = "sa", "secret"
	if _, err := (&Source{}).Validate(raw); err == nil || !strings.Contains(err.Error(), "needs no login") {
		t.Fatalf("got %v", err)
	}
}
