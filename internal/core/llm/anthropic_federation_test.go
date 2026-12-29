package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

const (
	firstIdentity  = "eyJmaXJzdA.eyJzdWIiOiJtYXJtb3QifQ.c2lnbmF0dXJl"
	secondIdentity = "eyJzZWNvbmQ.eyJzdWIiOiJtYXJtb3QifQ.c2lnbmF0dXJl"
	replyOK        = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
)

type noNetwork struct{}

func (noNetwork) RoundTrip(req *http.Request) (*http.Response, error) {
	return nil, errors.New("a test tried to reach " + req.URL.Host)
}

// A test that forgets the fake must fail rather than sign in at the real API.
func init() {
	client := federationClient(noNetwork{})
	federationHTTPClient = func() *http.Client { return client }
}

// fakeAnthropic stands in for api.anthropic.com: requests to that name arrive here, and any other host fails the test. It takes each identity token once, as Anthropic does.
type fakeAnthropic struct {
	client *http.Client
	// exchange answers an exchange instead of the default, when set
	exchange func(w http.ResponseWriter, r *http.Request)
	// messages answers a message instead of the default, when set
	messages func(w http.ResponseWriter, r *http.Request)

	mu        sync.Mutex
	lifetime  int
	exchanges []map[string]string
	used      map[string]bool
	bearers   []string
}

type toFake struct {
	t    *testing.T
	fake *url.URL
}

func (f toFake) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" || req.URL.Host != "api.anthropic.com" {
		f.t.Errorf("a request went to %s", req.URL)
		return nil, errors.New("not Anthropic")
	}
	req = req.Clone(req.Context())
	req.URL.Scheme, req.URL.Host = f.fake.Scheme, f.fake.Host
	return http.DefaultTransport.RoundTrip(req)
}

