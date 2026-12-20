package azuredatafactory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// defaultLoginBase and defaultAPIBase are Microsoft's public cloud endpoints. They are fixed: the client secret is only ever sent to Entra ID's own sign-in host, and the token only to Azure Resource Manager.
	defaultLoginBase = "https://login.microsoftonline.com"
	defaultAPIBase   = "https://management.azure.com"
	// armScope asks Entra ID for a token for Azure Resource Manager with the roles granted to the identity.
	armScope = "https://management.azure.com/.default"
	// apiVersion is the Microsoft.DataFactory REST API version the plugin reads.
	apiVersion = "2018-06-01"
	// maxRetries bounds how often one request is retried after a 429 or 503.
	maxRetries = 4
	// maxRetryWait caps a Retry-After the service asks for.
	maxRetryWait = 60 * time.Second
	// maxBody bounds a response the plugin reads.
	maxBody = 64 << 20
	// maxPages bounds how many pages one list follows, far above what a factory holds.
	maxPages = 1000
)

// apiError is a non-2xx answer from Entra ID or Azure Resource Manager, with the code and message the service gave and nothing from the request.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("Azure answered %d", e.Status)
	if e.Code != "" {
		msg += " " + e.Code
	}
	if e.Message != "" {
		msg += ": " + e.Message
	}
	return msg
}

func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// client calls Azure Resource Manager as an app registration or a federated identity.
type client struct {
	http           *http.Client
	loginBase      string
	apiBase        string
	subscriptionID string
	tenantID       string
	clientID       string
	secret         string
	userAgent      string
	// sleep waits between retries; tests replace it.
	sleep func(context.Context, time.Duration) error

	// tokenSource, when set, gives tokens in place of the client credentials grant: one from a federated Azure credential.
	tokenSource func(context.Context) (string, time.Time, error)

	mu      sync.Mutex
	token   string
	expires time.Time
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func newClient(ctx context.Context, config *Config, s *Source, userAgent string) (*client, error) {
	login, api := defaultLoginBase, defaultAPIBase
	if s != nil && s.loginBase != "" {
		login = s.loginBase
	}
	if s != nil && s.apiBase != "" {
		api = s.apiBase
	}
	hc := pluginsdk.HTTPClient(ctx)
	hc.Timeout = requestTimeout
	c := &client{
		http:           hc,
		loginBase:      login,
		apiBase:        api,
		subscriptionID: strings.ToLower(config.SubscriptionID),
		tenantID:       config.TenantID,
		clientID:       config.ClientID,
		secret:         config.ClientSecret,
		userAgent:      userAgent,
		sleep:          sleepCtx,
	}
	if config.signIn() == signInFederated {
		cred, err := config.azureCredentials().Credential(ctx)
		if err != nil {
			return nil, err
		}
		c.tokenSource = func(ctx context.Context) (string, time.Time, error) {
			tok, err := cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{armScope}})
			if err != nil {
				return "", time.Time{}, fmt.Errorf("signing in to Entra ID with Marmot's identity: %w", err)
			}
			return tok.Token, tok.ExpiresOn, nil
		}
	}
	return c, nil
}

// accessToken returns a cached token, or signs in when it is missing or about to expire.
func (c *client) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Before(c.expires) {
		return c.token, nil
	}
	if c.tokenSource != nil {
		token, expires, err := c.tokenSource(ctx)
		if err != nil {
			return "", err
		}
		c.token, c.expires = token, expires.Add(-time.Minute)
		return c.token, nil
	}
	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {c.clientID},
		"client_secret": {c.secret},
		"scope":         {armScope},
	}
	endpoint := c.loginBase + "/" + url.PathEscape(c.tenantID) + "/oauth2/v2.0/token"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("building the sign-in request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("signing in to Entra ID: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("reading the sign-in response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		// error_description is left out: it can echo the request.
		return "", fmt.Errorf("signing in to Entra ID: %w", &apiError{Status: resp.StatusCode, Code: e.Error})
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &tok); err != nil || tok.AccessToken == "" {
		return "", fmt.Errorf("signing in to Entra ID: the response carried no access token")
	}
	c.token = tok.AccessToken
	// A minute early, so a token never expires in flight.
	c.expires = time.Now().Add(time.Duration(tok.ExpiresIn)*time.Second - time.Minute)
	return c.token, nil
}

