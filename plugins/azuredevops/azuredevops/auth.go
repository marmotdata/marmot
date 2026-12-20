package azuredevops

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// patEnv is read when the config names no credential, so a runner can keep a personal access token in its environment and out of the pipeline file. It is the variable the Azure DevOps CLI reads.
	patEnv = "AZURE_DEVOPS_EXT_PAT"
	// devOpsScope is the Entra ID scope of Azure DevOps, which is the same for every organisation.
	devOpsScope = "499b84ac-1321-427f-aa17-267ca6975798/.default"
	// tokenSlack renews an Entra token this long before it expires.
	tokenSlack = 2 * time.Minute
)

// authMethod is how the config signs in.
type authMethod int

const (
	authPAT authMethod = iota
	authConnection
	authServicePrincipal
	authFederated
)

var errConnectionNotExchanged = errors.New("this pipeline is connected with Connect to Azure DevOps, which this Marmot cannot use; set a personal access token or a service principal instead")

// method decides how the config signs in. A token alongside a connection is the Entra access token Marmot set from it; a connection with no token means this Marmot could not exchange it.
func (c *Config) method() (authMethod, error) {
	switch {
	case c.Connection != "" && c.Token != "":
		return authConnection, nil
	case c.Connection != "":
		return 0, errConnectionNotExchanged
	case c.Token != "":
		return authPAT, nil
	case c.ClientSecret != "":
		return authServicePrincipal, nil
	case c.TenantID != "" || c.ClientID != "":
		return authFederated, nil
	}
	return authPAT, nil
}

// validateAuth checks that exactly one way of signing in is configured, and binds a federated config to Entra ID's audience.
func (c *Config) validateAuth(raw pluginsdk.RawConfig) error {
	federated := &pluginsdk.AzureCredentials{TenantID: c.TenantID, ClientID: c.ClientID}
	switch {
	case c.Connection != "":
		if c.ClientSecret != "" || c.TenantID != "" || c.ClientID != "" {
			return invalid("connection", "a connected pipeline signs in with its connection; remove tenant_id, client_id and client_secret")
		}
		return nil
	case c.Token != "":
		if c.ClientSecret != "" || c.TenantID != "" || c.ClientID != "" {
			return invalid("token", "a personal access token excludes tenant_id, client_id and client_secret; set one way of signing in")
		}
		if pluginsdk.Audience(raw) != "" {
			return invalid("audience", "a personal access token needs no Marmot identity token")
		}
		return nil
	case c.ClientSecret != "":
		if !uuidPattern.MatchString(c.TenantID) || !uuidPattern.MatchString(c.ClientID) {
			return invalid("client_secret", "a service principal needs tenant_id and client_id, each a UUID")
		}
		if pluginsdk.Audience(raw) != "" {
			return invalid("audience", "a service principal with a client secret needs no Marmot identity token")
		}
		return nil
	}
	// Without a secret, tenant_id and client_id federate Marmot's identity; Federate checks them and derives the audience.
	return federated.Federate(raw)
}

// authorizer returns how to sign each request in.
func (s *Source) authorizer(ctx context.Context, config *Config, httpClient *http.Client) (authorizer, error) {
	m, err := config.method()
	if err != nil {
		return nil, err
	}
	switch m {
	case authConnection:
		return staticHeader("Bearer " + config.Token), nil
	case authServicePrincipal:
		src := &secretTokens{http: httpClient, login: s.endpoints().login, tenant: config.TenantID, clientID: config.ClientID, secret: config.ClientSecret}
		return src.header, nil
	case authFederated:
		cred, err := (&pluginsdk.AzureCredentials{TenantID: config.TenantID, ClientID: config.ClientID}).Credential(ctx)
		if err != nil {
			return nil, err
		}
		return federatedHeader(cred), nil
	}
	pat := config.Token
	if pat == "" {
		pat = s.getenv(patEnv)
	}
	if pat == "" {
		return nil, errors.New("no Azure DevOps credential: set a personal access token, a service principal or tenant_id and client_id, or connect the pipeline to Azure DevOps")
	}
	// A personal access token is sent as the password of basic auth with an empty user name.
	return staticHeader("Basic " + base64.StdEncoding.EncodeToString([]byte(":"+pat))), nil
}

func staticHeader(h string) authorizer {
	return func(context.Context) (string, error) { return h, nil }
}

func federatedHeader(cred azcore.TokenCredential) authorizer {
	return func(ctx context.Context) (string, error) {
		tok, err := cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{devOpsScope}})
		if err != nil {
			return "", fmt.Errorf("getting an Entra ID token for Azure DevOps: %w", err)
		}
		return "Bearer " + tok.Token, nil
	}
}

// secretTokens gets and caches service principal tokens through Entra ID's client credentials grant.
type secretTokens struct {
	http     *http.Client
	login    string
	tenant   string
	clientID string
	secret   string

	mu      sync.Mutex
	token   string
	expires time.Time
}

func (s *secretTokens) header(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != "" && time.Now().Before(s.expires.Add(-tokenSlack)) {
		return "Bearer " + s.token, nil
	}
	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {s.clientID},
		"client_secret": {s.secret},
		"scope":         {devOpsScope},
	}
	u := strings.TrimRight(s.login, "/") + "/" + url.PathEscape(s.tenant) + "/oauth2/v2.0/token"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("building the Entra ID token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := s.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("asking Entra ID for a token: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("reading Entra ID's answer: %w", err)
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.Unmarshal(raw, &out)
	if resp.StatusCode != http.StatusOK || out.AccessToken == "" {
		// Entra ID's error code and the first line of its description say why without echoing the secret.
		desc, _, _ := strings.Cut(out.Description, "\r\n")
		return "", fmt.Errorf("Entra ID refused the service principal (%d %s): %s", resp.StatusCode, clean(out.Error), clean(desc))
	}
	s.token = out.AccessToken
	s.expires = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second)
	return "Bearer " + s.token, nil
}
