package postgresql

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
)

const (
	testRoleARN  = "arn:aws:iam::123456789012:role/marmot-rds"
	testProvider = "projects/123456789012/locations/global/workloadIdentityPools/marmot/providers/marmot"
)

func identityConfig(cloud string, settings map[string]any) pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"host": "orders.abc.eu-west-2.rds.amazonaws.com", "user": "marmot_reader", "audience": "marmot", cloud: settings}
}

func TestSignInWithMarmotsIdentity(t *testing.T) {
	meta := Meta()
	if err := pluginsdk.ValidateSignIn(meta.SignIn, meta.ConfigSpec); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		config pluginsdk.RawConfig
		want   string
	}{
		{identityConfig("aws", map[string]any{"role_arn": testRoleARN, "region": "eu-west-2"}), "sts.amazonaws.com"},
		{identityConfig("gcp", map[string]any{"workload_identity_provider": testProvider, "service_account": "marmot@warehouse.iam.gserviceaccount.com"}), "https://iam.googleapis.com/" + testProvider},
		{identityConfig("azure", map[string]any{"tenant_id": "11111111-2222-3333-4444-555555555555", "client_id": "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"}), "api://AzureADTokenExchange"},
	} {
		out, err := (&Source{}).Validate(tc.config)
		if err != nil {
			t.Fatalf("%v: %v", tc.config, err)
		}
		derived, _, err := pluginsdk.DeriveAudience(meta.SignIn, out)
		if err != nil || derived != tc.want || pluginsdk.Audience(out) != tc.want {
			t.Errorf("audience %q, derived %q %v, want %q", pluginsdk.Audience(out), derived, err, tc.want)
		}
	}
}

func TestSignInWithMarmotsIdentityRefusals(t *testing.T) {
	aws := map[string]any{"role_arn": testRoleARN, "region": "eu-west-2"}
	withPassword := identityConfig("aws", aws)
	withPassword["password"] = "secret"
	if _, err := (&Source{}).Validate(withPassword); err == nil || !strings.Contains(err.Error(), "needs no password") {
		t.Errorf("a password too: %v", err)
	}
	two := identityConfig("aws", aws)
	two["azure"] = map[string]any{"tenant_id": "11111111-2222-3333-4444-555555555555", "client_id": "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"}
	if _, err := (&Source{}).Validate(two); err == nil {
		t.Error("two clouds at once")
	}
	if out, err := (&Source{}).Validate(pluginsdk.RawConfig{"host": "db", "user": "u", "password": "p"}); err != nil || pluginsdk.Federated(out) {
		t.Errorf("a password config: %v %v", out, err)
	}
}

func TestSignInWithMarmotsIdentityNeverDisablesTLS(t *testing.T) {
	raw := identityConfig("aws", map[string]any{"role_arn": testRoleARN, "region": "eu-west-2"})
	raw["ssl_mode"] = "disable"
	config, err := parseConfig(raw)
	if err != nil || config.SSLMode != "require" {
		t.Fatalf("ssl_mode %q, %v", config.SSLMode, err)
	}
	raw["ssl_mode"] = "verify-full"
	if config, _ := parseConfig(raw); config.SSLMode != "verify-full" {
		t.Errorf("a stricter mode is kept, got %q", config.SSLMode)
	}
}

// Each connection's password is an RDS authentication token signed with
// the credentials the pipeline's identity token is exchanged for.
func TestSignInWithMarmotsIdentityMakesAnRDSPassword(t *testing.T) {
	issuer := plugintest.NewIssuer(t)
	sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if _, err := issuer.Verify(r.Form.Get("WebIdentityToken"), "sts.amazonaws.com"); err != nil || r.Form.Get("RoleArn") != testRoleARN {
			http.Error(w, fmt.Sprint(err), http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/xml")
		_, _ = fmt.Fprint(w, `<AssumeRoleWithWebIdentityResponse><AssumeRoleWithWebIdentityResult><Credentials>
<AccessKeyId>ASIAMARMOTTEST</AccessKeyId><SecretAccessKey>s</SecretAccessKey><SessionToken>t</SessionToken>
<Expiration>2099-01-01T00:00:00Z</Expiration></Credentials></AssumeRoleWithWebIdentityResult></AssumeRoleWithWebIdentityResponse>`)
	}))
	defer sts.Close()
	t.Setenv("AWS_ENDPOINT_URL_STS", sts.URL)
	t.Setenv("AWS_CONFIG_FILE", "/nonexistent")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/nonexistent")

	config, err := parseConfig(identityConfig("aws", map[string]any{"role_arn": testRoleARN, "region": "eu-west-2"}))
	if err != nil {
		t.Fatal(err)
	}
	ctx := issuer.Context(t, context.Background(), "pipeline:orders", "sts.amazonaws.com")
	password, err := config.identityPassword(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(password, "orders.abc.eu-west-2.rds.amazonaws.com:5432?Action=connect&DBUser=marmot_reader&") ||
		!strings.Contains(password, "X-Amz-Credential=ASIAMARMOTTEST") {
		t.Fatalf("password %s", password)
	}
}
