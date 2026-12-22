package rabbitmq

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// maxResponseBytes bounds any one response body; a broker with very many bindings returns them in one list.
	maxResponseBytes = 64 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	userAgent        = "marmot-plugin-rabbitmq"
	// accept asks for JSON and takes anything else, because the calls that answer without a body, such as purging a queue, are refused with 406 when JSON is all the request accepts.
	accept = "application/json, */*;q=0.1"
)

// apiError is a failed management API call. Its message is the broker's own reason, never the request, so the credentials cannot end up in it.
type apiError struct {
	Status int
	Path   string
	Reason string
}

func (e *apiError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("RabbitMQ management API: %d on %s: %s", e.Status, e.Path, e.Reason)
	}
	return fmt.Sprintf("RabbitMQ management API: %d on %s", e.Status, e.Path)
}

func isNotFound(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

// client calls the RabbitMQ management HTTP API.
type client struct {
	baseURL  string
	username string
	password string
	token    string
	http     *http.Client
}

func newClient(httpClient *http.Client, config *Config) *client {
	httpClient.Timeout = requestTimeout
	// A redirect would carry the credentials to wherever it points.
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if config.TLSSkipVerify {
		if t, ok := httpClient.Transport.(*http.Transport); ok {
			t = t.Clone()
			if t.TLSClientConfig == nil {
				t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
			}
			t.TLSClientConfig.InsecureSkipVerify = true //nolint:gosec // G402: the user turned verification off for a broker with a private certificate
			httpClient.Transport = t
		}
	}
	return &client{
		baseURL:  apiRoot(config.URL),
		username: config.Username,
		password: config.Password,
		token:    config.Token,
		http:     httpClient,
	}
}

// apiRoot is the management API root for a configured URL, which may be given with or without its /api suffix.
func apiRoot(raw string) string {
	root := strings.TrimRight(raw, "/")
	return strings.TrimSuffix(root, "/api") + "/api"
}

// escape makes one path segment of a name; RabbitMQ names may hold slashes, such as the default virtual host "/".
func escape(name string) string { return url.PathEscape(name) }

func (c *client) do(ctx context.Context, method, path string, body any) (*http.Response, []byte, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, nil, fmt.Errorf("encoding request: %w", err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return nil, nil, fmt.Errorf("building request for %s: %w", path, err)
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	} else {
		req.SetBasicAuth(c.username, c.password)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("calling %s: %w", path, redactURLError(err))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if len(data) > maxResponseBytes {
		return nil, nil, fmt.Errorf("the response to %s is over %d MiB", path, maxResponseBytes>>20)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp, nil, &apiError{Status: resp.StatusCode, Path: pathOnly(path), Reason: reason(data)}
	}
	return resp, data, nil
}

// redactURLError keeps the cause of a transport error without its URL, whose query is harmless but whose host is already in the config.
func redactURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func pathOnly(path string) string {
	if i := strings.IndexByte(path, '?'); i >= 0 {
		return path[:i]
	}
	return path
}

// reason is the broker's error reason, cut short and stripped of control characters.
func reason(data []byte) string {
	var e struct {
		Error  string `json:"error"`
		Reason any    `json:"reason"`
	}
	msg := strings.TrimSpace(string(data))
	if json.Unmarshal(data, &e) == nil && (e.Error != "" || e.Reason != nil) {
		msg = e.Error
		if r, ok := e.Reason.(string); ok && r != "" {
			msg = strings.TrimSpace(msg + " " + r)
		}
	}
	msg = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, msg)
	if len(msg) > maxErrorMessage {
		msg = msg[:maxErrorMessage]
	}
	return msg
}

func (c *client) get(ctx context.Context, path string, out any) error {
	_, data, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decoding %s: %w", pathOnly(path), err)
	}
	return nil
}

// page is one page of a paginated listing.
type page[T any] struct {
	Items     []T `json:"items"`
	Page      int `json:"page"`
	PageCount int `json:"page_count"`
}

// maxPages stops a broker that keeps reporting more pages from holding a run forever.
const maxPages = 10000

