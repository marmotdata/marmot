package entraid

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	abstractions "github.com/microsoft/kiota-abstractions-go"
	kiotaauth "github.com/microsoft/kiota-authentication-azure-go"
	khttp "github.com/microsoft/kiota-http-go"
	msgraph "github.com/microsoftgraph/msgraph-sdk-go"
	msgraphcore "github.com/microsoftgraph/msgraph-sdk-go-core"
	"github.com/microsoftgraph/msgraph-sdk-go/models/odataerrors"
)

const (
	// pageSize is what every list asks for; 999 is the most Graph sends on one page of directory objects.
	pageSize = 999
	// maxPages bounds one list, so a server that keeps sending a next link cannot keep a run going for ever.
	maxPages = 2000
	// requestTimeout bounds one request.
	requestTimeout = 2 * time.Minute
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

// wrap turns what the SDK returned into an apiError with the operation named, so every failure says which read failed and how.
func wrap(op string, err error) error {
	if err == nil {
		return nil
	}
	var od *odataerrors.ODataError
	if errors.As(err, &od) && od.GetStatusCode() != 0 {
		e := &apiError{op: op, status: od.GetStatusCode()}
		if main := od.GetErrorEscaped(); main != nil {
			e.code = oneLine(str(main.GetCode()))
			e.message = capText(oneLine(str(main.GetMessage())), 300)
		}
		return e
	}
	var api *abstractions.ApiError
	if errors.As(err, &api) && api.ResponseStatusCode != 0 {
		return &apiError{op: op, status: api.ResponseStatusCode}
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

// graphClient wraps Microsoft's official Graph SDK, signed in through azidentity. Every request asks Graph for only the properties the plugin reports with $select, and the plugin copies out only those it catalogues.
type graphClient struct {
	sdk *msgraph.GraphServiceClient
}

// userAgentHandler names the plugin, and for tools the task run, in the User-Agent Entra records with each change.
type userAgentHandler struct{ value string }

func (h userAgentHandler) Intercept(pipeline khttp.Pipeline, index int, req *http.Request) (*http.Response, error) {
	req.Header.Set("User-Agent", h.value)
	return pipeline.Next(req, index)
}

// newGraph builds a Graph client for one operation.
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
	auth, err := kiotaauth.NewAzureIdentityAuthenticationProviderWithScopesAndValidHosts(cred, []string{"https://" + config.GraphHost + "/.default"}, []string{config.GraphHost})
	if err != nil {
		return nil, fmt.Errorf("configuring Graph sign-in: %w", err)
	}
	options := msgraph.GetDefaultClientOptions()
	middleware := append(msgraphcore.GetDefaultMiddlewaresWithOptions(&options), userAgentHandler{value: userAgent})
	client := &http.Client{
		Transport: khttp.NewCustomTransportWithParentTransport(hc.Transport, middleware...),
		Timeout:   requestTimeout,
	}
	adapter, err := msgraph.NewGraphRequestAdapterWithParseNodeFactoryAndSerializationWriterFactoryAndHttpClient(auth, nil, nil, client)
	if err != nil {
		return nil, fmt.Errorf("configuring the Graph client: %w", err)
	}
	adapter.SetBaseUrl("https://" + config.GraphHost + "/v1.0")
	return &graphClient{sdk: msgraph.NewGraphServiceClient(adapter)}, nil
}

// eventual asks Graph for an advanced query, which a cast such as /members/graph.group and a $filter on members need.
func eventual() *abstractions.RequestHeaders {
	h := abstractions.NewRequestHeaders()
	h.Add("ConsistencyLevel", "eventual")
	return h
}

// page is what every generated collection response offers.
type page[T any] interface {
	GetValue() []T
	GetOdataNextLink() *string
}

// listAll reads every page of a list: first reads the first page, next follows Graph's @odata.nextLink, which must stay on the Graph host.
func listAll[T any, P page[T]](op, graphBase string, first func() (P, error), next func(link string) (P, error)) ([]T, error) {
	return listUpTo[T, P](op, graphBase, 0, first, next)
}

// listUpTo is listAll that stops once it holds more than limit items; 0 reads everything.
func listUpTo[T any, P page[T]](op, graphBase string, limit int, first func() (P, error), next func(link string) (P, error)) ([]T, error) {
	var out []T
	seen := map[string]bool{}
	resp, err := first()
	for range maxPages {
		if err != nil {
			return nil, wrap(op, err)
		}
		out = append(out, resp.GetValue()...)
		if limit > 0 && len(out) > limit {
			return out, nil
		}
		link := str(resp.GetOdataNextLink())
		if link == "" {
			return out, nil
		}
		if !strings.HasPrefix(link, graphBase+"/") {
			return nil, fmt.Errorf("%s: Graph sent a next link outside %s", op, graphBase)
		}
		if seen[link] {
			return nil, fmt.Errorf("%s: Graph sent the same next link twice", op)
		}
		seen[link] = true
		resp, err = next(link)
	}
	return nil, fmt.Errorf("%s: more than %d pages", op, maxPages)
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func boolOf(p *bool) bool {
	return p != nil && *p
}

func ptr[T any](v T) *T { return &v }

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