func newFakeAnthropic(t *testing.T) *fakeAnthropic {
	t.Helper()
	f := &fakeAnthropic{lifetime: 3600, used: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/oauth/token":
			var in map[string]string
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Errorf("reading the exchange: %v", err)
			}
			f.mu.Lock()
			f.exchanges = append(f.exchanges, in)
			replayed := f.used[in["assertion"]]
			f.used[in["assertion"]] = true
			lifetime, n := f.lifetime, len(f.exchanges)
			f.mu.Unlock()
			switch {
			case f.exchange != nil:
				f.exchange(w, r)
			case replayed:
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"Authentication failed"}}`)
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "sk-ant-oat01-" + strconv.Itoa(n), "token_type": "Bearer", "expires_in": lifetime})
			}
		case "/v1/messages":
			f.mu.Lock()
			f.bearers = append(f.bearers, r.Header.Get("Authorization"))
			f.mu.Unlock()
			if r.Header.Get("X-Api-Key") != "" {
				t.Error("an API key was sent")
			}
			if f.messages != nil {
				f.messages(w, r)
				return
			}
			_, _ = io.WriteString(w, replyOK)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	at, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	f.client = federationClient(toFake{t, at})
	return f
}

func federated(t *testing.T, token string) FederationConfig {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	writeIdentity(t, path, token)
	return FederationConfig{IdentityTokenFile: path, RuleID: "fdrl_01abc", OrganizationID: "9b43825e-0000-0000-0000-000000000000", ServiceAccountID: "svac_01abc", WorkspaceID: "wrkspc_01abc"}
}

func writeIdentity(t *testing.T, path, token string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// ask builds a model, as Marmot does for every conversation, and sends it one message.
func (f *fakeAnthropic) ask(ctx context.Context, t *testing.T, fed FederationConfig) error {
	t.Helper()
	m, err := NewAnthropicModel(AnthropicConfig{Model: "claude-test", Federation: fed}, option.WithHTTPClient(f.client), option.WithMaxRetries(0))
	if err != nil {
		t.Fatal(err)
	}
	reply, err := m.Start("system", nil).Send(ctx, Turn{Text: "hello"})
	if err == nil && reply.Text != "OK" {
		t.Errorf("reply %q", reply.Text)
	}
	return err
}

func TestFederationExchangesTheIdentityToken(t *testing.T) {
	f := newFakeAnthropic(t)
	fed := federated(t, firstIdentity)
	// Anthropic takes an identity token once, so every model has to go on with the first answer
	for range 3 {
		if err := f.ask(context.Background(), t, fed); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.exchanges) != 1 {
		t.Fatalf("%d exchanges, want 1 for all models", len(f.exchanges))
	}
	want := map[string]string{
		"grant_type": "urn:ietf:params:oauth:grant-type:jwt-bearer", "assertion": firstIdentity, "federation_rule_id": fed.RuleID,
		"organization_id": fed.OrganizationID, "service_account_id": fed.ServiceAccountID, "workspace_id": fed.WorkspaceID,
	}
	for k, v := range want {
		if f.exchanges[0][k] != v {
			t.Errorf("%s = %q, want %q", k, f.exchanges[0][k], v)
		}
	}
	for _, b := range f.bearers {
		if b != "Bearer sk-ant-oat01-1" {
			t.Errorf("Authorization %q", b)
		}
	}
}

func TestFederationReadsARotatedFile(t *testing.T) {
	f := newFakeAnthropic(t)
	// Less than the SDK keeps an access token for, so each request signs in again
	f.lifetime = 10
	fed := federated(t, firstIdentity)
	if err := f.ask(context.Background(), t, fed); err != nil {
		t.Fatal(err)
	}
	writeIdentity(t, fed.IdentityTokenFile, secondIdentity)
	if err := f.ask(context.Background(), t, fed); err != nil {
		t.Fatal(err)
	}
	if len(f.exchanges) != 2 || f.exchanges[1]["assertion"] != secondIdentity {
		t.Fatalf("exchanges %v", f.exchanges)
	}
	if f.bearers[1] != "Bearer sk-ant-oat01-2" {
		t.Errorf("Authorization %q", f.bearers[1])
	}
}

func TestFederationSignsInAgainWhenTheAccessTokenIsRefused(t *testing.T) {
	f := newFakeAnthropic(t)
	fed := federated(t, firstIdentity)
	f.messages = func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer sk-ant-oat01-1" {
			writeIdentity(t, fed.IdentityTokenFile, secondIdentity)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, replyOK)
	}
	if err := f.ask(context.Background(), t, fed); err != nil {
		t.Fatal(err)
	}
	if len(f.exchanges) != 2 {
		t.Errorf("%d exchanges, want 2", len(f.exchanges))
	}
}

func TestAFailedExchangeRepeatsNothing(t *testing.T) {
	cases := map[string]struct {
		answer func(w http.ResponseWriter, r *http.Request)
		status int
	}{
		"refused or expired": {func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"said-by-the-server `+firstIdentity+`"}`)
		}, 401},
		"redirect to another host": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "https://elsewhere.example.com/said-by-the-server")
			w.WriteHeader(http.StatusTemporaryRedirect)
		}, 307},
		"not JSON": {func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>said-by-the-server") }, 200},
		"another kind of token": {func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"access_token":"x","token_type":"said-by-the-server","expires_in":60}`)
		}, 200},
		"a token without an end": {func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"access_token":"said-by-the-server"}`)
		}, 200},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFakeAnthropic(t)
			f.exchange = c.answer
			err := f.ask(context.Background(), t, federated(t, firstIdentity))
			var signIn *FederationError
			if !errors.As(err, &signIn) || signIn.StatusCode != c.status {
				t.Fatalf("error %v, want status %d", err, c.status)
			}
			if strings.Contains(err.Error(), firstIdentity) || strings.Contains(err.Error(), "said-by-the-server") {
				t.Errorf("the error repeats the token or the answer: %v", err)
			}
			if len(f.bearers) != 0 {
				t.Error("a message was sent without an access token")
			}
		})
	}
}

// Someone who stops a chat must not use up the identity token for everybody else.
func TestAStoppedRequestFinishesTheExchange(t *testing.T) {
	f := newFakeAnthropic(t)
	fed := federated(t, firstIdentity)
	ctx, stop := context.WithCancel(context.Background())
	f.exchange = func(w http.ResponseWriter, _ *http.Request) {
		stop()
		time.Sleep(50 * time.Millisecond)
		_, _ = io.WriteString(w, `{"access_token":"sk-ant-oat01-kept","token_type":"Bearer","expires_in":3600}`)
	}
	if err := f.ask(ctx, t, fed); !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v, want canceled", err)
	}
	if err := f.ask(context.Background(), t, fed); err != nil {
		t.Fatal(err)
	}
	if len(f.exchanges) != 1 {
		t.Errorf("%d exchanges, want 1", len(f.exchanges))
	}
}

func TestAMessageIsNotRedirectedToAnotherHost(t *testing.T) {
	f := newFakeAnthropic(t)
	f.messages = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://elsewhere.example.com/v1/messages")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}
	var redirect *RedirectError
	if err := f.ask(context.Background(), t, federated(t, firstIdentity)); !errors.As(err, &redirect) || redirect.To != "https://elsewhere.example.com" {
		t.Fatalf("error %v", err)
	}
}

func TestOnlyAnIdentityTokenIsRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	for _, secret := range []string{"", "sk-ant-api03-another-secret", "-----BEGIN PRIVATE KEY-----\na.b.c", firstIdentity + " " + secondIdentity, "a.b." + strings.Repeat("c", maxIdentityToken)} {
		writeIdentity(t, path, secret)
		_, err := ReadIdentityToken(path)
		var signIn *FederationError
		if !errors.As(err, &signIn) || signIn.File == "" {
			t.Errorf("%.20q was read: %v", secret, err)
		}
		if err != nil && (strings.Contains(err.Error(), path) || secret != "" && strings.Contains(err.Error(), secret)) {
			t.Errorf("the error repeats the path or the content: %v", err)
		}
	}
	if _, err := ReadIdentityToken(filepath.Join(path, "missing")); err == nil || strings.Contains(err.Error(), path) {
		t.Errorf("missing file: %v", err)
	}
	writeIdentity(t, path, firstIdentity)
	if got, err := ReadIdentityToken(path); err != nil || got != firstIdentity {
		t.Errorf("read %q, %v", got, err)
	}
}

func TestAnthropicsOwn(t *testing.T) {
	for base, want := range map[string]bool{
		"": true, "https://api.anthropic.com": true, "https://API.anthropic.com/": true, "https://api.anthropic.com:443": true,
		"http://api.anthropic.com": false, "https://api.anthropic.com:8443": false, "https://api.anthropic.com.example.com": false,
		"https://api.anthropic.com@example.com": false, "https://x@api.anthropic.com": false, "https://example.com/api.anthropic.com": false,
		"https://example.com#api.anthropic.com": false, "https://api.anthropic.com/v1": false, "https://api.anthropic.com./": false, "api.anthropic.com": false,
		"https://api.anthropic.com?x=1": false, "http://localhost:4000": false,
	} {
		if got := AnthropicsOwn(base); got != want {
			t.Errorf("AnthropicsOwn(%q) = %v", base, got)
		}
	}
}

func TestNewAnthropicModelFederation(t *testing.T) {
	good := AnthropicConfig{Model: "claude-opus-5-5", Federation: FederationConfig{IdentityTokenFile: "/token", RuleID: "fdrl_01abc", OrganizationID: "9b43825e-0000-0000-0000-000000000000"}}
	if _, err := NewAnthropicModel(good); err != nil {
		t.Fatalf("federation: %v", err)
	}
	for name, set := range map[string]func(c *AnthropicConfig){
		"with a key":       func(c *AnthropicConfig) { c.APIKey = "k" },
		"with a token":     func(c *AnthropicConfig) { c.AuthTokenFile = "/other" },
		"no file":          func(c *AnthropicConfig) { c.Federation.IdentityTokenFile = "" },
		"no rule":          func(c *AnthropicConfig) { c.Federation.RuleID = "" },
		"no organization":  func(c *AnthropicConfig) { c.Federation.OrganizationID = "" },
		"another base URL": func(c *AnthropicConfig) { c.BaseURL = "https://gateway.example.com" },
		"plain HTTP":       func(c *AnthropicConfig) { c.BaseURL = "http://api.anthropic.com" },
	} {
		cfg := good
		set(&cfg)
		if _, err := NewAnthropicModel(cfg); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// Anthropic takes an identity token once, so a model must not lose its access token for good to one refusal.
func TestOneRefusedMessageKeepsTheSignIn(t *testing.T) {
	f := newFakeAnthropic(t)
	fed := federated(t, firstIdentity)
	refusals := 1
	f.messages = func(w http.ResponseWriter, _ *http.Request) {
		if refusals > 0 {
			refusals--
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, replyOK)
	}
	for i := range 3 {
		if err := f.ask(context.Background(), t, fed); err != nil {
			t.Fatalf("message %d: %v", i+1, err)
		}
	}
	if len(f.exchanges) != 2 {
		t.Errorf("%d exchanges, want the first and one after the refusal", len(f.exchanges))
	}
}

func TestALateRefusalKeepsTheNewerSignIn(t *testing.T) {
	const conversations = 5
	f := newFakeAnthropic(t)
	fed := federated(t, firstIdentity)
	if err := f.ask(context.Background(), t, fed); err != nil {
		t.Fatal(err)
	}
	writeIdentity(t, fed.IdentityTokenFile, secondIdentity)

	// The first access token has ended for all five; the others hear of it only once one has signed in again
	var arrived sync.WaitGroup
	arrived.Add(conversations)
	renewed := make(chan struct{})
	var once sync.Once
	first := make(chan struct{}, 1)
	first <- struct{}{}
	f.messages = func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-ant-oat01-1" {
			_, _ = io.WriteString(w, replyOK)
			once.Do(func() { close(renewed) })
			return
		}
		arrived.Done()
		arrived.Wait()
		select {
		case <-first:
		case <-renewed:
		}
		w.WriteHeader(http.StatusUnauthorized)
	}
	errs := make(chan error, conversations)
	for range conversations {
		go func() { errs <- f.ask(context.Background(), t, fed) }()
	}
	for range conversations {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	for _, b := range f.bearers[1+conversations:] {
		if b != "Bearer sk-ant-oat01-2" {
			t.Errorf("Authorization %q after the file was replaced", b)
		}
	}
	if err := f.ask(context.Background(), t, fed); err != nil {
		t.Errorf("a message afterwards: %v", err)
	}
}

func TestAnAnswerIsHandedBackOnlyForItsOwnIdentityAndWhileItLasts(t *testing.T) {
	refuseAll := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }
	for name, c := range map[string]struct {
		lifetime int
		change   func(t *testing.T, fed *FederationConfig)
	}{
		"too little left":        {lifetime: 170, change: func(*testing.T, *FederationConfig) {}},
		"another identity token": {lifetime: 3600, change: func(t *testing.T, fed *FederationConfig) { writeIdentity(t, fed.IdentityTokenFile, secondIdentity) }},
		"another rule":           {lifetime: 3600, change: func(_ *testing.T, fed *FederationConfig) { fed.RuleID = "fdrl_02def" }},
		"another workspace":      {lifetime: 3600, change: func(_ *testing.T, fed *FederationConfig) { fed.WorkspaceID = "wrkspc_02def" }},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeAnthropic(t)
			f.lifetime = c.lifetime
			fed := federated(t, firstIdentity)
			if err := f.ask(context.Background(), t, fed); err != nil {
				t.Fatal(err)
			}
			f.exchange, f.messages = refuseAll, refuseAll
			c.change(t, &fed)
			sent := len(f.bearers)
			if err := f.ask(context.Background(), t, fed); err == nil {
				t.Fatal("no error")
			}
			if n := len(f.bearers) - sent; n > 1 {
				t.Errorf("%d messages, want none with the answer handed back", n)
			}
		})
	}
}

