package unitycatalog

import (
	"context"
	"net/http"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// databricksTokenPath is a Databricks workspace's OAuth token endpoint,
// which swaps a token from a trusted issuer for a Databricks one.
const databricksTokenPath = "/oidc/v1/token" //nolint:gosec // G101: a URL path, not a credential

// signInMethods are Marmot's identity on Databricks, swapped for a
// Databricks token through a federation policy, and a token for any
// Unity Catalog server.
func signInMethods() []pluginsdk.SignInMethod {
	return []pluginsdk.SignInMethod{
		{
			ID: "marmot", Identity: pluginsdk.SignInIdentityMarmot, Fields: []string{"client_id"},
			Federation: &pluginsdk.FederatedSignIn{
				Kind: pluginsdk.FederationTokenExchange, AudienceFrom: "host",
				Trust: []pluginsdk.TrustStep{
					{
						Title: "Let the service principal trust this pipeline", Language: "sh",
						Text: "Use the service principal's numeric ID from the account console. Databricks fetches the keys from the issuer; for an issuer it can't reach, add jwks_json.",
						Code: "databricks account service-principal-federation-policy create <service-principal-id> --json '{\n" +
							"  \"oidc_policy\": {\n" +
							"    \"issuer\": \"{{issuer}}\",\n" +
							"    \"audiences\": [\"{{audience}}\"],\n" +
							"    \"subject\": \"{{subject}}\"\n" +
							"  }\n}'",
					},
					{
						Title: "Grant the service principal read access",
						Text:  "Grant it USE CATALOG, USE SCHEMA and BROWSE, or SELECT, on the catalogs Marmot catalogues.",
					},
				},
			},
		},
		{
			ID: "token", Label: "Access token", Description: "Paste a personal access token or a Unity Catalog server's token.",
			Fields: []string{"token"},
		},
	}
}

// federate binds a config signing in with Marmot's identity to the host it
// sends the token to, and refuses a token alongside it.
func federate(config *Config, raw pluginsdk.RawConfig) error {
	if !pluginsdk.Federated(raw) {
		return nil
	}
	if config.Token != "" {
		return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{
			Field: "token", Message: "signing in with Marmot's identity needs no token; remove it",
		}}}
	}
	audience, _, err := pluginsdk.DeriveAudience(signInMethods(), raw)
	if err != nil {
		return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: "host", Message: err.Error()}}}
	}
	pluginsdk.SetAudience(raw, audience)
	return nil
}

// identityBearer swaps the call's identity token for a Databricks token at
// the workspace, as the service principal when the config names one.
func (c *Config) identityBearer(ctx context.Context, audience string, client *http.Client) (func() (string, error), error) {
	tokens, err := pluginsdk.IdentityTokenExchange(ctx, pluginsdk.TokenExchangeConfig{
		Audience: audience, TokenURL: c.Host + databricksTokenPath,
		ClientID: c.ClientID, Scopes: []string{"all-apis"}, HTTPClient: client,
	})
	if err != nil {
		return nil, err
	}
	return func() (string, error) {
		token, err := tokens.Token()
		if err != nil {
			return "", err
		}
		return token.AccessToken, nil
	}, nil
}
