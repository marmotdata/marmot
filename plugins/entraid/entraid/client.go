package entraid

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// pageSize is what every list asks for; 999 is the most Graph sends on one page of directory objects.
	pageSize = 999
	// maxPages bounds one list, so a server that keeps sending a next link cannot keep a run going for ever.
	maxPages = 2000
	// requestTimeout bounds one request, its retries included.
	requestTimeout = 2 * time.Minute
	// maxRetries, retryDelay and maxRetryWait are how a throttled or unavailable answer is retried: up to three times, after the Retry-After Graph sends or else 3, 6 and 12 seconds and up to a second of jitter, until the waits add up to three minutes.
	maxRetries   = 3
	retryDelay   = 3 * time.Second
	maxRetryWait = 180 * time.Second
	// maxRedirects is how many redirects one request follows.
	maxRedirects = 5
	// maxBody bounds what one answer may hold; a page of 999 directory objects is far smaller.
	maxBody = 64 << 20
)

// nationalCloud pairs an Entra sign-in host with the Graph hosts and Azure portal of the same cloud, and the audience a federated credential there expects.
type nationalCloud struct {
	authorities []string
	graphs      []string
	portal      string
	audience    string
}

// clouds are Microsoft's public cloud and its national clouds. The hosts are fixed so a client secret is only ever sent to an Entra sign-in host and a token only to Graph.
var clouds = []nationalCloud{
	{authorities: []string{"login.microsoftonline.com"}, graphs: []string{"graph.microsoft.com"}, portal: "portal.azure.com", audience: "api://AzureADTokenExchange"},
	{authorities: []string{"login.microsoftonline.us"}, graphs: []string{"graph.microsoft.us", "dod-graph.microsoft.us"}, portal: "portal.azure.us", audience: "api://AzureADTokenExchangeUSGov"},
	{authorities: []string{"login.chinacloudapi.cn", "login.partner.microsoftonline.cn"}, graphs: []string{"microsoftgraph.chinacloudapi.cn"}, portal: "portal.azure.cn", audience: "api://AzureADTokenExchangeChina"},
}

// cloudOf finds the cloud an authority host and a Graph host belong to, refusing any other host and a pair from two clouds.
func cloudOf(authority, graph string) (*nationalCloud, error) {
	for i := range clouds {
		c := &clouds[i]
		if !contains(c.authorities, authority) {
			continue
		}
		if !contains(c.graphs, graph) {
			return nil, fmt.Errorf("graph_host %q is not a Microsoft Graph host of the same cloud as %s", graph, authority)
		}
		return c, nil
	}
	return nil, fmt.Errorf("authority_host %q is not an Entra ID sign-in host", authority)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// apiError is an answer Graph or Entra ID gave with an error status, carrying the service's code and message and nothing from the request.
type apiError struct {
	op      string
	status  int
	code    string
	message string
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("%s: Microsoft Graph answered %d", e.op, e.status)
	if e.code != "" {
		msg += " " + e.code
	}
	if e.message != "" {
		msg += ": " + e.message
	}
	return msg
}

// statusOf returns the HTTP status of a Graph error, or 0 for any other error.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.status
	}
	return 0
}

// statusError is an error status from Graph, with the code and message of its OData error body when it has one.
type statusError struct {
	status        int
	code, message string
}

func (e *statusError) Error() string { return fmt.Sprintf("Microsoft Graph answered %d", e.status) }

// wrap turns a failed request into an apiError with the operation named, so every failure says which read failed and how.
func wrap(op string, err error) error {
	if err == nil {
		return nil
	}
	var ge *statusError
	if errors.As(err, &ge) {
		return &apiError{op: op, status: ge.status, code: oneLine(ge.code), message: capText(oneLine(ge.message), 300)}
	}
	var authErr *azidentity.AuthenticationFailedError
	if errors.As(err, &authErr) {
		status := 0
		if authErr.RawResponse != nil {
			status = authErr.RawResponse.StatusCode
		}
		// The error's text can echo the request, so only the status is kept.
		return &apiError{op: op + ": signing in to Entra ID", status: status, code: "sign-in failed"}
	}
	return fmt.Errorf("%s: %w", op, err)
}

