package pulsar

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
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

// maxResponseBytes caps one response body, so a misbehaving server cannot exhaust the plugin's memory.
const maxResponseBytes = 32 << 20

// apiError is a non-2xx answer from the admin API, kept typed so callers can tell a missing object from a broken cluster.
type apiError struct {
	Status int
	Reason string
}

func (e *apiError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("Pulsar admin API error (status %d): %s", e.Status, e.Reason)
	}
	return fmt.Sprintf("Pulsar admin API error (status %d)", e.Status)
}

func isStatus(err error, status int) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Status == status
}

func isNotFound(err error) bool { return isStatus(err, http.StatusNotFound) }

// client talks to one cluster's admin REST API.
type client struct {
	base       string
	httpClient *http.Client
	// bearer returns the token for each request, or "" when the cluster needs none.
	bearer    func() (string, error)
	userAgent string
}

// newClient signs in the way the config says. origin, when set, is the task run a tool acts for, and goes into the User-Agent of every request so the broker's request log ties each call to it.
func newClient(ctx context.Context, httpClient *http.Client, config *Config, origin string) *client {
	c := &client{
		base:       strings.TrimRight(config.AdminURL, "/"),
		httpClient: httpClient,
		bearer:     func() (string, error) { return "", nil },
		userAgent:  "marmot-plugin-pulsar",
	}
	if origin != "" {
		// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
		c.userAgent = fmt.Sprintf("marmot-plugin-pulsar (origin %s)", origin)
	}
	switch {
	case config.Token != "":
		token := config.Token
		c.bearer = func() (string, error) { return token, nil }
	case config.OAuth2IssuerURL != "":
		tokens := oauth2.ReuseTokenSource(nil, &issuerTokenSource{ctx: ctx, httpClient: httpClient, config: config})
		c.bearer = func() (string, error) {
			token, err := tokens.Token()
			if err != nil {
				return "", fmt.Errorf("signing in with OAuth2 client credentials: %w", err)
			}
			return token.AccessToken, nil
		}
	}
	return c
}

// issuerTokenSource finds the token endpoint in the issuer's OpenID configuration on first use, as Pulsar's own clients do, then runs the client credentials grant with the audience the cluster expects.
type issuerTokenSource struct {
	ctx        context.Context
	httpClient *http.Client
	config     *Config
	inner      oauth2.TokenSource
}

func (s *issuerTokenSource) Token() (*oauth2.Token, error) {
	if s.inner == nil {
		tokenURL, err := discoverTokenURL(s.ctx, s.httpClient, s.config.OAuth2IssuerURL)
		if err != nil {
			return nil, err
		}
		cc := clientcredentials.Config{
			ClientID:     s.config.OAuth2ClientID,
			ClientSecret: s.config.OAuth2ClientSecret,
			TokenURL:     tokenURL,
			AuthStyle:    oauth2.AuthStyleInParams,
		}
		if s.config.OAuth2Scope != "" {
			cc.Scopes = strings.Fields(s.config.OAuth2Scope)
		}
		if s.config.OAuth2Audience != "" {
			cc.EndpointParams = url.Values{"audience": {s.config.OAuth2Audience}}
		}
		s.inner = cc.TokenSource(context.WithValue(s.ctx, oauth2.HTTPClient, s.httpClient))
	}
	return s.inner.Token()
}

