package cloudflare

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	callTimeout = 30 * time.Second
	// maxAnswer bounds one JSON answer, so a wrong address cannot fill the memory.
	maxAnswer = 64 << 20
	// maxCalls is how many calls run at once, few enough to stay far from Cloudflare's limit of 1,200 in five minutes.
	maxCalls = 4
	maxPages = 1000
)

// apiError is an answer that is not a success. It keeps the status and never Cloudflare's own text.
type apiError struct {
	status int
	call   string
	// wait is how long Cloudflare asks to wait after too many calls, in seconds.
	wait string
}

func (e *apiError) Error() string {
	switch {
	case e.status == http.StatusTooManyRequests:
		wait := "a few minutes"
		if n, err := strconv.Atoi(e.wait); err == nil && n > 0 {
			wait = fmt.Sprintf("%d seconds", n)
		}
		return "Cloudflare refuses more calls for now, because this user or token made more than 1,200 in five minutes. Try again in " + wait
	case e.status == http.StatusUnauthorized, e.status == http.StatusBadRequest && strings.HasSuffix(e.call, "/zones"):
		return "Cloudflare doesn't accept the token. Check that you copied all of it, and that it hasn't expired or been removed"
	case e.status < 400, e.status == http.StatusNotFound:
		return e.call + ": what answers there is not Cloudflare's API, or it no longer has this call"
	}
	return fmt.Sprintf("%s: Cloudflare answered %s", e.call, strings.TrimSpace(strconv.Itoa(e.status)+" "+http.StatusText(e.status)))
}

func hasStatus(err error, status int) bool {
	var e *apiError
	return errors.As(err, &e) && e.status == status
}

// errNoAccess is what Cloudflare answers for the Access applications of an account that never set Access up.
var errNoAccess = errors.New("the account doesn't use Access")

const noAccessPhrase = "access.api.error.not_enabled"

// client reads Cloudflare's API. It has no way to send anything but a GET.
type client struct {
	http  *http.Client
	base  string
	token string
}

func newClient(ctx context.Context, c *Config) *client {
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = callTimeout
	// A redirect would carry the token to wherever it points.
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{http: h, base: c.API, token: c.Token}
}

func (c *client) close() { c.http.CloseIdleConnections() }

// path joins the segments of an API path and escapes each, so an id can never reach another call.
func path(segments ...string) string {
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	return "/" + strings.Join(segments, "/")
}

// page is what Cloudflare says about a list beside it.
type page struct {
	PerPage    int `json:"per_page"`
	TotalCount int `json:"total_count"`
}

// get reads the result of one answer into out.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) (page, error) {
	call := "GET " + path
	target := c.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return page{}, errors.New(call + ": the address of the API can't be used")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "marmot-plugin-cloudflare")
	res, err := c.http.Do(req)
	if err != nil {
		return page{}, unreachable(ctx, req.URL.Host, err)
	}
	defer func() { _ = res.Body.Close() }()
	var answer struct {
		Success bool            `json:"success"`
		Result  json.RawMessage `json:"result"`
		Info    page            `json:"result_info"`
		Errors  []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	err = json.NewDecoder(io.LimitReader(res.Body, maxAnswer)).Decode(&answer)
	if res.StatusCode != http.StatusOK {
		for _, e := range answer.Errors {
			if strings.HasPrefix(e.Message, noAccessPhrase) {
				return page{}, errNoAccess
			}
		}
		return page{}, &apiError{status: res.StatusCode, call: call, wait: res.Header.Get("Retry-After")}
	}
	switch {
	case ctx.Err() != nil:
		return page{}, unreachable(ctx, req.URL.Host, ctx.Err())
	case err != nil || !answer.Success:
		return page{}, errors.New(call + ": what answers there is not Cloudflare's API")
	case answer.Result == nil || string(answer.Result) == "null":
		// An empty list is an answer and null is none: taken for empty, it would remove what the catalog knows.
		return page{}, errors.New(call + ": Cloudflare answered without any data")
	}
	if err := json.Unmarshal(answer.Result, out); err != nil {
		// A JSON error can quote what it read, so it is not passed on.
		return page{}, errors.New(call + ": Cloudflare answers in a form this plugin doesn't know")
	}
	return answer.Info, nil
}

// list reads all pages of a list, and fails when it can't get as many items as Cloudflare says there are.
func list[T any](ctx context.Context, c *client, path string, query url.Values, id func(T) string) ([]T, error) {
	var all []T
	seen := map[string]bool{}
	if query == nil {
		query = url.Values{}
	}
	for n := 1; n <= maxPages; n++ {
		if n > 1 {
			query.Set("page", strconv.Itoa(n))
		}
		var sent []json.RawMessage
		info, err := c.get(ctx, path, query, &sent)
		if err != nil {
			return nil, err
		}
		items := make([]T, len(sent))
		for i, item := range sent {
			if string(item) == "null" || json.Unmarshal(item, &items[i]) != nil {
				return nil, fmt.Errorf("GET %s: Cloudflare answers in a form this plugin doesn't know", path)
			}
		}
		before := len(all)
		for _, item := range items {
			if key := id(item); !seen[key] {
				seen[key] = true
				all = append(all, item)
			}
		}
		if len(all) >= info.TotalCount && (info.TotalCount > 0 || info.PerPage == 0 || len(items) < info.PerPage) {
			return all, nil
		}
		if len(all) == before {
			break
		}
	}
	return nil, fmt.Errorf("GET %s: Cloudflare listed only %d and says there are more. Try again", path, len(all))
}

// unreachable says what a failed connection means, since a person sees it while setting up.
func unreachable(ctx context.Context, host string, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	var timeout net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
		return fmt.Errorf("Cloudflare's API at %s didn't answer in time", host) //nolint:staticcheck // a sentence that starts with a name
	}
	reason := "check that this machine can reach the internet"
	var network *net.OpError
	if errors.As(err, &network) {
		reason = network.Error()
	}
	return fmt.Errorf("can't reach Cloudflare's API at %s: %s", host, reason)
}