// credential builds the Entra ID credential for the config's sign-in method. None contacts Entra ID until the first token request.
func credential(ctx context.Context, config *Config, transport *http.Client) (azcore.TokenCredential, error) {
	opts := azcore.ClientOptions{
		Cloud:     cloud.Configuration{ActiveDirectoryAuthorityHost: "https://" + config.AuthorityHost + "/"},
		Transport: transport,
	}
	switch config.signIn() {
	case signInSecret:
		cred, err := azidentity.NewClientSecretCredential(config.TenantID, config.ClientID, config.ClientSecret, &azidentity.ClientSecretCredentialOptions{ClientOptions: opts})
		if err != nil {
			return nil, fmt.Errorf("creating the client secret credential: %w", err)
		}
		return cred, nil
	case signInCertificate:
		certs, key, err := azidentity.ParseCertificates([]byte(config.ClientCertificate), nil)
		if err != nil {
			return nil, fmt.Errorf("client_certificate: %w", err)
		}
		cred, err := azidentity.NewClientCertificateCredential(config.TenantID, config.ClientID, certs, key, &azidentity.ClientCertificateCredentialOptions{ClientOptions: opts})
		if err != nil {
			return nil, fmt.Errorf("creating the certificate credential: %w", err)
		}
		return cred, nil
	}
	file, ok := pluginsdk.IdentityTokenFile(ctx)
	if !ok {
		return nil, pluginsdk.ErrNoIdentityToken
	}
	// Entra's SDK reads the token file again at every token request, so a long run follows the host's refreshes.
	cred, err := azidentity.NewWorkloadIdentityCredential(&azidentity.WorkloadIdentityCredentialOptions{
		ClientOptions: opts,
		TenantID:      config.TenantID,
		ClientID:      config.ClientID,
		TokenFilePath: file,
	})
	if err != nil {
		return nil, fmt.Errorf("creating the federated credential: %w", err)
	}
	return cred, nil
}

// graphClient calls Microsoft Graph's REST API, signed in through azidentity. Every request asks Graph for only the properties the plugin reports with $select, and the plugin decodes only those it catalogues.
type graphClient struct {
	http      *http.Client
	cred      azcore.TokenCredential
	host      string
	root      string
	userAgent string
}

// newGraph builds a Graph client for one operation. The userAgent names the plugin, and for tools the task run, in the User-Agent Entra records with each change.
func newGraph(ctx context.Context, config *Config, s *Source, userAgent string) (*graphClient, error) {
	hc := pluginsdk.HTTPClient(ctx)
	if s != nil && s.transport != nil {
		hc.Transport = s.transport
	}
	hc.Timeout = requestTimeout
	cred, err := credential(ctx, config, hc)
	if err != nil {
		return nil, err
	}
	client := &http.Client{
		Transport: hc.Transport,
		Timeout:   requestTimeout,
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
	return &graphClient{http: client, cred: cred, host: config.GraphHost, root: "https://" + config.GraphHost + "/v1.0", userAgent: userAgent}, nil
}

// odata is the query of a Graph read.
type odata struct {
	count  bool
	filter string
	sel    []string
	top    int
}

// encode writes the query as the Graph SDK did: parameters in name order, values percent-encoded but for RFC 3986's unreserved characters, $select's properties joined by commas.
func (q odata) encode() string {
	var parts []string
	if q.count {
		parts = append(parts, "$count=true")
	}
	if q.filter != "" {
		parts = append(parts, "$filter="+escape(q.filter))
	}
	if len(q.sel) > 0 {
		props := make([]string, len(q.sel))
		for i, p := range q.sel {
			props[i] = escape(p)
		}
		parts = append(parts, "$select="+strings.Join(props, ","))
	}
	if q.top > 0 {
		parts = append(parts, "$top="+strconv.Itoa(q.top))
	}
	if len(parts) == 0 {
		return ""
	}
	return "?" + strings.Join(parts, "&")
}

// escape percent-encodes all but RFC 3986's unreserved characters, as the SDK's URI templates did for an ID in a path or a value in a query.
func escape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

// url is the address of a Graph path under v1.0 with its query.
func (g *graphClient) url(path string, q odata) string { return g.root + path + q.encode() }

// getJSON reads a URL into out. eventual asks Graph for an advanced query, which a cast such as /members/graph.group and a $filter on members need.
func (g *graphClient) getJSON(ctx context.Context, url string, eventual bool, out any) error {
	body, err := g.send(ctx, http.MethodGet, url, nil, eventual)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("decoding Microsoft Graph's answer: %w", err)
	}
	return nil
}

// queryDecoder decodes the characters the SDK decoded in every query: $, ., - and ~.
var queryDecoder = strings.NewReplacer("%24", "$", "%2E", ".", "%2e", ".", "%2D", "-", "%2d", "-", "%7E", "~", "%7e", "~")

// reBearer and reClaims read the claims challenge of a continuous access evaluation answer.
var (
	reBearer = regexp.MustCompile(`(?i)^Bearer\s`)
	reClaims = regexp.MustCompile(`"([^"]*)"`)
)

// send makes one call and returns the body of a successful answer. A 401 carrying a claims challenge, which Entra sends when it revokes a token early, is tried once more with a token that meets it.
func (g *graphClient) send(ctx context.Context, method, url string, body []byte, eventual bool) ([]byte, error) {
	resp, data, err := g.attempt(ctx, method, url, body, eventual, "")
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		if claims := claimsChallenge(resp.Header.Get("WWW-Authenticate")); claims != "" {
			if resp, data, err = g.attempt(ctx, method, url, body, eventual, claims); err != nil {
				return nil, err
			}
		}
	}
	if resp.StatusCode >= 400 {
		ge := &statusError{status: resp.StatusCode}
		var od struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &od) == nil {
			ge.code, ge.message = od.Error.Code, od.Error.Message
		}
		return nil, ge
	}
	return data, nil
}