func TestARefusedSignInIsSentOnce(t *testing.T) {
	for status, want := range map[int]int{400: 1, 401: 1, 403: 1, 429: 1 + modelMaxRetries, 503: 1 + modelMaxRetries} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			f := newFakeAnthropic(t)
			f.exchange = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }
			m, err := NewAnthropicModel(AnthropicConfig{Model: "claude-test", Federation: federated(t, firstIdentity)}, option.WithHTTPClient(f.client))
			if err != nil {
				t.Fatal(err)
			}
			_, err = m.Start("system", nil).Send(context.Background(), Turn{Text: "hello"})
			var signIn *FederationError
			if !errors.As(err, &signIn) || signIn.StatusCode != status {
				t.Fatalf("error %v, want status %d", err, status)
			}
			if len(f.exchanges) != want {
				t.Errorf("%d exchanges, want %d", len(f.exchanges), want)
			}
		})
	}
}

func TestAnErrorDoesNotRepeatTheAccessToken(t *testing.T) {
	f := newFakeAnthropic(t)
	f.messages = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]any{"type": "permission_error", "message": "said-by-the-server " + r.Header.Get("Authorization") + "_x-Y."}})
	}
	err := f.ask(context.Background(), t, federated(t, firstIdentity))
	var status *StatusError
	if !errors.As(err, &status) || !strings.Contains(status.Message, "said-by-the-server") {
		t.Fatalf("error %v", err)
	}
	if strings.Contains(err.Error()+status.Message, "sk-ant-oat") || !strings.Contains(status.Message, "[redacted].") {
		t.Errorf("message %q", status.Message)
	}
}

func TestAnAccessTokenThatStaysRefusedIsNotTriedForEver(t *testing.T) {
	f := newFakeAnthropic(t)
	f.messages = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }
	var status *StatusError
	if err := f.ask(context.Background(), t, federated(t, firstIdentity)); !errors.As(err, &status) || status.StatusCode != http.StatusUnauthorized {
		t.Fatalf("error %v", err)
	}
	if len(f.bearers) != 2 || len(f.exchanges) != 2 {
		t.Errorf("%d messages and %d exchanges, want 2 of each", len(f.bearers), len(f.exchanges))
	}
}
