//go:build e2e

package slack

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
)

// These tests need no stack: GOWORK=off go test -tags e2e ./fakes/slack/

// recorder is a testing.TB that keeps what fails instead of failing.
type recorder struct {
	testing.TB
	errs chan string
}

func (r *recorder) Errorf(format string, args ...any) { r.errs <- fmt.Sprintf(format, args...) }

// client reaches the workspace the way Marmot does, by what Env says.
func client(t *testing.T, s *Slack) *http.Client {
	t.Helper()
	env := map[string]string{}
	for _, kv := range s.Env {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	to, err := url.Parse(env["HTTPS_PROXY"])
	if err != nil {
		t.Fatal(err)
	}
	pem, err := os.ReadFile(env["SSL_CERT_FILE"])
	if err != nil {
		t.Fatal(err)
	}
	trusted := x509.NewCertPool()
	trusted.AppendCertsFromPEM(pem)
	transport := &http.Transport{Proxy: http.ProxyURL(to), TLSClientConfig: &tls.Config{RootCAs: trusted}}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}
}

func call(t *testing.T, c *http.Client, token, method, body string) map[string]any {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, "https://slack.com/api/"+method, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	return out
}

func TestShowsMessagesAsTheyAreNow(t *testing.T) {
	s := Start(t, map[string]string{"C1": "data-help"})
	c := client(t, s)
	root := s.Write("USAM", "C1", "", "the counter looks wrong")
	posted := call(t, c, BotToken, "chat.postMessage", `{"channel":"C1","thread_ts":"`+root.TS+`","text":"Looking"}`)
	call(t, c, BotToken, "chat.update", `{"channel":"C1","ts":"`+posted["ts"].(string)+`","text":"It is at 2","blocks":[{"type":"actions","elements":[{"type":"button","action_id":"m:1","text":{"type":"plain_text","text":"Approve"}}]}]}`)
	got := s.Shown("C1")
	if len(got) != 2 || got[0].Text != root.Text || got[1].Text != "It is at 2" || got[1].Thread != root.TS {
		t.Fatalf("the channel shows %+v", got)
	}
	if b, ok := got[1].Button("Approve"); !ok || b.ID != "m:1" {
		t.Errorf("the message's button is %+v", got[1].Buttons)
	}
	if direct := call(t, c, BotToken, "chat.postMessage", `{"channel":"UALICE","text":"Hello"}`); direct["channel"] != "DALICE" || len(s.Shown("DALICE")) != 1 {
		t.Errorf("a message to a person went to %v", direct["channel"])
	}
	if replies := call(t, c, BotToken, "conversations.replies?channel=C1&ts="+root.TS, "")["messages"].([]any); len(replies) != 2 {
		t.Errorf("the thread has %d messages, want 2", len(replies))
	}
	if refused := call(t, c, AppToken, "chat.postMessage", `{"channel":"C1","text":"no"}`); refused["error"] != "invalid_auth" {
		t.Errorf("posting with the app-level token answered %v", refused)
	}
}

// What Slack would refuse is refused, and an answer to a press takes the place of the message only when it says so.
func TestRefusesWhatSlackWould(t *testing.T) {
	s := Start(t, map[string]string{"C1": "data-help"})
	c := client(t, s)
	for body, want := range map[string]string{
		`{"channel":"C2","text":"Hello"}`:                              "channel_not_found",
		`{"channel":"C1","text":"Hello","blocks":[{"type":"button"}]}`: "invalid_blocks",
	} {
		if got := call(t, c, BotToken, "chat.postMessage", body); got["ok"] != false || got["error"] != want {
			t.Errorf("posting %s answered %v, want %s", body, got, want)
		}
	}
	if n := len(s.Shown("C1")) + len(s.Shown("C2")); n != 0 {
		t.Errorf("%d refused messages are shown", n)
	}

	ts := call(t, c, BotToken, "chat.postMessage", `{"channel":"C1","text":"May I?"}`)["ts"].(string)
	press := func(body string) {
		t.Helper()
		resp, err := c.Post("https://hooks.slack.com/respond/UALICE/C1/"+ts, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s answered %d", body, resp.StatusCode)
		}
	}
	press(`{"text":"Not yours","replace_original":false}`)
	if m, told := s.Shown("C1"), s.Told("UALICE"); m[0].Text != "May I?" || len(told) != 1 || told[0] != "Not yours" {
		t.Errorf("a private answer left %+v and told alice %q", m, told)
	}
	press(`{"text":"Done","replace_original":true}`)
	if m, told := s.Shown("C1"), s.Told("UALICE"); len(m) != 1 || m[0].Text != "Done" || m[0].Answer == nil || m[0].Answer.Text != "Done" || len(told) != 1 {
		t.Errorf("an answer in place of the message left %+v and told alice %q", m, told)
	}
	call(t, c, BotToken, "chat.update", `{"channel":"C1","ts":"`+ts+`","text":"Later"}`)
	if m := s.Shown("C1")[0]; m.Text != "Later" || m.Answer.Text != "Done" {
		t.Errorf("an edit after the answer left %q and the answer %q", m.Text, m.Answer.Text)
	}
}

// A host that is not Slack's is refused and fails the test, so a mistake in a test cannot reach anyone.
func TestReachesNothingElse(t *testing.T) {
	r := &recorder{TB: t, errs: make(chan string, 1)}
	c := client(t, Start(r, nil))
	if resp, err := c.Get("https://example.com/"); err == nil {
		resp.Body.Close()
		t.Fatal("another host was reached")
	}
	if said := <-r.errs; !strings.Contains(said, "example.com") {
		t.Errorf("the failure is %q", said)
	}
}