// discoverTokenURL reads token_endpoint from the issuer's /.well-known/openid-configuration.
func discoverTokenURL(ctx context.Context, httpClient *http.Client, issuer string) (string, error) {
	wellKnown := strings.TrimRight(issuer, "/") + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, wellKnown, nil)
	if err != nil {
		return "", fmt.Errorf("building the OpenID configuration request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("reading the OAuth2 issuer's OpenID configuration: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("reading the OAuth2 issuer's OpenID configuration: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the OAuth2 issuer answered %d for its OpenID configuration", resp.StatusCode)
	}
	var doc struct {
		TokenEndpoint string `json:"token_endpoint"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || doc.TokenEndpoint == "" {
		return "", errors.New("the OAuth2 issuer's OpenID configuration names no token_endpoint")
	}
	return doc.TokenEndpoint, nil
}

// get sends a GET and decodes the JSON answer into out.
func (c *client) get(ctx context.Context, path string, out any) error {
	return c.do(ctx, http.MethodGet, path, nil, out)
}

// post sends a POST with an optional JSON body.
func (c *client) post(ctx context.Context, path string, body any) error {
	return c.do(ctx, http.MethodPost, path, body, nil)
}

// del sends a DELETE.
func (c *client) del(ctx context.Context, path string) error {
	return c.do(ctx, http.MethodDelete, path, nil, nil)
}

func (c *client) do(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encoding request: %w", err)
		}
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return fmt.Errorf("creating request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	token, err := c.bearer()
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("calling %s: %w", req.URL.Path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("reading the answer to %s: %w", req.URL.Path, err)
	}
	if len(respBody) > maxResponseBytes {
		return fmt.Errorf("the answer to %s is larger than %d bytes", req.URL.Path, maxResponseBytes)
	}
	if resp.StatusCode >= 400 {
		ae := &apiError{Status: resp.StatusCode}
		var reason struct {
			Reason string `json:"reason"`
		}
		if json.Unmarshal(respBody, &reason) == nil {
			ae.Reason = reason.Reason
		}
		if len(ae.Reason) > 512 {
			ae.Reason = ae.Reason[:512]
		}
		return ae
	}
	if out == nil || len(bytes.TrimSpace(respBody)) == 0 {
		return nil
	}
	if err := json.Unmarshal(respBody, out); err != nil {
		return fmt.Errorf("parsing the answer to %s: %w", req.URL.Path, err)
	}
	return nil
}

// seg escapes one path segment.
func seg(s string) string { return url.PathEscape(s) }

// API objects. Only the fields the plugin reads are declared.

type tenantInfo struct {
	AdminRoles      []string `json:"adminRoles"`
	AllowedClusters []string `json:"allowedClusters"`
}

type retentionPolicies struct {
	RetentionTimeInMinutes int   `json:"retentionTimeInMinutes"`
	RetentionSizeInMB      int64 `json:"retentionSizeInMB"`
}

type backlogQuota struct {
	LimitSize int64  `json:"limitSize"`
	LimitTime int64  `json:"limitTime"`
	Policy    string `json:"policy"`
}

type namespacePolicies struct {
	ReplicationClusters         []string                `json:"replication_clusters"`
	BacklogQuotaMap             map[string]backlogQuota `json:"backlog_quota_map"`
	MessageTTLInSeconds         *int                    `json:"message_ttl_in_seconds"`
	RetentionPolicies           *retentionPolicies      `json:"retention_policies"`
	DeduplicationEnabled        *bool                   `json:"deduplicationEnabled"`
	EncryptionRequired          bool                    `json:"encryption_required"`
	SchemaCompatibilityStrategy string                  `json:"schema_compatibility_strategy"`
	SchemaValidationEnforced    bool                    `json:"schema_validation_enforced"`
	IsAllowAutoUpdateSchema     *bool                   `json:"is_allow_auto_update_schema"`
}

type partitionedMetadata struct {
	Partitions int `json:"partitions"`
}

type schemaInfo struct {
	Version    int64             `json:"version"`
	Type       string            `json:"type"`
	Data       string            `json:"data"`
	Properties map[string]string `json:"properties"`
}

type consumerSpec struct {
	RegexPattern bool `json:"regexPattern"`
}

// functionConfig is what /admin/v3/functions/{tenant}/{namespace}/{name} returns. The secrets map is never read.
type functionConfig struct {
	Tenant               string                  `json:"tenant"`
	Namespace            string                  `json:"namespace"`
	Name                 string                  `json:"name"`
	ClassName            string                  `json:"className"`
	Inputs               []string                `json:"inputs"`
	TopicsPattern        string                  `json:"topicsPattern"`
	InputSpecs           map[string]consumerSpec `json:"inputSpecs"`
	Output               string                  `json:"output"`
	LogTopic             string                  `json:"logTopic"`
	Runtime              string                  `json:"runtime"`
	Parallelism          int                     `json:"parallelism"`
	ProcessingGuarantees string                  `json:"processingGuarantees"`
	SubName              string                  `json:"subName"`
	Jar                  string                  `json:"jar"`
	Py                   string                  `json:"py"`
	Go                   string                  `json:"go"`
	UserConfig           map[string]any          `json:"userConfig"`
}

// sourceConfig is what /admin/v3/sources/{tenant}/{namespace}/{name} returns. The secrets map is never read.
type sourceConfig struct {
	Tenant               string         `json:"tenant"`
	Namespace            string         `json:"namespace"`
	Name                 string         `json:"name"`
	ClassName            string         `json:"className"`
	TopicName            string         `json:"topicName"`
	Archive              string         `json:"archive"`
	Parallelism          int            `json:"parallelism"`
	ProcessingGuarantees string         `json:"processingGuarantees"`
	Configs              map[string]any `json:"configs"`
}

// sinkConfig is what /admin/v3/sinks/{tenant}/{namespace}/{name} returns. The secrets map is never read.
type sinkConfig struct {
	Tenant               string                  `json:"tenant"`
	Namespace            string                  `json:"namespace"`
	Name                 string                  `json:"name"`
	ClassName            string                  `json:"className"`
	Inputs               []string                `json:"inputs"`
	TopicsPattern        string                  `json:"topicsPattern"`
	InputSpecs           map[string]consumerSpec `json:"inputSpecs"`
	SourceSubscription   string                  `json:"sourceSubscriptionName"`
	Archive              string                  `json:"archive"`
	Parallelism          int                     `json:"parallelism"`
	ProcessingGuarantees string                  `json:"processingGuarantees"`
	Configs              map[string]any          `json:"configs"`
}

type exceptionInfo struct {
	ExceptionString string `json:"exceptionString"`
	TimestampMs     int64  `json:"timestampMs"`
}

type instanceStatus struct {
	Running                bool            `json:"running"`
	Error                  string          `json:"error"`
	NumRestarts            int64           `json:"numRestarts"`
	LatestUserExceptions   []exceptionInfo `json:"latestUserExceptions"`
	LatestSystemExceptions []exceptionInfo `json:"latestSystemExceptions"`
}

type componentInstance struct {
	InstanceID int            `json:"instanceId"`
	Status     instanceStatus `json:"status"`
}

// componentStatus is the status of a function, source or sink: Pulsar answers the same shape for all three.
type componentStatus struct {
	NumInstances int                 `json:"numInstances"`
	NumRunning   int                 `json:"numRunning"`
	Instances    []componentInstance `json:"instances"`
}

type subscriptionStats struct {
	MsgBacklog                     int64   `json:"msgBacklog"`
	BacklogSize                    int64   `json:"backlogSize"`
	MsgRateOut                     float64 `json:"msgRateOut"`
	MsgRateRedeliver               float64 `json:"msgRateRedeliver"`
	MsgRateExpired                 float64 `json:"msgRateExpired"`
	UnackedMessages                int64   `json:"unackedMessages"`
	Type                           string  `json:"type"`
	IsDurable                      bool    `json:"isDurable"`
	OldestBacklogMessageAgeSeconds int64   `json:"oldestBacklogMessageAgeSeconds"`
	LastAckedTimestamp             int64   `json:"lastAckedTimestamp"`
	LastConsumedTimestamp          int64   `json:"lastConsumedTimestamp"`
	BlockedOnUnackedMsgs           bool    `json:"blockedSubscriptionOnUnackedMsgs"`
	Consumers                      []any   `json:"consumers"`
}

type topicStats struct {
	MsgRateIn         float64                      `json:"msgRateIn"`
	MsgRateOut        float64                      `json:"msgRateOut"`
	MsgThroughputIn   float64                      `json:"msgThroughputIn"`
	MsgThroughputOut  float64                      `json:"msgThroughputOut"`
	StorageSize       int64                        `json:"storageSize"`
	BacklogSize       int64                        `json:"backlogSize"`
	AverageMsgSize    float64                      `json:"averageMsgSize"`
	Publishers        []any                        `json:"publishers"`
	Subscriptions     map[string]subscriptionStats `json:"subscriptions"`
	DeduplicationStat string                       `json:"deduplicationStatus"`
}

// Calls.

func (c *client) listTenants(ctx context.Context) ([]string, error) {
	var out []string
	return out, c.get(ctx, "/admin/v2/tenants", &out)
}

func (c *client) getTenant(ctx context.Context, tenant string) (*tenantInfo, error) {
	var out tenantInfo
	return &out, c.get(ctx, "/admin/v2/tenants/"+seg(tenant), &out)
}

// listNamespaces returns the tenant's namespaces as "tenant/namespace".
func (c *client) listNamespaces(ctx context.Context, tenant string) ([]string, error) {
	var out []string
	return out, c.get(ctx, "/admin/v2/namespaces/"+seg(tenant), &out)
}

func nsPath(ns namespaceName) string { return seg(ns.Tenant) + "/" + seg(ns.Namespace) }

func (c *client) getPolicies(ctx context.Context, ns namespaceName) (*namespacePolicies, error) {
	var out namespacePolicies
	return &out, c.get(ctx, "/admin/v2/namespaces/"+nsPath(ns), &out)
}

// listTopics returns the full names of a namespace's non-partitioned topics and partitions of the given persistence.
func (c *client) listTopics(ctx context.Context, persistence string, ns namespaceName) ([]string, error) {
	var out []string
	return out, c.get(ctx, "/admin/v2/"+persistence+"/"+nsPath(ns), &out)
}

// listPartitionedTopics returns the full names of a namespace's partitioned topics of the given persistence.
func (c *client) listPartitionedTopics(ctx context.Context, persistence string, ns namespaceName) ([]string, error) {
	var out []string
	return out, c.get(ctx, "/admin/v2/"+persistence+"/"+nsPath(ns)+"/partitioned", &out)
}

func topicPath(t topicName) string {
	return t.Persistence + "/" + seg(t.Tenant) + "/" + seg(t.Namespace) + "/" + seg(t.Local)
}

func (c *client) getPartitions(ctx context.Context, t topicName) (int, error) {
	var out partitionedMetadata
	if err := c.get(ctx, "/admin/v2/"+topicPath(t)+"/partitions", &out); err != nil {
		return 0, err
	}
	return out.Partitions, nil
}

func (c *client) listSubscriptions(ctx context.Context, t topicName) ([]string, error) {
	var out []string
	return out, c.get(ctx, "/admin/v2/"+topicPath(t)+"/subscriptions", &out)
}

// getSchema returns a topic's latest schema, or nil when it has none.
func (c *client) getSchema(ctx context.Context, t topicName) (*schemaInfo, error) {
	var out schemaInfo
	err := c.get(ctx, "/admin/v2/schemas/"+seg(t.Tenant)+"/"+seg(t.Namespace)+"/"+seg(t.Local)+"/schema", &out)
	if isNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// stats returns a topic's stats, aggregated over its partitions for a partitioned topic.
func (c *client) stats(ctx context.Context, t topicName, partitioned bool) (*topicStats, error) {
	var out topicStats
	path := "/admin/v2/" + topicPath(t) + "/stats"
	if partitioned {
		path = "/admin/v2/" + topicPath(t) + "/partitioned-stats?perPartition=false"
	}
	return &out, c.get(ctx, path, &out)
}

func (c *client) skipMessages(ctx context.Context, t topicName, subscription string, count int64) error {
	return c.post(ctx, "/admin/v2/"+topicPath(t)+"/subscription/"+seg(subscription)+"/skip/"+strconv.FormatInt(count, 10), nil)
}

func (c *client) resetCursor(ctx context.Context, t topicName, subscription string, timestamp int64) error {
	return c.post(ctx, "/admin/v2/"+topicPath(t)+"/subscription/"+seg(subscription)+"/resetcursor/"+strconv.FormatInt(timestamp, 10), nil)
}

// Component kinds, as the admin API spells them in /admin/v3/<kind>s.
const (
	componentFunction = "function"
	componentSource   = "source"
	componentSink     = "sink"
)

func componentPath(kind string, ns namespaceName, name string) string {
	return "/admin/v3/" + kind + "s/" + nsPath(ns) + "/" + seg(name)
}

func (c *client) listComponents(ctx context.Context, kind string, ns namespaceName) ([]string, error) {
	var out []string
	return out, c.get(ctx, "/admin/v3/"+kind+"s/"+nsPath(ns), &out)
}

func (c *client) getFunction(ctx context.Context, ns namespaceName, name string) (*functionConfig, error) {
	var out functionConfig
	return &out, c.get(ctx, componentPath(componentFunction, ns, name), &out)
}

func (c *client) getSource(ctx context.Context, ns namespaceName, name string) (*sourceConfig, error) {
	var out sourceConfig
	return &out, c.get(ctx, componentPath(componentSource, ns, name), &out)
}

func (c *client) getSink(ctx context.Context, ns namespaceName, name string) (*sinkConfig, error) {
	var out sinkConfig
	return &out, c.get(ctx, componentPath(componentSink, ns, name), &out)
}

func (c *client) componentStatus(ctx context.Context, kind string, ns namespaceName, name string) (*componentStatus, error) {
	var out componentStatus
	return &out, c.get(ctx, componentPath(kind, ns, name)+"/status", &out)
}

// componentAction starts, stops or restarts every instance of a function, source or sink.
func (c *client) componentAction(ctx context.Context, kind string, ns namespaceName, name, action string) error {
	return c.post(ctx, componentPath(kind, ns, name)+"/"+action, nil)
}

// getRetention returns a namespace's own retention, or nil when it inherits the broker's.
func (c *client) getRetention(ctx context.Context, ns namespaceName) (*retentionPolicies, error) {
	var out *retentionPolicies
	return out, c.get(ctx, "/admin/v2/namespaces/"+nsPath(ns)+"/retention", &out)
}

func (c *client) setRetention(ctx context.Context, ns namespaceName, r retentionPolicies) error {
	return c.post(ctx, "/admin/v2/namespaces/"+nsPath(ns)+"/retention", r)
}

func (c *client) removeRetention(ctx context.Context, ns namespaceName) error {
	return c.del(ctx, "/admin/v2/namespaces/"+nsPath(ns)+"/retention")
}

// getTTL returns a namespace's own message TTL in seconds, or nil when it inherits the broker's.
func (c *client) getTTL(ctx context.Context, ns namespaceName) (*int, error) {
	var out *int
	return out, c.get(ctx, "/admin/v2/namespaces/"+nsPath(ns)+"/messageTTL", &out)
}

func (c *client) setTTL(ctx context.Context, ns namespaceName, seconds int) error {
	return c.post(ctx, "/admin/v2/namespaces/"+nsPath(ns)+"/messageTTL", seconds)
}

func (c *client) removeTTL(ctx context.Context, ns namespaceName) error {
	return c.del(ctx, "/admin/v2/namespaces/"+nsPath(ns)+"/messageTTL")
}

// httpTimeout bounds one admin call.
const httpTimeout = 60 * time.Second

func httpClientFor(ctx context.Context, override *http.Client) *http.Client {
	hc := pluginsdk.HTTPClient(ctx)
	if override != nil {
		copied := *override
		hc = &copied
	}
	hc.Timeout = httpTimeout
	return hc
}
