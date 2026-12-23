package llm

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The check runs on the address a connection is made to, whatever name led there.
func TestModelConnectionsRefuseLinkLocalAndMetadataAddresses(t *testing.T) {
	base := modelHTTPClient().Transport.(*modelTransport).base
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, addr := range []string{"169.254.169.254:80", "[fe80::1]:80", "[::ffff:169.254.169.254]:80", "100.100.100.200:80"} {
		conn, err := base.DialContext(ctx, "tcp", addr)
		if conn != nil {
			_ = conn.Close()
		}
		if !errors.Is(err, ErrRefusedAddress) {
			t.Errorf("dialling %s = %v, want ErrRefusedAddress", addr, err)
		}
	}
}

func TestARefusedModelAddressIsNotTriedAgain(t *testing.T) {
	m, err := NewOpenAIModel(OpenAIConfig{BaseURL: "http://169.254.169.254/v1", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if _, err := m.Start("", nil).Send(t.Context(), Turn{Text: "hi"}); !errors.Is(err, ErrRefusedAddress) {
		t.Errorf("send = %v, want ErrRefusedAddress", err)
	}
	if took := time.Since(started); took > 400*time.Millisecond {
		t.Errorf("a refused address took %s, so it was tried again", took)
	}
}

// A proxy hides the destination from the dialler, so it is checked before the request reaches the proxy.
func TestAProxiedModelRequestIsCheckedToo(t *testing.T) {
	var hits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1) }))
	defer proxy.Close()
	at, _ := url.Parse(proxy.URL)
	base := modelHTTPClient().Transport.(*modelTransport).base.Clone()
	base.Proxy = http.ProxyURL(at)
	client := &http.Client{Transport: &modelTransport{base: base}}

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://169.254.169.254/v1/chat/completions", strings.NewReader("{}"))
	if resp, err := client.Do(req); !errors.Is(err, ErrRefusedAddress) {
		if err == nil {
			_ = resp.Body.Close()
		}
		t.Errorf("err = %v, want ErrRefusedAddress", err)
	}
	if hits.Load() != 0 {
		t.Error("the request reached the proxy")
	}
	req, _ = http.NewRequestWithContext(t.Context(), http.MethodPost, "http://192.168.1.20/v1/chat/completions", strings.NewReader("{}"))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("a private address through the proxy: %v", err)
	}
	_ = resp.Body.Close()
	if hits.Load() != 1 {
		t.Error("a private address did not reach the proxy")
	}
}

func TestARedirectToAnotherServerIsNotFollowed(t *testing.T) {
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()

	openai, err := NewOpenAIModel(OpenAIConfig{BaseURL: srv.URL + "/v1", APIKey: "k", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	claude, err := NewAnthropicModel(AnthropicConfig{BaseURL: srv.URL, APIKey: "k", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	for name, m := range map[string]ChatModel{"openai": openai, "anthropic": claude} {
		_, err := m.Start("", nil).Send(t.Context(), Turn{Text: "hi"})
		var redirect *RedirectError
		if !errors.As(err, &redirect) || redirect.To != other.URL {
			t.Errorf("%s: send = %v, want a redirect to %s", name, err, other.URL)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("the other server got %d requests", hits.Load())
	}
}

func TestSameServer(t *testing.T) {
	for _, tc := range []struct {
		from, to string
		want     bool
	}{
		{"http://llm.example.com/v1", "http://llm.example.com/v2", true},
		{"http://llm.example.com/v1", "https://LLM.example.com/v1", true},
		{"https://llm.example.com/v1", "https://llm.example.com:443/v1", true},
		{"https://llm.example.com/v1", "http://llm.example.com/v1", false},
		{"http://localhost:11434/v1", "http://localhost:8000/v1", false},
		{"https://llm.example.com/v1", "https://example.com/v1", false},
	} {
		from, _ := url.Parse(tc.from)
		to, _ := url.Parse(tc.to)
		if got := sameServer(from, to); got != tc.want {
			t.Errorf("sameServer(%s, %s) = %v", tc.from, tc.to, got)
		}
	}
}

// A model saved for the machine under a container is reached the way it was found: directly, and never at a public address.
func TestTheDockerHostUsesNoProxyAndStaysNear(t *testing.T) {
	proxied, _ := url.Parse("http://192.0.2.1:3128")
	ordinary := errors.New("the ordinary dialler")
	base := &http.Transport{
		Proxy:       http.ProxyURL(proxied),
		DialContext: func(context.Context, string, string) (net.Conn, error) { return nil, ordinary },
	}
	keepDockerHostNear(base)
	for host, direct := range map[string]bool{"host.docker.internal": true, "Host.Docker.Internal.": true, "models.example.com": false, "host.docker.internal.example.com": false} {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+host+":11434/v1", http.NoBody)
		to, err := base.Proxy(req)
		if err != nil || (to == nil) != direct {
			t.Errorf("%s goes through %v, %v", host, to, err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		conn, err := base.DialContext(ctx, "tcp", host+":11434")
		if conn != nil || err == nil || errors.Is(err, ordinary) == direct {
			t.Errorf("%s dialled: %v", host, err)
		}
	}
}
