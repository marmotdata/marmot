package databricks

import (
	"context"
	"net/http"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// signInMethods are a service principal's OAuth secret, Marmot's identity swapped for a workspace token through a federation policy, and a personal access token.
func signInMethods() []pluginsdk.SignInMethod {
	return []pluginsdk.SignInMethod{
		{
			ID: "oauth", Label: "Service principal", Description: "Sign in as a service principal with an OAuth secret it was given in the account console.",
			Fields: []string{"client_id", "client_secret"}, Required: []string{"client_id", "client_secret"},
		},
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
						Text:  "Grant it USE CATALOG, USE SCHEMA and BROWSE on the catalogs Marmot catalogues, and CAN VIEW on the jobs, pipelines, warehouses and dashboards.",
					},
				},
			},
		},
		{
			ID: "token", Label: "Personal access token", Description: "Paste a personal access token.",
			Fields: []string{"token"}, Required: []string{"token"},
		},
	}
}

// federate binds a config signing in with Marmot's identity to the host it sends the token to, and refuses a token or secret alongside it.
func federate(config *Config, raw pluginsdk.RawConfig) error {
	if config.Token != "" {
		return invalid("token", "signing in with Marmot's identity needs no token; remove it")
	}
	if config.ClientSecret != "" {
		return invalid("client_secret", "signing in with Marmot's identity needs no OAuth secret; remove it")
	}
	audience, _, err := pluginsdk.DeriveAudience(signInMethods(), raw)
	if err != nil {
		return invalid("host", err.Error())
	}
	pluginsdk.SetAudience(raw, audience)
	return nil
}

// identityBearer swaps the call's identity token for a workspace token, as the service principal when the config names one.
func (c *Config) identityBearer(ctx context.Context, audience string, client *http.Client) (func() (string, error), error) {
	tokens, err := pluginsdk.IdentityTokenExchange(ctx, pluginsdk.TokenExchangeConfig{
		Audience: audience, TokenURL: c.Host + tokenPath,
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
