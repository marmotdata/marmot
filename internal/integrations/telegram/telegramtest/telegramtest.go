// Package telegramtest is a fake Telegram Bot API for tests. It follows the public documentation: updates are kept until a poll confirms them, one poll may be open at a time, HTML is read strictly and what Telegram's apps make live by themselves is reported as an entity.
package telegramtest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"
)

// Token is the bot's token, and BotID and Username who it is.
const (
	Token          = "4242:TEST-token_abcdefghijklmnop"
	BotID    int64 = 4242
	Username       = "marmot_test_bot"
)

// Message is a message of the bot as a chat shows it.
type Message struct {
	ID       int64
	ChatID   int64
	ThreadID int64
	ReplyTo  int64
	// HTML is what was sent, and Text what a reader sees.
	HTML     string
	Text     string
	Entities []Entity
	Buttons  [][]Button
	Edits    int
}

// Button is a button under a message.
type Button struct {
	Text  string `json:"text"`
	URL   string `json:"url"`
	Data  string `json:"callback_data"`
	Style string `json:"style"`
}

// Notice is an answer to a press.
type Notice struct {
	ID    string `json:"callback_query_id"`
	Text  string `json:"text"`
	Alert bool   `json:"show_alert"`
}

// Failure is an answer in place of a method's own.
type Failure struct {
	Status      int
	Description string
	RetryAfter  int
	MigrateTo   int64
	// Raw is sent as it is in place of a Telegram answer.
	Raw string
	// Drop closes the connection.
	Drop bool
}

// Server is the fake. Its fields may be set before the first request.
type Server struct {
	*httptest.Server
	// Webhook is what getWebhookInfo reports. A poll fails while it is set.
	Webhook string
	// ReadsAll and NoGroups are the bot's settings.
	ReadsAll, NoGroups bool

	mu       sync.Mutex
	changed  chan struct{}
	updates  []map[string]any
	updateID int64
	nextID   int64
	polling  bool
	polls    []Poll
	messages []*Message
	notices  []Notice
	commands []string
	fail     map[string][]Failure
	calls    map[string]int
	blocked  map[int64]bool
}

// Poll is one call of getUpdates.
type Poll struct {
	Offset  int64    `json:"offset"`
	Limit   int      `json:"limit"`
	Timeout int      `json:"timeout"`
	Allowed []string `json:"allowed_updates"`
	At      time.Time
}

// New starts a fake that is closed with the test.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{changed: make(chan struct{}), updateID: 1000, nextID: 100, fail: map[string][]Failure{}, calls: map[string]int{}, blocked: map[int64]bool{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(func() {
		s.CloseClientConnections()
		s.Close()
	})
	return s
}

// Fail makes the next calls of a method fail.
func (s *Server) Fail(method string, f ...Failure) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail[method] = append(s.fail[method], f...)
}

// Block makes a person's private chat refuse the bot, as it does before they open it.
func (s *Server) Block(userID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.blocked[userID] = true
}

// Update queues an update and returns its number.
func (s *Server) Update(u map[string]any) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updateID++
	u["update_id"] = s.updateID
	s.updates = append(s.updates, u)
	close(s.changed)
	s.changed = make(chan struct{})
	return s.updateID
}

// Renumber makes the next update's number n, as Telegram does after a week without one.
func (s *Server) Renumber(n int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.updateID = n - 1
}

// User is a person as Telegram describes them.
func User(id int64, name string) map[string]any {
	return map[string]any{"id": id, "is_bot": false, "first_name": name}
}

// Bot is the bot itself.
func Bot() map[string]any {
	return map[string]any{"id": BotID, "is_bot": true, "first_name": "Marmot", "username": Username}
}

// NewMessage makes a message with the entities Telegram would find in it. A chat id below zero is a supergroup's.
func (s *Server) NewMessage(chatID int64, from map[string]any, text string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	room := map[string]any{"id": chatID, "type": "private"}
	if chatID < 0 {
		room = map[string]any{"id": chatID, "type": "supergroup", "title": "Data team"}
	}
	m := map[string]any{"message_id": s.nextID, "from": from, "chat": room, "date": time.Now().Unix()}
	if text != "" {
		m["text"] = text
		if e := Detect(text, nil); len(e) > 0 {
			m["entities"] = e
		}
	}
	return m
}

// Say queues a message and returns its id.
func (s *Server) Say(chatID int64, from map[string]any, text string, with ...func(map[string]any)) int64 {
	m := s.NewMessage(chatID, from, text)
	for _, f := range with {
		f(m)
	}
	s.Update(map[string]any{"message": m})
	id, _ := m["message_id"].(int64)
	return id
}

// With sets a field of a message.
func With(field string, value any) func(map[string]any) {
	return func(m map[string]any) { m[field] = value }
}

