//go:build e2e

// Package proxy proves the shared HTTPS proxy fails closed: a request no test mapped gets 599 whether it is HTTP or HTTPS, never reaches the host it names, and a client that does not trust the test CA cannot complete a handshake, so the proxy is intercepting rather than tunnelling.
package proxy

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// canaryHost resolves, inside the proxy container only, to the proxy itself (proxy.sh adds it with --add-host), so anything the proxy forwarded to it would arrive as a second request in the proxy's own journal.
const canaryHost = "e2e-canary.test"

// canaryPort is the port WireMock listens on inside its container.
const canaryPort = 8080

// count returns how many requests with this exact path the proxy has seen.
func count(t *testing.T, p *harness.Proxy, path string) int {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"url": path})
	resp, err := http.Post(p.URL+"/__admin/requests/count", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("counting requests: %v", err)
	}
	defer resp.Body.Close()
	var out struct {
		Count int `json:"count"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decoding the request count: %v", err)
	}
	return out.Count
}

func client(t *testing.T, p *harness.Proxy, trustTestCA bool) *http.Client {
	t.Helper()
	pu, _ := url.Parse(p.URL)
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if trustTestCA {
		pem, err := os.ReadFile(p.CAFile)
		if err != nil {
			t.Fatalf("reading the test CA: %v", err)
		}
		pool.AppendCertsFromPEM(pem)
	}
	return &http.Client{
		Timeout:   20 * time.Second,
		Transport: &http.Transport{Proxy: http.ProxyURL(pu), TLSClientConfig: &tls.Config{RootCAs: pool}},
	}
}

func addMapping(t *testing.T, p *harness.Proxy, m map[string]any) {
	t.Helper()
	body, _ := json.Marshal(m)
	resp, err := http.Post(p.URL+"/__admin/mappings", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("adding a mapping: %v", err)
	}
	defer resp.Body.Close()
	var created struct {
		ID string `json:"id"`
	}
	if resp.StatusCode != http.StatusCreated || json.NewDecoder(resp.Body).Decode(&created) != nil || created.ID == "" {
		t.Fatalf("adding a mapping: status %d", resp.StatusCode)
	}
	t.Cleanup(func() {
		req, _ := http.NewRequest(http.MethodDelete, p.URL+"/__admin/mappings/"+created.ID, nil)
		if r, err := http.DefaultClient.Do(req); err == nil {
			r.Body.Close()
		}
	})
}

func TestProxyFailsClosed(t *testing.T) {
	p := harness.NewProxy(t)
	run := time.Now().UnixNano()
	control, landed, leak := fmt.Sprintf("/control-%d", run), fmt.Sprintf("/landed-%d", run), fmt.Sprintf("/leak-%d", run)
	host := map[string]any{"equalTo": canaryHost}

	// Positive control: a mapping that deliberately forwards to the canary (the proxy itself), added straight through the admin API because harness Load refuses forwarding mappings. If the forwarded request does not land, the leak checks below would prove nothing.
	addMapping(t, p, map[string]any{
		"priority": 1,
		"request":  map[string]any{"method": "GET", "host": host, "urlPathPattern": control + "/.*"},
		"response": map[string]any{"proxyBaseUrl": fmt.Sprintf("http://%s:%d", canaryHost, canaryPort), "proxyUrlPrefixToRemove": control},
	})
	addMapping(t, p, map[string]any{
		"priority": 1,
		"request":  map[string]any{"method": "GET", "host": host, "urlPath": landed},
		"response": map[string]any{"status": 200, "body": "landed"},
	})

	trusting := client(t, p, true)
	r, err := trusting.Get(fmt.Sprintf("http://%s:%d%s%s", canaryHost, canaryPort, control, landed))
	if err != nil {
		t.Fatalf("control request: %v", err)
	}
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != http.StatusOK || string(b) != "landed" || count(t, p, landed) != 1 {
		t.Fatalf("control request through the proxy got %d %q and %d forwarded request(s) landed; forwarding must work when asked for, or the leak checks mean nothing", r.StatusCode, b, count(t, p, landed))
	}

	// An unmapped request to the canary over plain HTTP: 599, and only the one request in the journal, so it was not forwarded.
	r, err = trusting.Get(fmt.Sprintf("http://%s:%d%s", canaryHost, canaryPort, leak))
	if err != nil {
		t.Fatalf("GET the canary through the proxy: %v", err)
	}
	r.Body.Close()
	if r.StatusCode != 599 {
		t.Errorf("unmapped canary request: status %d, want 599", r.StatusCode)
	}
	if n := count(t, p, leak); n != 1 {
		t.Errorf("the proxy saw %d requests for %s, want 1: it forwarded an unmapped request", n, leak)
	}

	// Unmapped requests to real hosts over HTTPS and HTTP: each must get the catch-all's 599.
	for _, u := range []string{
		"https://api.github.com/zen",
		"https://slack.com/api/auth.test",
		"http://example.invalid/anything",
	} {
		r, err := trusting.Get(u)
		if err != nil {
			t.Errorf("GET %s through the proxy: %v", u, err)
			continue
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != 599 {
			t.Errorf("GET %s: status %d, want 599 from the catch-all: %s", u, r.StatusCode, b)
		}
	}
	if got := p.Unmatched(t, "api.github.com", "slack.com"); len(got) != 2 {
		t.Errorf("the journal shows %d catch-all hits for api.github.com and slack.com, want 2: %v", len(got), got)
	}

	// A client that trusts only the system roots must fail the handshake: the proxy signs with the test CA instead of tunnelling to the real host.
	if r, err := client(t, p, false).Get("https://api.github.com/zen"); err == nil {
		r.Body.Close()
		t.Errorf("a client without the test CA completed a TLS handshake through the proxy (status %d)", r.StatusCode)
	}
}