// list reads every page of a paginated listing such as /queues/<vhost>.
func list[T any](ctx context.Context, c *client, path string, query url.Values, pageSize int) ([]T, error) {
	var all []T
	for n := 1; n <= maxPages; n++ {
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		q.Set("page", strconv.Itoa(n))
		q.Set("page_size", strconv.Itoa(pageSize))
		var p page[T]
		if err := c.get(ctx, path+"?"+q.Encode(), &p); err != nil {
			return nil, err
		}
		all = append(all, p.Items...)
		if n >= p.PageCount || len(p.Items) == 0 {
			return all, nil
		}
	}
	return nil, fmt.Errorf("listing %s: more than %d pages", path, maxPages)
}

// vhost is one virtual host.
type vhost struct {
	Name                  string `json:"name"`
	Description           string `json:"description"`
	Tags                  any    `json:"tags"`
	DefaultQueueType      string `json:"default_queue_type"`
	Tracing               bool   `json:"tracing"`
	ProtectedFromDeletion *bool  `json:"protected_from_deletion"`
	Metadata              *struct {
		Description      string `json:"description"`
		Tags             any    `json:"tags"`
		DefaultQueueType string `json:"default_queue_type"`
	} `json:"metadata"`
}

type exchange struct {
	Name       string         `json:"name"`
	VHost      string         `json:"vhost"`
	Type       string         `json:"type"`
	Durable    bool           `json:"durable"`
	AutoDelete bool           `json:"auto_delete"`
	Internal   bool           `json:"internal"`
	Arguments  map[string]any `json:"arguments"`
	Policy     string         `json:"policy"`
}

type queue struct {
	Name       string         `json:"name"`
	VHost      string         `json:"vhost"`
	Type       string         `json:"type"`
	Durable    bool           `json:"durable"`
	AutoDelete bool           `json:"auto_delete"`
	Exclusive  bool           `json:"exclusive"`
	Internal   bool           `json:"internal"`
	Arguments  map[string]any `json:"arguments"`
	Policy     *string        `json:"policy"`
	// OperatorPolicy is set by an operator policy, which caps limits such as max-length on top of the user's policy.
	OperatorPolicy  *string        `json:"operator_policy"`
	EffectivePolicy map[string]any `json:"effective_policy_definition"`
}

type binding struct {
	Source          string         `json:"source"`
	VHost           string         `json:"vhost"`
	Destination     string         `json:"destination"`
	DestinationType string         `json:"destination_type"`
	RoutingKey      string         `json:"routing_key"`
	Arguments       map[string]any `json:"arguments"`
	PropertiesKey   string         `json:"properties_key"`
}

type policy struct {
	VHost      string         `json:"vhost"`
	Name       string         `json:"name"`
	Pattern    string         `json:"pattern"`
	ApplyTo    string         `json:"apply-to"`
	Definition map[string]any `json:"definition"`
	Priority   int            `json:"priority"`
}

// parameter is a runtime parameter, such as a shovel or a federation upstream.
type parameter struct {
	VHost     string          `json:"vhost"`
	Component string          `json:"component"`
	Name      string          `json:"name"`
	Value     json.RawMessage `json:"value"`
}

func (c *client) vhosts(ctx context.Context) ([]vhost, error) {
	var out []vhost
	return out, c.get(ctx, "/vhosts", &out)
}

func (c *client) exchanges(ctx context.Context, vh string, pageSize int) ([]exchange, error) {
	return list[exchange](ctx, c, "/exchanges/"+escape(vh), nil, pageSize)
}

// queues lists a virtual host's queues without their message statistics, which the catalog does not keep.
func (c *client) queues(ctx context.Context, vh string, pageSize int) ([]queue, error) {
	return list[queue](ctx, c, "/queues/"+escape(vh), url.Values{"disable_stats": {"true"}}, pageSize)
}

func (c *client) bindings(ctx context.Context, vh string) ([]binding, error) {
	var out []binding
	return out, c.get(ctx, "/bindings/"+escape(vh), &out)
}

func (c *client) policies(ctx context.Context, vh string) ([]policy, error) {
	var out []policy
	return out, c.get(ctx, "/policies/"+escape(vh), &out)
}

