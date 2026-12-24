//go:build e2e

package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"testing"
	"time"
)

// Client calls the Marmot REST API as the target's credentials.
type Client struct {
	T      *Target
	Token  string
	http   *http.Client
	logger testing.TB
}

// NewClient returns a client for the target, authenticated with its API key or, when the target says password, with a session token from logging in.
func NewClient(t testing.TB) *Client {
	t.Helper()
	tg := LoadTarget(t)
	c := &Client{T: tg, http: &http.Client{Timeout: 60 * time.Second}, logger: t}
	switch tg.Auth {
	case "apikey":
		if tg.APIKey == "" {
			t.Fatalf("target auth is apikey but MARMOT_API_KEY is empty")
		}
	case "password":
		// The stack is up when tests run, so a login Marmot refuses or cannot answer is Marmot's failure, not infrastructure.
		tok, err := Login(tg.URL, tg.AdminUser, tg.AdminPassword)
		if err != nil {
			t.Fatalf("logging in to %s as %s: %v", tg.URL, tg.AdminUser, err)
		}
		c.Token = tok
	case "bearer":
		c.Token = tg.Var("MARMOT_TOKEN")
	default:
		t.Fatalf("unknown MARMOT_AUTH %q", tg.Auth)
	}
	return c
}

// NewClientAt returns a client for a Marmot the test started itself, at url, with a session token.
func NewClientAt(t testing.TB, url, token string) *Client {
	return &Client{T: &Target{URL: url, Local: true}, Token: token, http: &http.Client{Timeout: 60 * time.Second}, logger: t}
}

// Login exchanges a username and password for an access token. Suites that run after each other sign in from one address and share its limit per minute, so when Marmot says to try again later Login does, for a little over that minute.
func Login(base, user, password string) (string, error) {
	body, _ := json.Marshal(map[string]string{"username": user, "password": password})
	var (
		status int
		raw    []byte
	)
	for until := time.Now().Add(70 * time.Second); ; time.Sleep(5 * time.Second) {
		resp, err := http.Post(base+"/api/v1/users/login", "application/json", bytes.NewReader(body))
		if err != nil {
			return "", err
		}
		status = resp.StatusCode
		raw, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if status != http.StatusTooManyRequests || time.Now().After(until) {
			break
		}
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("login returned %d: %s", status, raw)
	}
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.AccessToken == "" {
		return "", fmt.Errorf("login response had no access_token: %s", raw)
	}
	return out.AccessToken, nil
}

// Response is a raw API response.
type Response struct {
	Status int
	Body   []byte
}

// Decode unmarshals the body into out.
func (r *Response) Decode(t testing.TB, out any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, out); err != nil {
		t.Fatalf("decoding %d response: %v\n%s", r.Status, err, truncate(r.Body))
	}
}

// Do sends a request and returns the response whatever its status. Transport errors fail the test.
func (c *Client) Do(t testing.TB, method, path string, body any) *Response {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encoding request body: %v", err)
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.T.URL+path, rdr)
	if err != nil {
		t.Fatalf("building request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	} else {
		req.Header.Set("X-API-Key", c.T.APIKey)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading %s %s: %v", method, path, err)
	}
	return &Response{Status: resp.StatusCode, Body: raw}
}

// JSON sends a request, requires the given status and decodes the body into out when out is not nil.
func (c *Client) JSON(t testing.TB, method, path string, body any, wantStatus int, out any) {
	t.Helper()
	r := c.Do(t, method, path, body)
	if r.Status != wantStatus {
		t.Fatalf("%s %s: status %d, want %d: %s", method, path, r.Status, wantStatus, truncate(r.Body))
	}
	if out != nil {
		r.Decode(t, out)
	}
}

// Q builds a query string.
func Q(kv ...string) string {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return "?" + v.Encode()
}

func truncate(b []byte) string {
	const max = 2000
	if len(b) > max {
		return string(b[:max]) + "…"
	}
	return string(b)
}
