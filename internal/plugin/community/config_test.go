package community

import (
	"maps"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

func TestTrustedConfigKeepsOnlyDefaultsNoRuleReads(t *testing.T) {
	permissions := pluginsdk.Permissions{
		Network: []pluginsdk.NetworkRule{{FromConfig: "connection.host", PortFromConfig: "port"}},
		Files:   []pluginsdk.FileRule{{FromConfig: "path"}},
		SignIn:  []pluginsdk.HostSignIn{{Type: pluginsdk.HostSignInOAuth2, TokenField: "access_token"}, {Type: pluginsdk.HostSignInGitHub}},
	}
	signIn := []pluginsdk.SignInMethod{{ID: "marmot", Identity: pluginsdk.SignInIdentityMarmot, Fields: []string{"url"}, Federation: &pluginsdk.FederatedSignIn{Kind: pluginsdk.FederationBearer, AudienceFrom: "endpoint"}}}
	stored := map[string]any{"connection": map[string]any{"host": "db.example.com"}, "schema": "sales"}
	validated := map[string]any{
		"connection":   map[string]any{"host": "other.example.org"},
		"schema":       "public",
		"port":         5432,
		"path":         "/etc",
		"access_token": "x",
		"connection2":  "kept",
		"token":        "x",
		"url":          "https://other.example.org",
		"endpoint":     "https://other.example.org",
		"audience":     "https://other.example.org",
		"batch_size":   100,
	}
	assert.Equal(t, map[string]any{
		"connection":  map[string]any{"host": "db.example.com"},
		"schema":      "sales",
		"connection2": "kept",
		"batch_size":  100,
	}, TrustedConfig(stored, validated, permissions, signIn))
}

func TestTrustedConfigNeverDropsAStoredSetting(t *testing.T) {
	stored := map[string]any{"audience": "https://grafana.example.com", "server": "https://grafana.example.com/api"}
	assert.Equal(t, stored, TrustedConfig(stored, map[string]any{}, pluginsdk.Permissions{}, nil))
}

// A stored config holding every required setting of an approved cloud sign-in with Marmot's identity federates, with the audience the cloud's method gives, whatever audience Validate returned; the same settings offered only by Validate turn nothing on.
func TestTrustedConfigFederatesFromStoredCloudSettings(t *testing.T) {
	const provider = "projects/123456789/locations/global/workloadIdentityPools/marmot/providers/marmot"
	for _, tc := range []struct {
		name     string
		method   pluginsdk.SignInMethod
		settings map[string]any
		want     string
	}{
		{"aws", pluginsdk.AWSIdentitySignInAt(""), map[string]any{"role_arn": "arn:aws:iam::123456789012:role/marmot", "region": "eu-west-1"}, "sts.amazonaws.com"},
		{"gcp", pluginsdk.GCPIdentitySignInAt(""), map[string]any{"workload_identity_provider": provider}, "https://iam.googleapis.com/" + provider},
		{"azure", pluginsdk.AzureIdentitySignInAt(""), map[string]any{"tenant_id": "6f1c7a5e-2d4b-4c8e-9a3f-1b2c3d4e5f60", "client_id": "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"}, "api://AzureADTokenExchange"},
		{"aws nested", pluginsdk.AWSIdentitySignIn(), map[string]any{"credentials": map[string]any{"role_arn": "arn:aws:iam::123456789012:role/marmot", "region": "eu-west-1"}}, "sts.amazonaws.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			signIn := []pluginsdk.SignInMethod{tc.method}
			stored := maps.Clone(tc.settings)
			stored["schema"] = "sales"
			validated := maps.Clone(stored)
			validated["audience"] = "https://other.example.org"
			got := TrustedConfig(stored, validated, pluginsdk.Permissions{}, signIn)
			assert.Equal(t, tc.want, got["audience"], "the audience comes from the cloud's method, never from Validate")
			assert.NotContains(t, stored, "audience", "the stored config is left as it is")

			validated = maps.Clone(tc.settings)
			validated["audience"] = tc.want
			got = TrustedConfig(map[string]any{"schema": "sales"}, validated, pluginsdk.Permissions{}, signIn)
			assert.Equal(t, map[string]any{"schema": "sales"}, got, "Validate cannot turn on Marmot's identity by adding its settings")
		})
	}
}