// parameters lists a component's runtime parameters in a virtual host. A broker that does not know the component, such as one behind a proxy that hides it, answers 404, which is read as none.
func (c *client) parameters(ctx context.Context, component, vh string) ([]parameter, error) {
	var out []parameter
	err := c.get(ctx, "/parameters/"+escape(component)+"/"+escape(vh), &out)
	if isNotFound(err) {
		return nil, nil
	}
	return out, err
}

// queueStatus is the live state of one queue, as the read tool and the watcher see it.
type queueStatus struct {
	Name                   string         `json:"name"`
	VHost                  string         `json:"vhost"`
	Type                   string         `json:"type"`
	State                  string         `json:"state"`
	Durable                bool           `json:"durable"`
	Exclusive              bool           `json:"exclusive"`
	Arguments              map[string]any `json:"arguments"`
	Messages               int64          `json:"messages"`
	MessagesReady          int64          `json:"messages_ready"`
	MessagesUnacknowledged int64          `json:"messages_unacknowledged"`
	Consumers              int64          `json:"consumers"`
	ConsumerCapacity       *float64       `json:"consumer_capacity"`
	Memory                 int64          `json:"memory"`
	IdleSince              string         `json:"idle_since"`
	Node                   string         `json:"node"`
	Leader                 string         `json:"leader"`
	Members                []string       `json:"members"`
	Policy                 *string        `json:"policy"`
	EffectivePolicy        map[string]any `json:"effective_policy_definition"`
	MessageStats           *struct {
		Publish        *rate `json:"publish_details"`
		DeliverGet     *rate `json:"deliver_get_details"`
		Ack            *rate `json:"ack_details"`
		Redeliver      *rate `json:"redeliver_details"`
		PublishCount   int64 `json:"publish"`
		DeliverGetCnt  int64 `json:"deliver_get"`
		AckCount       int64 `json:"ack"`
		RedeliverCount int64 `json:"redeliver"`
	} `json:"message_stats"`
}

type rate struct {
	Rate float64 `json:"rate"`
}

func (c *client) queueStatus(ctx context.Context, vh, name string) (*queueStatus, error) {
	var out queueStatus
	if err := c.get(ctx, "/queues/"+escape(vh)+"/"+escape(name), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// queueStatuses lists the live state of every queue in a virtual host, for the watcher.
func (c *client) queueStatuses(ctx context.Context, vh string, pageSize int) ([]queueStatus, error) {
	return list[queueStatus](ctx, c, "/queues/"+escape(vh), url.Values{"columns": {"name,vhost,type,state,messages,consumers"}}, pageSize)
}

func (c *client) exchange(ctx context.Context, vh, name string) (*exchange, error) {
	var out exchange
	if err := c.get(ctx, "/exchanges/"+escape(vh)+"/"+escape(name), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// queueBindings lists the bindings from one exchange to one queue.
func (c *client) queueBindings(ctx context.Context, vh, exchange, queue string) ([]binding, error) {
	var out []binding
	return out, c.get(ctx, "/bindings/"+escape(vh)+"/e/"+escape(exchange)+"/q/"+escape(queue), &out)
}

func (c *client) bind(ctx context.Context, vh, exchange, queue, routingKey string) error {
	_, _, err := c.do(ctx, http.MethodPost, "/bindings/"+escape(vh)+"/e/"+escape(exchange)+"/q/"+escape(queue),
		map[string]any{"routing_key": routingKey, "arguments": map[string]any{}})
	return err
}

func (c *client) unbind(ctx context.Context, vh, exchange, queue, propertiesKey string) error {
	_, _, err := c.do(ctx, http.MethodDelete, "/bindings/"+escape(vh)+"/e/"+escape(exchange)+"/q/"+escape(queue)+"/"+escape(propertiesKey), nil)
	return err
}

func (c *client) purge(ctx context.Context, vh, name string) error {
	_, _, err := c.do(ctx, http.MethodDelete, "/queues/"+escape(vh)+"/"+escape(name)+"/contents", nil)
	return err
}