func claimsChallenge(header string) string {
	if !reBearer.MatchString(header) {
		return ""
	}
	for _, p := range strings.Split(reBearer.ReplaceAllString(header, ""), ",") {
		if strings.HasPrefix(strings.TrimSpace(p), "claims") {
			if m := reClaims.FindStringSubmatch(p); m != nil {
				return m[1]
			}
			return ""
		}
	}
	return ""
}

// attempt makes a call, retrying a throttled or unavailable answer, within requestTimeout. claims is a base64 claims challenge the token must meet, or "".
func (g *graphClient) attempt(ctx context.Context, method, url string, body []byte, eventual bool, claims string) (*http.Response, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return nil, nil, err
	}
	// A next link can encode the $ of $skiptoken and $select, which the SDK sent decoded, as Graph's own links do.
	req.URL.RawQuery = queryDecoder.Replace(req.URL.RawQuery)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", g.userAgent)
	req.Header.Set("client-request-id", requestID())
	if eventual {
		req.Header.Set("ConsistencyLevel", "eventual")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// The token goes only to the Graph host, over https.
	if req.URL.Scheme == "https" && strings.EqualFold(req.URL.Host, g.host) {
		opts := policy.TokenRequestOptions{Scopes: []string{"https://" + g.host + "/.default"}, EnableCAE: true}
		if claims != "" {
			decoded, err := base64.StdEncoding.DecodeString(claims)
			if err != nil {
				return nil, nil, fmt.Errorf("decoding Entra ID's claims challenge: %w", err)
			}
			opts.Claims = string(decoded)
		}
		tok, err := g.cred.GetToken(ctx, opts)
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("Authorization", "Bearer "+tok.Token)
	}
	var waited time.Duration
	for retry := 0; ; retry++ {
		if body != nil {
			req.Body = io.NopCloser(bytes.NewReader(body))
			req.ContentLength = int64(len(body))
		}
		resp, err := g.http.Do(req)
		if err != nil {
			return nil, nil, err
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
		_ = resp.Body.Close()
		if err != nil {
			return nil, nil, err
		}
		if !retriable(resp.StatusCode) || retry >= maxRetries || waited >= maxRetryWait {
			return resp, data, nil
		}
		delay := retryAfter(resp.Header.Get("Retry-After"), retry+1)
		waited += delay
		req.Header.Set("Retry-Attempt", strconv.Itoa(retry+1))
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, nil, ctx.Err()
		case <-t.C:
		}
	}
}

// retriable is a throttled, unavailable or timed-out answer, which Graph asks clients to try again.
func retriable(status int) bool {
	return status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
}

// retryAfter is the wait before retry n: the Retry-After Graph sent, in seconds or as a date, or else an exponential backoff with jitter.
func retryAfter(header string, n int) time.Duration {
	if header != "" {
		if secs, err := strconv.ParseFloat(header, 64); err == nil {
			return time.Duration(secs) * time.Second
		}
		if t, err := time.Parse(time.RFC1123, header); err == nil {
			return time.Until(t)
		}
	}
	jitter, _ := rand.Int(rand.Reader, big.NewInt(1000))
	return retryDelay<<(n-1) + time.Duration(jitter.Int64())*time.Millisecond
}

// requestID is a random UUID for the client-request-id header, which Microsoft support asks for when tracing a call.
func requestID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// collection is one page of a Graph list.
type collection[T any] struct {
	Value    []T    `json:"value"`
	NextLink string `json:"@odata.nextLink"`
}

// listAll reads every page of a list from path with query q, following Graph's @odata.nextLink, which must stay on the Graph host.
func listAll[T any](ctx context.Context, g *graphClient, op, path string, q odata, eventual bool) ([]T, error) {
	return listUpTo[T](ctx, g, op, path, q, eventual, 0)
}

// listUpTo is listAll that stops once it holds more than limit items; 0 reads everything.
func listUpTo[T any](ctx context.Context, g *graphClient, op, path string, q odata, eventual bool, limit int) ([]T, error) {
	var out []T
	seen := map[string]bool{}
	link := g.url(path, q)
	for range maxPages {
		var page collection[T]
		if err := g.getJSON(ctx, link, eventual, &page); err != nil {
			return nil, wrap(op, err)
		}
		out = append(out, page.Value...)
		if limit > 0 && len(out) > limit {
			return out, nil
		}
		link = page.NextLink
		if link == "" {
			return out, nil
		}
		if !strings.HasPrefix(link, g.root+"/") {
			return nil, fmt.Errorf("%s: Graph sent a next link outside %s", op, g.root)
		}
		if seen[link] {
			return nil, fmt.Errorf("%s: Graph sent the same next link twice", op)
		}
		seen[link] = true
	}
	return nil, fmt.Errorf("%s: more than %d pages", op, maxPages)
}

func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// oneLine drops control characters and folds whitespace, so text from the directory cannot forge log lines or break a list.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}