// Press queues a press on the button with data.
func (s *Server) Press(id string, from map[string]any, on Message, data string) {
	kind := "private"
	if on.ChatID < 0 {
		kind = "supergroup"
	}
	s.Update(map[string]any{"callback_query": map[string]any{"id": id, "from": from, "data": data, "message": map[string]any{"message_id": on.ID, "date": 0, "chat": map[string]any{"id": on.ChatID, "type": kind}}}})
}

// Messages returns what the bot's messages in a chat show now.
func (s *Server) Messages(chatID int64) []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Message
	for _, m := range s.messages {
		if m.ChatID == chatID {
			out = append(out, *m)
		}
	}
	return out
}

// Notices returns the answers to presses so far.
func (s *Server) Notices() []Notice {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.notices)
}

// Polls returns the polls so far.
func (s *Server) Polls() []Poll {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.polls)
}

// Pending is how many updates are not confirmed yet.
func (s *Server) Pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.updates)
}

// Calls is how often a method was called.
func (s *Server) Calls(method string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[method]
}

// Commands returns the commands the bot put in its menu.
func (s *Server) Commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.commands)
}

func reply(w http.ResponseWriter, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result}) // a client that went away has nothing to be told
}

func refuse(w http.ResponseWriter, f Failure) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(f.Status)
	params := map[string]any{}
	if f.RetryAfter > 0 {
		params["retry_after"] = f.RetryAfter
	}
	if f.MigrateTo != 0 {
		params["migrate_to_chat_id"] = f.MigrateTo
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": f.Status, "description": f.Description, "parameters": params}) // as above
}

func bad(format string, args ...any) *Failure {
	return &Failure{Status: http.StatusBadRequest, Description: "Bad Request: " + fmt.Sprintf(format, args...)}
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	method, ok := strings.CutPrefix(r.URL.Path, "/bot"+Token+"/")
	if !ok {
		refuse(w, Failure{Status: http.StatusUnauthorized, Description: "Unauthorized"})
		return
	}
	body, _ := io.ReadAll(r.Body) // a client that went away has nothing to be answered
	s.mu.Lock()
	s.calls[method]++
	var failure *Failure
	if q := s.fail[method]; len(q) > 0 {
		failure, s.fail[method] = &q[0], q[1:]
	}
	s.mu.Unlock()
	if failure != nil {
		switch {
		case failure.Drop:
			panic(http.ErrAbortHandler)
		case failure.Raw != "":
			w.WriteHeader(failure.Status)
			_, _ = io.WriteString(w, failure.Raw) // as above
		default:
			refuse(w, *failure)
		}
		return
	}
	if method == "getUpdates" {
		s.getUpdates(w, r, body)
		return
	}
	s.mu.Lock()
	result, f := s.answer(method, body)
	s.mu.Unlock()
	if f != nil {
		refuse(w, *f)
		return
	}
	reply(w, result)
}

func (s *Server) getUpdates(w http.ResponseWriter, r *http.Request, body []byte) {
	p := Poll{At: time.Now()}
	if json.Unmarshal(body, &p) != nil {
		refuse(w, *bad("can't parse the request"))
		return
	}
	s.mu.Lock()
	if s.Webhook != "" || s.polling {
		words := "Conflict: terminated by other getUpdates request; make sure that only one bot instance is running"
		if s.Webhook != "" {
			words = "Conflict: can't use getUpdates method while webhook is active; use deleteWebhook to delete the webhook first"
		}
		s.mu.Unlock()
		refuse(w, Failure{Status: http.StatusConflict, Description: words})
		return
	}
	s.polling = true
	s.polls = append(s.polls, p)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.polling = false
		s.mu.Unlock()
	}()
	deadline := time.After(time.Duration(p.Timeout) * time.Second)
	for {
		s.mu.Lock()
		if p.Offset > 0 {
			s.updates = slices.DeleteFunc(s.updates, func(u map[string]any) bool {
				id, _ := u["update_id"].(int64)
				return id < p.Offset
			})
		}
		out := slices.Clone(s.updates[:min(len(s.updates), max(p.Limit, 1))])
		changed := s.changed
		s.mu.Unlock()
		if len(out) > 0 {
			reply(w, out)
			return
		}
		select {
		case <-changed:
		case <-deadline:
			reply(w, []any{})
			return
		case <-r.Context().Done():
			return
		}
	}
}

