//go:build e2e

// Package slack is a Slack workspace for tests of Marmot's Slack app. A Marmot started with Env takes it for slack.com: it is an HTTPS proxy that answers for Slack's hosts itself, with a certificate Marmot is told to trust, and passes nothing on. It keeps each channel's messages as Slack would show them and tells Marmot over Socket Mode what people write, type and press.
package slack

import (
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The workspace, the bot and the tokens the bot is connected with.
const (
	Workspace = "T1"
	Bot       = "UBOT"
	BotToken  = "xoxb-e2e"
	AppToken  = "xapp-e2e"
)

// Slack's hosts, all of which this server is.
const (
	apiHost    = "slack.com"
	hookHost   = "hooks.slack.com"
	socketHost = "wss-primary.slack.com"
)

// patience is how long Marmot may take to open its connection.
const patience = 30 * time.Second

// ackWithin is how long Marmot may take to acknowledge what it is sent: the three seconds after which Slack gives up, and as many again for a busy test machine.
const ackWithin = 3*time.Second + 3*time.Second

// blockTypes are the blocks Slack takes in a message.
var blockTypes = []string{"actions", "context", "context_actions", "divider", "file", "header", "image", "input", "markdown", "rich_text", "section", "table", "video"}

// Slack is a workspace.
type Slack struct {
	t testing.TB
	// Env is what makes a Marmot take this for Slack.
	Env []string

	mu       sync.Mutex
	channels map[string]string
	messages []Message
	private  []Private
	socket   *socket
	acks     map[string]chan json.RawMessage
	echoes   sync.WaitGroup
	n        int
	began    int64
}

// Message is a message as it is shown now. Channel is a person's ID with D for U in their direct messages with the bot.
type Message struct {
	Channel, Thread, TS, User, Text string
	Buttons                         []Button
	// Answer is the message as an answer to a press that took its place left it, whatever was edited since.
	Answer *Message
	// Raw is what Marmot sent, with its blocks.
	Raw string
}

// Button is a button of a message. One that opens a page has a URL.
type Button struct {
	Label, ID, URL string
}

// Button returns the button with a label.
func (m Message) Button(label string) (Button, bool) {
	i := slices.IndexFunc(m.Buttons, func(b Button) bool { return b.Label == label })
	if i < 0 {
		return Button{}, false
	}
	return m.Buttons[i], true
}

// Private is something only one person is shown: the answer to a command they typed or a button they pressed.
type Private struct {
	User, Text string
}

// Start runs a workspace with channels, each an ID and a name, until the test ends.
func Start(t testing.TB, channels map[string]string) *Slack {
	t.Helper()
	s := &Slack{t: t, channels: channels, acks: map[string]chan json.RawMessage{}, began: time.Now().Unix()}
	mux := http.NewServeMux()
	mux.HandleFunc(apiHost+"/api/{method}", s.api)
	mux.HandleFunc("POST "+hookHost+"/respond/{user}/{channel}/{ts}", s.respond)
	mux.HandleFunc(socketHost+"/", s.connect)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("Marmot asked Slack for %s %s%s, which the fake does not have", r.Method, r.Host, r.URL.Path)
		http.NotFound(w, r)
	})
	inside := httptest.NewUnstartedServer(mux)
	cert := certificate(t, apiHost, hookHost, socketHost)
	inside.TLS = cert.config
	inside.StartTLS()
	outside := httptest.NewServer(&proxy{t: t, to: inside.Listener.Addr().String(), hosts: []string{apiHost, hookHost, socketHost}})
	t.Cleanup(func() {
		s.mu.Lock()
		if s.socket != nil {
			_ = s.socket.conn.Close()
		}
		s.mu.Unlock()
		s.echoes.Wait()
		inside.CloseClientConnections()
		inside.Close()
		outside.CloseClientConnections()
		outside.Close()
	})
	trusted := filepath.Join(t.TempDir(), "slack.pem")
	if err := os.WriteFile(trusted, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.der}), 0o600); err != nil {
		t.Fatal(err)
	}
	// SSL_CERT_DIR is a folder without certificates, so that no other host would be trusted even if it were reached.
	s.Env = []string{"HTTPS_PROXY=" + outside.URL, "HTTP_PROXY=" + outside.URL, "NO_PROXY=127.0.0.1,localhost", "SSL_CERT_FILE=" + trusted, "SSL_CERT_DIR=" + t.TempDir()}
	return s
}

