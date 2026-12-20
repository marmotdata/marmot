package salesforce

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
	"unicode"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// maxPages bounds one query, so a nextRecordsUrl that never ends cannot keep a run going for ever.
	maxPages         = 5000
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait for an unavailable instance.
	maxBackoff = 60 * time.Second
)

// apiError is a failed REST call. Its message is Salesforce's own, never the request, so a credential cannot end up in it.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("Salesforce: %d %s: %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("Salesforce: %d %s", e.Status, e.Message)
}

// statusOf returns the HTTP status of a failed call, or 0.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

type client struct {
	source    *Source
	settings  *settings
	userAgent string
	http      *http.Client
	sleep     func(context.Context, time.Duration) error

	mu    sync.Mutex
	token string
	base  *url.URL
}

func newClient(ctx context.Context, s *Source, st *settings, userAgent string) *client {
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = requestTimeout
	// A redirect could carry the token to another host, so none is followed.
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		source:    s,
		settings:  st,
		userAgent: userAgent,
		http:      h,
		sleep: func(ctx context.Context, d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		},
	}
}

// session returns the access token and instance, signing in on first use. Every plugin call is a fresh process, so one sign-in lasts it.
func (c *client) session(ctx context.Context) (string, *url.URL, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == "" {
		if err := c.signIn(ctx); err != nil {
			return "", nil, err
		}
	}
	return c.token, c.base, nil
}