func (s *Server) answer(method string, body []byte) (any, *Failure) {
	switch method {
	case "getMe":
		b := Bot()
		b["can_join_groups"], b["can_read_all_group_messages"] = !s.NoGroups, s.ReadsAll
		return b, nil
	case "getWebhookInfo":
		return map[string]any{"url": s.Webhook, "pending_update_count": 0}, nil
	case "setMyCommands":
		var in struct {
			Commands []struct {
				Command     string `json:"command"`
				Description string `json:"description"`
			} `json:"commands"`
		}
		if json.Unmarshal(body, &in) != nil {
			return nil, bad("can't parse the request")
		}
		s.commands = nil
		for _, c := range in.Commands {
			if c.Command != strings.ToLower(c.Command) || len(c.Command) > 32 || c.Description == "" || len(c.Description) > 256 {
				return nil, bad("BOT_COMMAND_INVALID")
			}
			s.commands = append(s.commands, c.Command)
		}
		return true, nil
	case "answerCallbackQuery":
		var n Notice
		if json.Unmarshal(body, &n) != nil || n.ID == "" {
			return nil, bad("query is too old and response timeout expired or query ID is invalid")
		}
		if len([]rune(n.Text)) > 200 {
			return nil, bad("MESSAGE_TOO_LONG")
		}
		s.notices = append(s.notices, n)
		return true, nil
	case "sendMessage", "editMessageText":
		return s.write(method, body)
	case "deleteMessage":
		var in struct {
			ChatID    int64 `json:"chat_id"`
			MessageID int64 `json:"message_id"`
		}
		if json.Unmarshal(body, &in) != nil {
			return nil, bad("can't parse the request")
		}
		for i, m := range s.messages {
			if m.ChatID == in.ChatID && m.ID == in.MessageID {
				s.messages = slices.Delete(s.messages, i, i+1)
				return true, nil
			}
		}
		return nil, bad("message to delete not found")
	}
	return nil, &Failure{Status: http.StatusNotFound, Description: "Not Found"}
}

type writing struct {
	ChatID    int64  `json:"chat_id"`
	MessageID int64  `json:"message_id"`
	ThreadID  int64  `json:"message_thread_id"`
	Text      string `json:"text"`
	ParseMode string `json:"parse_mode"`
	Preview   struct {
		Disabled bool `json:"is_disabled"`
	} `json:"link_preview_options"`
	Reply *struct {
		MessageID int64 `json:"message_id"`
	} `json:"reply_parameters"`
	Markup *struct {
		Rows [][]Button `json:"inline_keyboard"`
	} `json:"reply_markup"`
}

func (s *Server) write(method string, body []byte) (any, *Failure) {
	var in writing
	if err := json.Unmarshal(body, &in); err != nil {
		return nil, bad("can't parse the request")
	}
	if in.ParseMode != "HTML" || !in.Preview.Disabled {
		return nil, bad("the fake takes HTML without a link preview only")
	}
	if s.blocked[in.ChatID] {
		return nil, &Failure{Status: http.StatusForbidden, Description: "Forbidden: bot can't initiate conversation with a user"}
	}
	text, entities, err := ReadHTML(in.Text)
	if err != nil {
		return nil, bad("can't parse entities: %v", err)
	}
	if strings.TrimSpace(text) == "" {
		return nil, bad("message text is empty")
	}
	if len(utf16.Encode([]rune(text))) > 4096 {
		return nil, bad("message is too long")
	}
	var rows [][]Button
	if in.Markup != nil {
		rows = in.Markup.Rows
	}
	for _, row := range rows {
		for _, b := range row {
			if b.Text == "" || (b.URL == "") == (b.Data == "") {
				return nil, bad("can't parse inline keyboard button")
			}
			if len(b.Data) > 64 {
				return nil, bad("BUTTON_DATA_INVALID")
			}
			if b.URL != "" && !linkTaken(b.URL) {
				return nil, bad("inline keyboard button URL '%s' is invalid: Wrong HTTP URL", b.URL)
			}
		}
	}
	entities = append(entities, Detect(text, entities)...)
	if method == "sendMessage" {
		s.nextID++
		m := &Message{ID: s.nextID, ChatID: in.ChatID, ThreadID: in.ThreadID, HTML: in.Text, Text: text, Entities: entities, Buttons: rows}
		if in.Reply != nil {
			m.ReplyTo = in.Reply.MessageID
		}
		s.messages = append(s.messages, m)
		return map[string]any{"message_id": m.ID}, nil
	}
	for _, m := range s.messages {
		if m.ChatID != in.ChatID || m.ID != in.MessageID {
			continue
		}
		if m.HTML == in.Text && len(m.Buttons) == len(rows) && fmt.Sprint(m.Buttons) == fmt.Sprint(rows) {
			return nil, bad("message is not modified: specified new message content and reply markup are exactly the same as a current content and reply markup of the message")
		}
		m.HTML, m.Text, m.Entities, m.Buttons = in.Text, text, entities, rows
		m.Edits++
		return map[string]any{"message_id": m.ID}, nil
	}
	return nil, bad("message to edit not found")
}