// api answers Slack's Web API.
func (s *Slack) api(w http.ResponseWriter, r *http.Request) {
	method := r.PathValue("method")
	token := BotToken
	if method == "apps.connections.open" {
		token = AppToken
	}
	if r.Header.Get("Authorization") != "Bearer "+token {
		answer(w, map[string]any{"ok": false, "error": "invalid_auth"})
		return
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		s.t.Errorf("reading what Marmot sent to %s: %v", method, err)
	}
	var in sent
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			s.t.Errorf("Marmot sent %s something that is not JSON: %v", method, err)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q := r.URL.Query()
	switch method {
	case "auth.test":
		answer(w, map[string]any{"ok": true, "team": "Example", "team_id": Workspace, "user": "marmot", "user_id": Bot, "bot_id": "B1"})
	case "apps.connections.open":
		answer(w, map[string]any{"ok": true, "url": "wss://" + socketHost + "/link/?ticket=e2e"})
	case "users.conversations":
		list := []map[string]any{}
		for id, name := range s.channels {
			list = append(list, map[string]any{"id": id, "name": name, "is_ext_shared": false})
		}
		answer(w, map[string]any{"ok": true, "channels": list})
	case "conversations.info":
		if s.channels[q.Get("channel")] == "" {
			answer(w, map[string]any{"ok": false, "error": "channel_not_found"})
			return
		}
		answer(w, map[string]any{"ok": true, "channel": map[string]any{"id": q.Get("channel"), "is_ext_shared": false}})
	case "conversations.replies":
		if !s.has(q.Get("channel")) {
			answer(w, map[string]any{"ok": false, "error": "channel_not_found"})
			return
		}
		answer(w, map[string]any{"ok": true, "messages": s.replies(q.Get("channel"), q.Get("ts"), q.Get("oldest"), q.Get("latest"))})
	case "users.info":
		answer(w, map[string]any{"ok": true, "user": map[string]any{"id": q.Get("user"), "profile": map[string]any{"display_name": name(q.Get("user"))}}})
	case "chat.postMessage":
		channel := in.Channel
		if rest, person := strings.CutPrefix(channel, "U"); person {
			channel = "D" + rest
		}
		if refusal := s.refusal(channel, in); refusal != "" {
			answer(w, map[string]any{"ok": false, "error": refusal})
			return
		}
		m := Message{Channel: channel, Thread: in.Thread, TS: s.next(), User: Bot, Text: in.Text, Buttons: in.buttons(), Raw: string(raw)}
		s.messages = append(s.messages, m)
		s.echo(m)
		answer(w, map[string]any{"ok": true, "channel": m.Channel, "ts": m.TS})
	case "chat.update", "chat.delete":
		if refusal := s.refusal(in.Channel, in); refusal != "" {
			answer(w, map[string]any{"ok": false, "error": refusal})
			return
		}
		i := slices.IndexFunc(s.messages, func(m Message) bool { return m.Channel == in.Channel && m.TS == in.TS && m.User == Bot })
		switch {
		case i < 0:
			answer(w, map[string]any{"ok": false, "error": "message_not_found"})
			return
		case method == "chat.delete":
			s.messages = slices.Delete(s.messages, i, i+1)
		default:
			s.messages[i].Text, s.messages[i].Buttons, s.messages[i].Raw = in.Text, in.buttons(), string(raw)
		}
		answer(w, map[string]any{"ok": true, "channel": in.Channel, "ts": in.TS})
	default:
		s.t.Errorf("Marmot called %s, which the fake does not have", method)
		answer(w, map[string]any{"ok": false, "error": "unknown_method"})
	}
}

// has reports whether there is a channel with an ID. Everyone has direct messages with the bot.
func (s *Slack) has(channel string) bool {
	return s.channels[channel] != "" || strings.HasPrefix(channel, "D")
}

