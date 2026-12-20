package mediawiki

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// maxRetries bounds the retries of a lagged, rate-limited or overloaded request.
	maxRetries   = 5
	maxRetryWait = 60 * time.Second
	// maxLag is the replication lag in seconds above which MediaWiki asks a client to wait, as Wikimedia's API etiquette asks of bots.
	maxLag = "5"
	// maxBody bounds a response: a batch of 50 pages with their wikitext.
	maxBody = 64 << 20
	// maxPages bounds one continued query, so a server that never stops continuing cannot keep a run going.
	maxPages       = 100000
	requestTimeout = 2 * time.Minute
)

// apiError is an error MediaWiki returned, in the body or as an HTTP status outside 2xx.
type apiError struct {
	Action string
	Status int
	Code   string
	Info   string
}

func (e *apiError) Error() string {
	msg := e.Action + ": MediaWiki answered"
	if e.Status != 0 && e.Status != http.StatusOK {
		msg += " " + strconv.Itoa(e.Status)
	}
	if e.Code != "" {
		msg += " " + oneLine(capText(e.Code, 100))
	}
	if e.Info != "" {
		msg += ": " + oneLine(capText(e.Info, 300))
	}
	return msg
}

// codeOf is the MediaWiki error code of err, or "".
func codeOf(err error) string {
	var e *apiError
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// statusOf is the HTTP status of a MediaWiki error, or 0 for any other error.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// denied says whether MediaWiki refused the credentials, which retrying will not fix.
func denied(err error) bool {
	switch codeOf(err) {
	case "readapidenied", "assertuserfailed", "assertbotfailed", "permissiondenied", "mwoauth-invalid-authorization", "mwoauth-invalid-authorization-invalid-user", "badaccess-groups":
		return true
	}
	s := statusOf(err)
	return s == http.StatusUnauthorized || s == http.StatusForbidden
}

// client calls a wiki's Action API, api.php. Every request asks for formatversion 2 JSON and sends maxlag, so a lagged wiki is waited out rather than loaded further.
type client struct {
	http      *http.Client
	endpoint  string
	userAgent string
	// bearer is an OAuth 2.0 access token, sent on every request.
	bearer string
	// username and password are a bot password, which login trades for a session cookie.
	username string
	password string
	loggedIn bool
	// sleep waits out a retry; tests replace it.
	sleep func(context.Context, time.Duration) error
}

func newClient(endpoint, userAgent string, auth credentials) *client {
	jar, _ := cookiejar.New(nil)
	return &client{
		http:      &http.Client{Timeout: requestTimeout, Jar: jar},
		endpoint:  endpoint,
		userAgent: userAgent,
		bearer:    auth.accessToken,
		username:  auth.username,
		password:  auth.botPassword,
		sleep:     sleepCtx,
	}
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

func retryAfter(header string, attempt int) time.Duration {
	if n, err := strconv.Atoi(strings.TrimSpace(header)); err == nil && n >= 0 {
		return min(time.Duration(n)*time.Second, maxRetryWait)
	}
	return min(time.Duration(1<<attempt)*time.Second, maxRetryWait)
}

// authenticated says whether requests carry an account, so they can assert it.
func (c *client) authenticated() bool { return c.bearer != "" || c.username != "" }

// errorBody is the error part of every Action API answer.
type errorBody struct {
	Error *struct {
		Code string `json:"code"`
		Info string `json:"info"`
	} `json:"error"`
}

// get sends a read; post sends a write or a login. Both decode the answer into out when out is not nil.
func (c *client) get(ctx context.Context, params url.Values, out any) error {
	return c.call(ctx, http.MethodGet, params, out)
}

func (c *client) post(ctx context.Context, params url.Values, out any) error {
	return c.call(ctx, http.MethodPost, params, out)
}

func (c *client) call(ctx context.Context, method string, params url.Values, out any) error {
	if c.username != "" && !c.loggedIn {
		if err := c.login(ctx); err != nil {
			return err
		}
	}
	err := c.send(ctx, method, params, out)
	// A session can expire during a long run: log in again once.
	if codeOf(err) == "assertuserfailed" && c.username != "" {
		c.loggedIn = false
		if err := c.login(ctx); err != nil {
			return err
		}
		err = c.send(ctx, method, params, out)
	}
	return err
}

func (c *client) send(ctx context.Context, method string, params url.Values, out any) error {
	action := params.Get("action")
	q := url.Values{}
	for k, v := range params {
		q[k] = v
	}
	q.Set("format", "json")
	q.Set("formatversion", "2")
	q.Set("maxlag", maxLag)
	if c.authenticated() && action != "login" && !(action == "query" && params.Get("type") == "login") {
		q.Set("assert", "user")
	}
	for attempt := 0; ; attempt++ {
		var req *http.Request
		var err error
		if method == http.MethodPost {
			// The token goes last, so a body cut short in transit is refused rather than applied.
			body := encodeTokenLast(q)
			req, err = http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, strings.NewReader(body))
			if err == nil {
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			}
		} else {
			req, err = http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint+"?"+q.Encode(), nil)
		}
		if err != nil {
			return fmt.Errorf("%s: building the request: %w", action, err)
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", c.userAgent)
		if c.bearer != "" {
			req.Header.Set("Authorization", "Bearer "+c.bearer)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return fmt.Errorf("%s: %w", action, err)
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
		resp.Body.Close()
		if err != nil {
			return fmt.Errorf("%s: reading the response: %w", action, err)
		}
		var eb errorBody
		decodeErr := json.Unmarshal(raw, &eb)
		code := ""
		if decodeErr == nil && eb.Error != nil {
			code = eb.Error.Code
		}
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout ||
			code == "maxlag" || code == "ratelimited" || code == "readonly"
		if retryable && attempt < maxRetries {
			if err := c.sleep(ctx, retryAfter(resp.Header.Get("Retry-After"), attempt)); err != nil {
				return err
			}
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			e := &apiError{Action: action, Status: resp.StatusCode}
			if eb.Error != nil {
				e.Code, e.Info = eb.Error.Code, eb.Error.Info
			}
			return e
		}
		if decodeErr != nil {
			return fmt.Errorf("%s: decoding the response: %w", action, decodeErr)
		}
		if eb.Error != nil {
			return &apiError{Action: action, Status: resp.StatusCode, Code: eb.Error.Code, Info: eb.Error.Info}
		}
		if out != nil {
			if err := json.Unmarshal(raw, out); err != nil {
				return fmt.Errorf("%s: decoding the response: %w", action, err)
			}
		}
		return nil
	}
}

// encodeTokenLast form-encodes values with the token, if any, at the end.
func encodeTokenLast(q url.Values) string {
	token, ok := q["token"]
	if !ok {
		return q.Encode()
	}
	rest := url.Values{}
	for k, v := range q {
		if k != "token" {
			rest[k] = v
		}
	}
	return rest.Encode() + "&" + url.Values{"token": token}.Encode()
}

// login trades a bot password for a session cookie.
func (c *client) login(ctx context.Context) error {
	var tok struct {
		Query struct {
			Tokens struct {
				LoginToken string `json:"logintoken"`
			} `json:"tokens"`
		} `json:"query"`
	}
	if err := c.send(ctx, http.MethodGet, url.Values{"action": {"query"}, "meta": {"tokens"}, "type": {"login"}}, &tok); err != nil {
		return fmt.Errorf("logging in: %w", err)
	}
	var out struct {
		Login struct {
			Result string `json:"result"`
			Reason string `json:"reason"`
		} `json:"login"`
	}
	if err := c.send(ctx, http.MethodPost, url.Values{"action": {"login"}, "lgname": {c.username}, "lgpassword": {c.password}, "lgtoken": {tok.Query.Tokens.LoginToken}}, &out); err != nil {
		return fmt.Errorf("logging in: %w", err)
	}
	if out.Login.Result != "Success" {
		return &apiError{Action: "login", Status: http.StatusForbidden, Code: "login-" + strings.ToLower(out.Login.Result), Info: out.Login.Reason}
	}
	c.loggedIn = true
	return nil
}

// queryAnswer is one batch of a continued query.
type queryAnswer struct {
	Continue map[string]any  `json:"continue"`
	Query    json.RawMessage `json:"query"`
}

// query runs action=query and follows its continuation to the end, handing each batch's query part to each.
func (c *client) query(ctx context.Context, params url.Values, each func(json.RawMessage) error) error {
	cont := map[string]any{}
	for n := 0; ; n++ {
		if n >= maxPages {
			return fmt.Errorf("query: more than %d continued batches", maxPages)
		}
		q := url.Values{"action": {"query"}}
		for k, v := range params {
			q[k] = v
		}
		for k, v := range cont {
			q.Set(k, fmt.Sprint(v))
		}
		var ans queryAnswer
		if err := c.get(ctx, q, &ans); err != nil {
			return err
		}
		if len(ans.Query) > 0 {
			if err := each(ans.Query); err != nil {
				return err
			}
		}
		if len(ans.Continue) == 0 {
			return nil
		}
		cont = ans.Continue
	}
}

// token returns a CSRF token for a write.
func (c *client) token(ctx context.Context) (string, error) {
	var out struct {
		Query struct {
			Tokens struct {
				CSRF string `json:"csrftoken"`
			} `json:"tokens"`
		} `json:"query"`
	}
	if err := c.get(ctx, url.Values{"action": {"query"}, "meta": {"tokens"}, "type": {"csrf"}}, &out); err != nil {
		return "", fmt.Errorf("getting an edit token: %w", err)
	}
	if out.Query.Tokens.CSRF == "" || out.Query.Tokens.CSRF == `+\` {
		return "", &apiError{Action: "tokens", Status: http.StatusForbidden, Code: "notloggedin", Info: "the wiki gave no edit token for this account"}
	}
	return out.Query.Tokens.CSRF, nil
}