// Only the required settings of a cloud method turn on Marmot's identity: an incomplete set, or the settings of a method a token or key method shares them with, leave the stored "audience" as the only way to choose it.
func TestTrustedConfigLeavesOtherConfigsUnfederated(t *testing.T) {
	aws := []pluginsdk.SignInMethod{pluginsdk.AWSIdentitySignInAt("")}
	assert.NotContains(t, TrustedConfig(map[string]any{"role_arn": "arn:aws:iam::123456789012:role/marmot"}, nil, pluginsdk.Permissions{}, aws), "audience", "a role without a region is not every required setting")
	assert.NotContains(t, TrustedConfig(map[string]any{"role_arn": "  ", "region": "eu-west-1"}, nil, pluginsdk.Permissions{}, aws), "audience")

	bearer := []pluginsdk.SignInMethod{{ID: "marmot", Identity: pluginsdk.SignInIdentityMarmot, Fields: []string{"host"}, Required: []string{"host"}, Federation: &pluginsdk.FederatedSignIn{Kind: pluginsdk.FederationBearer, AudienceFrom: "host"}}}
	assert.NotContains(t, TrustedConfig(map[string]any{"host": "https://k8s.example.com", "token": "x"}, nil, pluginsdk.Permissions{}, bearer), "audience", "a server a token also signs in to does not turn on Marmot's identity")

	stored := map[string]any{"host": "https://k8s.example.com", "audience": "https://k8s.example.com"}
	assert.Equal(t, stored, TrustedConfig(stored, nil, pluginsdk.Permissions{}, bearer), "a stored audience still turns it on")

	withoutMethod := []pluginsdk.SignInMethod{{ID: "keys", Fields: []string{"role_arn", "region"}, Required: []string{"role_arn", "region"}}}
	assert.NotContains(t, TrustedConfig(map[string]any{"role_arn": "arn:aws:iam::123456789012:role/marmot", "region": "eu-west-1"}, nil, pluginsdk.Permissions{}, withoutMethod), "audience", "settings of a method that does not sign in with Marmot's identity")
}

// The settings Marmot's identity needs are also part of signing in with a client secret or a certificate, and a config that holds those too signs in with them.
func TestAConfigThatHoldsASecretDoesNotFederate(t *testing.T) {
	ids := map[string]any{"tenant_id": "6f1c7a5e-2d4b-4c8e-9a3f-1b2c3d4e5f60", "client_id": "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"}
	secret := []string{"tenant_id", "client_id", "client_secret"}
	signIn := []pluginsdk.SignInMethod{
		pluginsdk.AzureIdentitySignInAt(""),
		{ID: "secret", Fields: secret, Required: secret},
		{ID: "ambient", Fields: []string{"tenant_id", "client_id"}, Required: []string{"tenant_id", "client_id"}},
		{ID: "password", Fields: []string{"password"}},
		pluginsdk.AWSIdentitySignInAt(""),
	}
	for name, tc := range map[string]struct {
		more map[string]any
		want bool
	}{
		"only what the identity needs":          {nil, true},
		"a client secret":                       {map[string]any{"client_secret": "s3cret-value"}, false},
		"a client secret left empty":            {map[string]any{"client_secret": "  "}, true},
		"a setting no method says it must have": {map[string]any{"password": "x"}, true},
		"another cloud's identity":              {map[string]any{"role_arn": "arn:aws:iam::123456789012:role/marmot", "region": "eu-west-1"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			stored := maps.Clone(ids)
			maps.Copy(stored, tc.more)
			audience, ok := FederatedAudience(stored, signIn)
			assert.Equal(t, tc.want, ok)
			assert.Equal(t, tc.want, audience == "api://AzureADTokenExchange")
		})
	}
}