// refusal is the error Slack answers a message with, and empty for one it takes.
func (s *Slack) refusal(channel string, m sent) string {
	switch {
	case !s.has(channel):
		return "channel_not_found"
	case m.unknownBlock():
		return "invalid_blocks"
	}
	return ""
}

// echo tells Marmot of its own message in someone's direct messages, as Slack does, so that a Marmot that answered itself would be seen to. s.mu is held.
func (s *Slack) echo(m Message) {
	c := s.socket
	if c == nil || !strings.HasPrefix(m.Channel, "D") {
		return
	}
	event := map[string]any{"type": "message", "channel_type": "im", "channel": m.Channel, "user": m.User, "bot_id": "B1", "team": Workspace, "ts": m.TS, "text": m.Text}
	if m.Thread != "" {
		event["thread_ts"] = m.Thread
	}
	s.echoes.Go(func() {
		if _, err := s.send(c, "events_api", callback(event)); err != nil && !errors.Is(err, errGone) {
			s.t.Errorf("telling Marmot of its own message: %v", err)
		}
	})
}

// callback is the payload that carries an event.
func callback(event map[string]any) map[string]any {
	return map[string]any{
		"type": "event_callback", "team_id": Workspace, "event_id": fmt.Sprintf("Ev%v", event["ts"]), "event": event,
		"authorizations": []map[string]any{{"team_id": Workspace, "user_id": Bot, "is_bot": true}},
	}
}

// sent is what Marmot posts.
type sent struct {
	Channel string `json:"channel"`
	Thread  string `json:"thread_ts"`
	TS      string `json:"ts"`
	Text    string `json:"text"`
	// Replace is only in the answer to a press.
	Replace bool `json:"replace_original"`
	Blocks  []struct {
		Type     string `json:"type"`
		Elements []struct {
			Type     string `json:"type"`
			ActionID string `json:"action_id"`
			URL      string `json:"url"`
			// Text is an object in a button and a string elsewhere.
			Text json.RawMessage `json:"text"`
		} `json:"elements"`
	} `json:"blocks"`
}

func (m sent) unknownBlock() bool {
	for _, b := range m.Blocks {
		if !slices.Contains(blockTypes, b.Type) {
			return true
		}
	}
	return false
}

func (m sent) buttons() []Button {
	var out []Button
	for _, b := range m.Blocks {
		for _, e := range b.Elements {
			if e.Type != "button" {
				continue
			}
			var label struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(e.Text, &label) // a button without a label has none, which a test looking for it will see
			out = append(out, Button{Label: label.Text, ID: e.ActionID, URL: e.URL})
		}
	}
	return out
}

func answer(w http.ResponseWriter, body map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

// name is what a person is called: UALICE is alice.
func name(user string) string { return strings.ToLower(strings.TrimPrefix(user, "U")) }

// next is the time of the next message, which is also its ID.
func (s *Slack) next() string {
	s.n++
	return fmt.Sprintf("%d.%06d", s.began, s.n)
}

func (s *Slack) replies(channel, thread, oldest, latest string) []map[string]any {
	out := []map[string]any{}
	for _, m := range s.messages {
		// Times of one workspace are all as long as each other, so they compare as text.
		if m.Channel != channel || (m.TS != thread && m.Thread != thread) || (oldest != "" && m.TS <= oldest) || (latest != "" && m.TS >= latest) {
			continue
		}
		shown := map[string]any{"type": "message", "ts": m.TS, "thread_ts": thread, "user": m.User, "team": Workspace, "text": m.Text}
		if m.User == Bot {
			shown["bot_id"] = "B1"
		}
		out = append(out, shown)
	}
	return out
}

// Shown are a channel's messages, oldest first, as they are now.
func (s *Slack) Shown(channel string) []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Message
	for _, m := range s.messages {
		if m.Channel == channel {
			out = append(out, m)
		}
	}
	return out
}