// resetSession forgets an access token Salesforce refused, so the next call signs in again. A connected token cannot be renewed here.
func (c *client) resetSession() bool {
	if c.settings.flow == flowConnected {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.token = ""
	return true
}

// instance returns the org's instance URL.
func (c *client) instance(ctx context.Context) (*url.URL, error) {
	_, base, err := c.session(ctx)
	return base, err
}

// dataPath is a REST resource under the configured API version.
func (c *client) dataPath(rest string) string {
	return "/services/data/v" + c.settings.APIVersion + rest
}

// get reads one resource. Reads are retried after a brief outage, and once more after signing in again when the session has expired.
func (c *client) get(ctx context.Context, path string, q url.Values, out any) error {
	renewed := false
	for attempt := 0; ; attempt++ {
		wait, err := c.send(ctx, http.MethodGet, path, q, nil, nil, out)
		if statusOf(err) == http.StatusUnauthorized && !renewed && c.resetSession() {
			renewed = true
			continue
		}
		if wait <= 0 || attempt == maxRetries {
			return err
		}
		log.Warn().Dur("wait", wait).Str("path", path).Msg("Salesforce is unavailable, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// write sends one change. Writes are never retried: a timeout may have hidden a change that happened.
func (c *client) write(ctx context.Context, method, path string, body any, header http.Header, out any) error {
	_, err := c.send(ctx, method, path, nil, body, header, out)
	return err
}

// errorItem is one entry of the error array the REST API answers a failed call with.
type errorItem struct {
	Message   string `json:"message"`
	ErrorCode string `json:"errorCode"`
}

func (c *client) send(ctx context.Context, method, path string, q url.Values, body any, header http.Header, out any) (time.Duration, error) {
	token, base, err := c.session(ctx)
	if err != nil {
		return 0, err
	}
	u := *base
	u.Path = path
	u.RawQuery = q.Encode()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, fmt.Errorf("encoding a Salesforce request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
	if err != nil {
		return 0, fmt.Errorf("building a Salesforce request: %w", err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("calling Salesforce: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, fmt.Errorf("reading a Salesforce response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return 0, fmt.Errorf("reading Salesforce: the response is over %d MiB", maxResponseBytes>>20)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		e := &apiError{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
		var items []errorItem
		if json.Unmarshal(raw, &items) == nil && len(items) > 0 && items[0].Message != "" {
			e.Code = capText(stripControl(items[0].ErrorCode), 64)
			e.Message = capText(stripControl(items[0].Message), maxErrorMessage)
		}
		return retryWait(resp), e
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return 0, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return 0, fmt.Errorf("decoding a Salesforce response: %w", err)
	}
	return 0, nil
}

// retryWait is how long to wait before retrying a read, or zero when it should not be retried. Salesforce answers 503 while an instance is briefly unavailable; an exceeded API limit is a 403 that waiting a minute does not fix.
func retryWait(resp *http.Response) time.Duration {
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
	default:
		return 0
	}
	wait := 5 * time.Second
	if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s >= 0 {
		wait = time.Duration(s) * time.Second
	}
	if wait > maxBackoff {
		return 0
	}
	return max(wait, time.Second)
}

// globalObject is one entry of describeGlobal.
type globalObject struct {
	Name                string `json:"name"`
	Label               string `json:"label"`
	Custom              bool   `json:"custom"`
	CustomSetting       bool   `json:"customSetting"`
	Queryable           bool   `json:"queryable"`
	DeprecatedAndHidden bool   `json:"deprecatedAndHidden"`
}

func (c *client) describeGlobal(ctx context.Context) ([]globalObject, error) {
	var out struct {
		SObjects []globalObject `json:"sobjects"`
	}
	if err := c.get(ctx, c.dataPath("/sobjects/"), nil, &out); err != nil {
		return nil, err
	}
	return out.SObjects, nil
}

type picklistValue struct {
	Active bool   `json:"active"`
	Value  string `json:"value"`
}

// fieldDescribe is what the plugin reads of one field of an object describe.
type fieldDescribe struct {
	Name              string          `json:"name"`
	Label             string          `json:"label"`
	Type              string          `json:"type"`
	Nillable          bool            `json:"nillable"`
	Length            int             `json:"length"`
	InlineHelpText    *string         `json:"inlineHelpText"`
	CalculatedFormula *string         `json:"calculatedFormula"`
	ExternalID        bool            `json:"externalId"`
	Unique            bool            `json:"unique"`
	PicklistValues    []picklistValue `json:"picklistValues"`
	ReferenceTo       []string        `json:"referenceTo"`
	RelationshipName  *string         `json:"relationshipName"`
	// RelationshipOrder is set only on a master-detail field: 0 for the first master, 1 for the second.
	RelationshipOrder *int   `json:"relationshipOrder"`
	ExtraTypeInfo     string `json:"extraTypeInfo"`
	Custom            bool   `json:"custom"`
	Filterable        bool   `json:"filterable"`
	Updateable        bool   `json:"updateable"`
}

type recordTypeInfo struct {
	Active        bool   `json:"active"`
	Master        bool   `json:"master"`
	DeveloperName string `json:"developerName"`
}

// objectDescribe is what the plugin reads of an object describe.
type objectDescribe struct {
	Name            string           `json:"name"`
	Label           string           `json:"label"`
	LabelPlural     string           `json:"labelPlural"`
	Custom          bool             `json:"custom"`
	KeyPrefix       *string          `json:"keyPrefix"`
	Fields          []fieldDescribe  `json:"fields"`
	RecordTypeInfos []recordTypeInfo `json:"recordTypeInfos"`
}

func (o *objectDescribe) field(name string) *fieldDescribe {
	for i := range o.Fields {
		if strings.EqualFold(o.Fields[i].Name, name) {
			return &o.Fields[i]
		}
	}
	return nil
}

func (c *client) describe(ctx context.Context, name string) (*objectDescribe, error) {
	if !apiNamePattern.MatchString(name) {
		return nil, fmt.Errorf("%q is not an object API name", name)
	}
	var out objectDescribe
	if err := c.get(ctx, c.dataPath("/sobjects/"+name+"/describe/"), nil, &out); err != nil {
		return nil, err
	}
	if !strings.EqualFold(out.Name, name) {
		return nil, fmt.Errorf("describing %s: Salesforce described %q", name, out.Name)
	}
	return &out, nil
}

// queryPage is one page of a SOQL query result.
type queryPage struct {
	TotalSize      int               `json:"totalSize"`
	Done           bool              `json:"done"`
	NextRecordsURL string            `json:"nextRecordsUrl"`
	Records        []json.RawMessage `json:"records"`
}

// query runs a SOQL query and hands each page to each, following nextRecordsUrl, which may only name the same API's query locator. It returns the query's totalSize.
func (c *client) query(ctx context.Context, soql string, each func(page []json.RawMessage) (bool, error)) (int, error) {
	path, q := c.dataPath("/query/"), url.Values{"q": {soql}}
	prefix := path
	total := 0
	for page := 0; ; page++ {
		if page == maxPages {
			return total, fmt.Errorf("query: more than %d pages", maxPages)
		}
		var out queryPage
		if err := c.get(ctx, path, q, &out); err != nil {
			return total, err
		}
		total = out.TotalSize
		more, err := each(out.Records)
		if err != nil {
			return total, err
		}
		if out.Done || out.NextRecordsURL == "" || !more {
			return total, nil
		}
		next, err := url.Parse(out.NextRecordsURL)
		if err != nil || next.IsAbs() || next.Host != "" || next.RawQuery != "" || !strings.HasPrefix(next.Path, prefix) || strings.Contains(next.Path[len(prefix):], "/") || strings.Contains(next.Path, "..") {
			return total, errors.New("query: Salesforce's next page link points outside the query")
		}
		path, q = next.Path, nil
	}
}

// queryAll runs a SOQL query and decodes every record into a T.
func queryAll[T any](ctx context.Context, c *client, soql string) ([]T, error) {
	var out []T
	_, err := c.query(ctx, soql, func(page []json.RawMessage) (bool, error) {
		for _, raw := range page {
			var r T
			if err := json.Unmarshal(raw, &r); err != nil {
				return false, fmt.Errorf("decoding a record: %w", err)
			}
			out = append(out, r)
		}
		return true, nil
	})
	return out, err
}

// capText cuts s to at most n bytes without splitting a character.
func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// stripControl drops control characters, so text from Salesforce cannot forge log lines.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}

// oneLine keeps a name on one line, without control characters.
func oneLine(s string) string {
	return strings.Join(strings.Fields(stripControl(s)), " ")
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