// do sends one request to a path under the API base, retrying 429 and 503 as long as the service asks, and decodes a JSON answer into out when out is not nil. path is already escaped and carries its query, api-version included.
func (c *client) do(ctx context.Context, method, path string, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encoding the request: %w", err)
		}
	}
	for attempt := 0; ; attempt++ {
		token, err := c.accessToken(ctx)
		if err != nil {
			return err
		}
		var reader io.Reader
		if payload != nil {
			reader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.apiBase+path, reader)
		if err != nil {
			return fmt.Errorf("building the request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if c.userAgent != "" {
			req.Header.Set("User-Agent", c.userAgent)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return fmt.Errorf("%s %s: %w", method, redactPath(path), err)
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
		resp.Body.Close()
		if err != nil {
			return fmt.Errorf("%s %s: reading the response: %w", method, redactPath(path), err)
		}
		if (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable) && attempt < maxRetries {
			if err := c.sleep(ctx, retryAfter(resp.Header.Get("Retry-After"), attempt)); err != nil {
				return err
			}
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			e := &apiError{Status: resp.StatusCode}
			var body struct {
				Error struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(raw, &body) == nil {
				e.Code, e.Message = body.Error.Code, body.Error.Message
			}
			return fmt.Errorf("%s %s: %w", method, redactPath(path), e)
		}
		if out != nil && len(bytes.TrimSpace(raw)) > 0 {
			if err := json.Unmarshal(raw, out); err != nil {
				return fmt.Errorf("%s %s: decoding the response: %w", method, redactPath(path), err)
			}
		}
		return nil
	}
}

// redactPath drops the query from a path for errors.
func redactPath(path string) string {
	p, _, _ := strings.Cut(path, "?")
	return p
}

// retryAfter reads a Retry-After in seconds, or backs off exponentially when there is none.
func retryAfter(header string, attempt int) time.Duration {
	if n, err := strconv.Atoi(strings.TrimSpace(header)); err == nil && n >= 0 {
		return min(time.Duration(n)*time.Second, maxRetryWait)
	}
	return min(time.Duration(1<<attempt)*time.Second, maxRetryWait)
}

// withVersion adds the api-version to a path.
func withVersion(path string) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + "api-version=" + apiVersion
}

// list reads every page of an ARM list and decodes each element with each. A nextLink is followed only when it stays on the API base, so the token never leaves Azure Resource Manager.
func listAll[T any](ctx context.Context, c *client, path string) ([]T, error) {
	var out []T
	next := withVersion(path)
	for page := 0; next != ""; page++ {
		if page == maxPages {
			return nil, fmt.Errorf("GET %s: more than %d pages", redactPath(path), maxPages)
		}
		var resp struct {
			Value    []T    `json:"value"`
			NextLink string `json:"nextLink"`
		}
		if err := c.do(ctx, http.MethodGet, next, nil, &resp); err != nil {
			return nil, err
		}
		out = append(out, resp.Value...)
		next = ""
		if resp.NextLink != "" {
			rel, ok := strings.CutPrefix(resp.NextLink, c.apiBase+"/")
			if !ok {
				return nil, fmt.Errorf("GET %s: the next page is not on %s", redactPath(path), c.apiBase)
			}
			next = "/" + rel
		}
	}
	return out, nil
}

// factoryPath is the ARM path of a factory, built from the parts the config or a tool gives, each escaped.
func (c *client) factoryPath(resourceGroup, factory string) string {
	return "/subscriptions/" + url.PathEscape(c.subscriptionID) + "/resourceGroups/" + url.PathEscape(resourceGroup) +
		"/providers/Microsoft.DataFactory/factories/" + url.PathEscape(factory)
}

// listFactories lists the factories in the resource groups named, or in the whole subscription when none is. A factory is listed once even when two entries name its resource group.
func (c *client) listFactories(ctx context.Context, resourceGroups []string) ([]factory, error) {
	var all []factory
	if len(resourceGroups) == 0 {
		fs, err := listAll[factory](ctx, c, "/subscriptions/"+url.PathEscape(c.subscriptionID)+"/providers/Microsoft.DataFactory/factories")
		if err != nil {
			return nil, fmt.Errorf("listing factories: %w", err)
		}
		all = fs
	} else {
		for _, rg := range resourceGroups {
			fs, err := listAll[factory](ctx, c, "/subscriptions/"+url.PathEscape(c.subscriptionID)+"/resourceGroups/"+url.PathEscape(rg)+"/providers/Microsoft.DataFactory/factories")
			if err != nil {
				return nil, fmt.Errorf("listing factories in resource group %s: %w", rg, err)
			}
			all = append(all, fs...)
		}
	}
	seen := map[string]bool{}
	out := all[:0]
	for _, f := range all {
		key := strings.ToLower(f.ID)
		if seen[key] || f.Name == "" || f.resourceGroup() == "" {
			continue
		}
		seen[key] = true
		out = append(out, f)
	}
	return out, nil
}

// readFactory reads everything the plugin catalogues in one factory. Any list that fails fails the run.
func (c *client) readFactory(ctx context.Context, f factory) (*factoryContents, error) {
	base := c.factoryPath(f.resourceGroup(), f.Name)
	var (
		out factoryContents
		err error
	)
	if out.Pipelines, err = listAll[pipelineResource](ctx, c, base+"/pipelines"); err != nil {
		return nil, fmt.Errorf("listing the pipelines of factory %s: %w", f.Name, err)
	}
	if out.Datasets, err = listAll[datasetResource](ctx, c, base+"/datasets"); err != nil {
		return nil, fmt.Errorf("listing the datasets of factory %s: %w", f.Name, err)
	}
	if out.LinkedServices, err = listAll[linkedServiceResource](ctx, c, base+"/linkedservices"); err != nil {
		return nil, fmt.Errorf("listing the linked services of factory %s: %w", f.Name, err)
	}
	if out.DataFlows, err = listAll[dataFlowResource](ctx, c, base+"/dataflows"); err != nil {
		return nil, fmt.Errorf("listing the data flows of factory %s: %w", f.Name, err)
	}
	if out.Triggers, err = listAll[triggerResource](ctx, c, base+"/triggers"); err != nil {
		return nil, fmt.Errorf("listing the triggers of factory %s: %w", f.Name, err)
	}
	return &out, nil
}