// Told is what only user was shown, oldest first.
func (s *Slack) Told(user string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, p := range s.private {
		if p.User == user {
			out = append(out, p.Text)
		}
	}
	return out
}

// respond takes the answer to a press, which either takes the place of the message with the button or is shown to whoever pressed it.
func (s *Slack) respond(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(r.Body)
	var in sent
	if err == nil {
		err = json.Unmarshal(raw, &in)
	}
	if err != nil {
		s.t.Errorf("Marmot answered a press with something that is not JSON: %v", err)
	}
	if in.unknownBlock() {
		http.Error(w, "invalid_blocks", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !in.Replace {
		s.private = append(s.private, Private{User: r.PathValue("user"), Text: in.Text})
		answer(w, map[string]any{"ok": true})
		return
	}
	i := slices.IndexFunc(s.messages, func(m Message) bool {
		return m.Channel == r.PathValue("channel") && m.TS == r.PathValue("ts") && m.User == Bot
	})
	if i < 0 {
		http.Error(w, "message_not_found", http.StatusNotFound)
		return
	}
	m := s.messages[i]
	m.Text, m.Buttons, m.Raw, m.Answer = in.Text, in.buttons(), string(raw), nil
	left := m
	m.Answer = &left
	s.messages[i] = m
	answer(w, map[string]any{"ok": true})
}

// Write has a person write in a channel or a thread and returns the message. As in Slack, Marmot is told only of a direct message and of one that mentions the bot as <@UBOT>.
func (s *Slack) Write(user, channel, thread, text string) Message {
	s.t.Helper()
	s.mu.Lock()
	m := Message{Channel: channel, Thread: thread, TS: s.next(), User: user, Text: text}
	s.messages = append(s.messages, m)
	s.mu.Unlock()
	event := map[string]any{"channel": channel, "user": user, "team": Workspace, "ts": m.TS, "text": text}
	switch {
	case strings.HasPrefix(channel, "D"):
		event["type"], event["channel_type"] = "message", "im"
	case strings.Contains(text, "<@"+Bot+">"):
		event["type"] = "app_mention"
	default:
		return m
	}
	if thread != "" {
		event["thread_ts"] = thread
	}
	s.deliver("events_api", callback(event))
	return m
}

// Type has a person type a slash command, such as /marmot help, in their direct messages with the bot, and returns the answer only they see.
func (s *Slack) Type(user, command string) string {
	s.t.Helper()
	name, text, _ := strings.Cut(command, " ")
	reply := s.deliver("slash_commands", map[string]any{
		"command": name, "text": text, "user_id": user, "user_name": strings.ToLower(user[1:]), "team_id": Workspace, "team_domain": "example",
		"channel_id": "D" + user[1:], "trigger_id": fmt.Sprintf("tr-%d", time.Now().UnixNano()), "response_url": "https://" + hookHost + "/respond/" + user + "/D" + user[1:] + "/none",
	})
	var said sent
	if len(reply) > 0 {
		if err := json.Unmarshal(reply, &said); err != nil {
			s.t.Errorf("Marmot answered %s with something that cannot be read: %v", name, err)
		}
	}
	return said.Text
}

// Press has a person press a button of a message. Slack shows a button to whoever can see the message, and Marmot has to know who may press it.
func (s *Slack) Press(user string, m Message, label string) {
	s.t.Helper()
	b, ok := m.Button(label)
	if !ok {
		s.t.Fatalf("the message has no button %q: %s", label, m.Raw)
	}
	s.deliver("interactive", map[string]any{
		"type": "block_actions", "user": map[string]any{"id": user, "username": name(user), "name": name(user), "team_id": Workspace}, "team": map[string]any{"id": Workspace, "domain": "example"},
		"container": map[string]any{"type": "message", "message_ts": m.TS, "channel_id": m.Channel, "thread_ts": m.Thread, "is_ephemeral": false},
		"actions":   []map[string]any{{"type": "button", "action_id": b.ID, "action_ts": fmt.Sprintf("%d.0", time.Now().UnixNano())}}, "response_url": "https://" + hookHost + "/respond/" + user + "/" + m.Channel + "/" + m.TS,
	})
}
