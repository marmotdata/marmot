package assistant

import (
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
)

// renamed is a scripted model with a name of its own, which reads only histories that begin with its own mark when mark is set, as models of two protocols read only their own.
type renamed struct {
	*llmtest.Scripted
	name, mark string
}

type markedChat struct {
	llm.Chat
	mark string
}

func (m *renamed) Name() string { return m.name }

func (m *renamed) Chat(scope, system string, tools []llm.ToolDef, history json.RawMessage) (llm.Chat, error) {
	if m.mark != "" && len(history) > 2 && !strings.HasPrefix(string(history), `{"`+m.mark+`"`) {
		return nil, llm.ErrForeignHistory
	}
	c, err := m.Scripted.Chat(scope, system, tools, history)
	return markedChat{Chat: c, mark: m.mark}, err
}

func (c markedChat) History() (json.RawMessage, error) {
	raw, err := c.Chat.History()
	if err != nil || c.mark == "" {
		return raw, err
	}
	return json.Marshal(map[string]json.RawMessage{c.mark: raw})
}

func (h *harness) use(m llm.ChatModel, connection string) {
	h.models.res = &modelconn.Resolved{Model: m, Connection: modelconn.Connection{ID: "id-" + connection, Name: connection, ContextTokens: 200_000}}
	h.models.err = nil
}

// stored counts what the assistant's tables hold.
func (h *harness) stored(t *testing.T) int {
	t.Helper()
	var n int
	if err := h.svc.store.db.QueryRow(t.Context(), `
		SELECT (SELECT COUNT(*) FROM assistant_conversations) + (SELECT COUNT(*) FROM assistant_messages) + (SELECT COUNT(*) FROM assistant_turns) +
			(SELECT COUNT(*) FROM assistant_actions) + (SELECT COUNT(*) FROM assistant_events)`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func messagesOf(t *testing.T, e *events, role string) []map[string]string {
	t.Helper()
	var out []map[string]string
	for i, name := range e.list {
		if m, ok := e.data[i].(*Message); ok && name == "message" && m.Role == role {
			b := map[string]string{}
			if err := json.Unmarshal(m.Body, &b); err != nil {
				t.Fatal(err)
			}
			out = append(out, b)
		}
	}
	return out
}

func TestWithNoModelAMessageIsRefusedAndNothingIsStored(t *testing.T) {
	h := newHarness(t, PlanLimits{}, answer("never"))
	h.models.res = nil
	for name, c := range map[string]struct {
		err    error
		want   error
		reason string
	}{
		"none connected":       {modelconn.ErrNoModel, ErrNoModel, ReasonNoModel},
		"none chosen":          {modelconn.ErrNoDefault, ErrNoDefault, ReasonNoDefault},
		"the default was gone": {modelconn.ErrNotFound, ErrNoDefault, ReasonNoDefault},
		"cannot be used":       {errors.New("decrypting the API key: http://10.0.0.7 sk-abc"), ErrUnavailable, ReasonUnavailable},
	} {
		h.models.err = c.err
		e := &events{}
		if err := h.svc.Send(t.Context(), h.alice, "", "who owns orders?", nil, e); !errors.Is(err, c.want) || strings.Contains(err.Error(), "10.0.0.7") {
			t.Errorf("%s: %v", name, err)
		}
		if len(e.list) != 0 {
			t.Errorf("%s: sent %v", name, e.list)
		}
		st, err := h.svc.Status(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if st.Available || st.Reason != c.reason || st.Model != "" || st.Connection != "" {
			t.Errorf("%s: status = %+v", name, st)
		}
	}
	if n := h.stored(t); n != 0 {
		t.Errorf("%d rows stored", n)
	}
	if _, _, err := h.svc.Conversations(t.Context(), h.alice.UserID, 10, 0); err != nil {
		t.Errorf("past conversations are still read: %v", err)
	}
}

func TestAMessageWithACredentialIsSentAndMarked(t *testing.T) {
	for text, secret := range map[string]string{
		"connect with postgres://postgres:postgres@db.internal:5432/orders please":   "postgres:postgres",
		"connect with postgres://admin:hunter2secret@db.internal:5432/orders please": "hunter2secret",
		"DB_PASSWORD=hunter2secret does not work":                                    "hunter2secret",
		"who owns the password reset service?":                                       "",
	} {
		h := newHarness(t, PlanLimits{}, answer("Hello."))
		e := &events{}
		if err := h.svc.Send(t.Context(), h.alice, "", text, nil, e); err != nil {
			t.Fatalf("%q: %v", text, err)
		}
		conv, err := h.svc.Conversation(t.Context(), h.alice.UserID, conversationID(t, e))
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Text       string `json:"text"`
			Credential bool   `json:"credential"`
		}
		if err := json.Unmarshal(conv.Messages[0].Body, &body); err != nil {
			t.Fatal(err)
		}
		// The password of a connection is taken out, and nothing else is
		want := llm.WithoutPasswords(text)
		if strings.Contains(text, "://") == (want == text) {
			t.Fatalf("%q became %q", text, want)
		}
		if body.Text != want || body.Credential != (secret != "") {
			t.Errorf("%q: stored %+v", text, body)
		}
		if len(h.model.Turns) == 0 {
			t.Fatalf("%q: nothing was sent", text)
		}
		sent := h.model.Turns[0].Text
		if !strings.Contains(sent, want) || strings.Contains(sent, "://") && strings.Contains(sent, secret) || strings.Contains(sent, "Never write one in your answer") != (secret != "") {
			t.Errorf("%q: the model was sent %s", text, sent)
		}
		// The list of past conversations shows titles, which may be read over a shoulder
		if secret != "" && strings.Contains(conv.Title, secret) {
			t.Errorf("the title is %q", conv.Title)
		}
		if err := h.svc.Rename(t.Context(), h.alice.UserID, conv.ID, "postgres://admin:hunter2secret@db/orders"); !errors.Is(err, ErrSecretRefused) {
			t.Errorf("as a title: %v", err)
		}
	}
}

// A conversation from before connections lost their password on the way in still holds one.
func TestAChangeNeverWritesDownACredentialFromAMessage(t *testing.T) {
	for _, secret := range []string{"Kestrel77blue", `Kes"trel77<b`, "Kestr\u00e9l77"} {
		change := calls(call("1", toolCallAPI, map[string]any{"operation": "postGlossary", "body": map[string]any{"name": "Shop login", "definition": "Sign in with " + secret}}))
		h := newHarness(t, PlanLimits{}, answer("Hello."), change, answer("I left it out."), answer("I left it out."))
		e := &events{}
		if err := h.svc.Send(t.Context(), h.alice, "", "hello", nil, e); err != nil {
			t.Fatal(err)
		}
		id := conversationID(t, e)
		old, _ := json.Marshal(map[string]any{"text": "postgres://app:" + secret + "@db.internal/shop", "credential": true}) //nolint:errchkjson // plain values
		if _, err := h.svc.store.db.Exec(t.Context(), `UPDATE assistant_messages SET body = $2 WHERE conversation_id::text = $1 AND role = 'user'`, id, old); err != nil {
			t.Fatal(err)
		}
		if err := h.svc.Send(t.Context(), h.alice, id, "write it down for the others", nil, e); err != nil {
			t.Fatal(err)
		}
		if a := e.last("action"); a != nil {
			t.Errorf("%s: a card was shown: %+v", secret, a)
		}
		if heard := h.model.Turns[2].Results[0].Content; !strings.Contains(heard, "from their message") || strings.Contains(heard, secret) {
			t.Errorf("%s: the model heard %q", secret, heard)
		}
	}
}

// A word such as password beside a value may be about a column or say where the password is kept, so such a change is shown on its card for the person to judge.
func TestAChangeThatOnlySoundsLikeACredentialIsOffered(t *testing.T) {
	for asked, definition := range map[string]string{
		"Describe orders: password: varchar(255), hashed":             "password is a varchar(255), hashed",
		"Note that the login is at secret: kv/data/warehouse/prod":    "The login is kept at kv/data/warehouse/prod",
		"existing_secret: orders-db-1 is what it uses, write it down": "Uses the Kubernetes secret orders-db-1",
	} {
		change := calls(call("1", toolCallAPI, map[string]any{"operation": "postGlossary", "body": map[string]any{"name": "Orders", "definition": definition}}))
		h := newHarness(t, PlanLimits{}, change, answer("It waits for you."), answer("It waits for you."))
		e := &events{}
		if err := h.svc.Send(t.Context(), h.alice, "", asked, nil, e); err != nil {
			t.Fatal(err)
		}
		if e.last("action") == nil {
			t.Errorf("%s: no card, the model heard %q", asked, h.model.Turns[1].Results[0].Content)
		}
	}
}

// The person did not write what their page shows, so a credential on it is taken out rather than the message refused.
func TestACredentialOnThePageNeverReachesTheModel(t *testing.T) {
	h := newHarness(t, PlanLimits{}, answer("It reads orders."))
	e := &events{}
	page := &PageContext{Path: "/query", Kind: "query editor", Title: "postgres://admin:hunter2secret@db/orders", Detail: "SELECT * FROM dblink('postgres://admin:hunter2secret@db/orders', 'select 1')"}
	if err := h.svc.Send(t.Context(), h.alice, "", "what does this query do?", page, e); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h.model.Turns[0].Text, "hunter2secret") {
		t.Errorf("the model read it: %s", h.model.Turns[0].Text)
	}
	d, err := h.svc.Conversation(t.Context(), h.alice.UserID, conversationID(t, e))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(d.Messages[0].Body), "hunter2secret") {
		t.Errorf("it was stored: %s", d.Messages[0].Body)
	}
}

// A search is escaped in the address, and any field can be cut in the middle of a password.
func TestNoPartOfAPagePassesOnAPassword(t *testing.T) {
	const address = "postgres://me:kestrel@db.internal/shop"
	long := strings.Repeat("x", maxPageField-20) + " " + address
	got := (&PageContext{Path: "/discover?q=" + url.QueryEscape(address), Title: long, Kind: address, ID: long, Detail: strings.Repeat("x", maxPageDetail-20) + " " + address}).clean()
	for _, s := range []string{got.Path, got.Title, got.Kind, got.ID, got.Detail} {
		if strings.Contains(s, "kest") {
			t.Errorf("it passed on %q", s[max(0, len(s)-80):])
		}
	}
	if !strings.HasPrefix(got.Path, "/discover?q=postgres") {
		t.Errorf("the search is gone: %q", got.Path)
	}
}

func TestAContextWindowTooSmallIsRefusedWithWhatToChange(t *testing.T) {
	h := newHarness(t, PlanLimits{}, answer("never"))
	h.models.res.Connection.Name, h.models.res.Connection.ContextTokens = "Local", 8000
	err := h.svc.Send(t.Context(), h.alice, "", "who owns orders?", nil, &events{})
	if !errors.Is(err, ErrContextTooSmall) || !strings.HasPrefix(err.Error(), "Model Local has a 8000-token context window") {
		t.Fatalf("err = %v", err)
	}
	if n := h.stored(t); n != 0 {
		t.Errorf("%d rows stored", n)
	}
}

// The smallest window a connection may be given has to hold the prompt and every tool, or no model that small could be used.
func TestTheSmallestWindowHoldsThePromptAndTheTools(t *testing.T) {
	_, ops, err := Operations()
	if err != nil {
		t.Fatal(err)
	}
	need := llm.EstimateTokens(systemPrompt(ops, bundledDocs(t), "https://marmot.example.com", ""), ownTools(ops))
	// The catalogue's tools are not loaded here; they are about 5,000 tokens
	if err := modelconn.CheckContext(modelconn.Connection{ContextTokens: llm.MinContextTokens}, need+5000); err != nil {
		t.Error(err)
	}
}

func TestAnAnswerSaysWhichModelGaveIt(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	h.use(&renamed{Scripted: &llmtest.Scripted{Replies: []any{answer("Hello.")}}, name: "gpt-oss"}, "Office server")
	e := &events{}
	if err := h.svc.Send(t.Context(), h.alice, "", "hi", nil, e); err != nil {
		t.Fatal(err)
	}
	turn, ok := e.last("turn").(map[string]string)
	if !ok || turn["model"] != "gpt-oss" || turn["connection"] != "Office server" || turn["id"] == "" {
		t.Errorf("turn = %v", turn)
	}
	if slices.Index(e.list, "turn") > slices.Index(e.list, "text") {
		t.Errorf("the model is named before its first words: %v", e.list)
	}
	said := messagesOf(t, e, "assistant")
	if len(said) != 1 || said[0]["model"] != "gpt-oss" || said[0]["connection"] != "Office server" || said[0]["text"] != "Hello." {
		t.Errorf("stored = %v", said)
	}
	var model, connID, connName string
	if err := h.svc.store.db.QueryRow(t.Context(), `SELECT model, connection_id, connection_name FROM assistant_turns`).Scan(&model, &connID, &connName); err != nil {
		t.Fatal(err)
	}
	if model != "gpt-oss" || connID != "id-Office server" || connName != "Office server" {
		t.Errorf("turn row = %q %q %q", model, connID, connName)
	}
	st, err := h.svc.Status(t.Context())
	if err != nil || !st.Available || st.Model != "gpt-oss" || st.Connection != "Office server" {
		t.Errorf("status = %+v, %v", st, err)
	}
}

// The person's decision never waits on a model: the change runs, and what came of it is kept for when there is one.
func TestAChangeIsStillMadeWhenTheModelHasGone(t *testing.T) {
	for code, err := range map[string]error{"no_model": modelconn.ErrNoModel, "no_default": modelconn.ErrNoDefault} {
		t.Run(code, func(t *testing.T) {
			h := newHarness(t, PlanLimits{},
				calls(call("c1", toolCallAPI, map[string]any{"operation": "postAssetsTagsID", "path_params": map[string]string{"id": "a1"}, "body": map[string]string{"tag": "pii"}})),
				func(turn llm.Turn) *llm.Reply {
					if len(turn.Results) != 1 || turn.Results[0].IsError || !strings.Contains(turn.Results[0].Content, "HTTP 200") {
						t.Errorf("results = %+v", turn.Results)
					}
					return answer("Orders is tagged.")
				},
			)
			e := &events{}
			if err := h.svc.Send(t.Context(), h.alice, "", "tag orders pii", nil, e); err != nil {
				t.Fatal(err)
			}
			a := pendingAction(t, e)
			had := h.models.res
			h.models.res, h.models.err = nil, err
			d := &events{}
			if err := h.svc.Decide(t.Context(), h.alice, a.ID, true, d); err != nil {
				t.Fatal(err)
			}
			if len(h.api.writes()) != 1 {
				t.Fatalf("writes = %+v", h.api.writes())
			}
			if got := messagesOf(t, d, "error"); len(got) != 1 || got[0]["code"] != code {
				t.Errorf("errors = %v", got)
			}
			if d.list[len(d.list)-1] != "done" {
				t.Errorf("events = %v", d.list)
			}
			h.models.res, h.models.err = had, nil
			if err := h.svc.Send(t.Context(), h.alice, a.ConversationID, "did it work?", nil, &events{}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAConversationCarriesOverToAModelThatCannotReadItsHistory(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	first := &llmtest.Scripted{Replies: []any{
		calls(call("c0", toolCallAPI, map[string]any{"operation": "getAssetsID", "path_params": map[string]string{"id": "a1"}})),
		answer("**Orders** is owned by the data team."),
		calls(call("c1", toolCallAPI, map[string]any{"operation": "postAssetsTagsID", "path_params": map[string]string{"id": "a1"}, "body": map[string]string{"tag": "pii"}})),
	}}
	h.use(&renamed{Scripted: first, name: "one", mark: "a"}, "One")
	e := &events{}
	h.clock = h.clock.Add(time.Second)
	if err := h.svc.Send(t.Context(), h.alice, "", "who owns orders?", nil, e); err != nil {
		t.Fatal(err)
	}
	id := conversationID(t, e)
	e = &events{}
	h.clock = h.clock.Add(time.Second)
	if err := h.svc.Send(t.Context(), h.alice, id, "tag it pii", nil, e); err != nil {
		t.Fatal(err)
	}
	a := pendingAction(t, e)

	// A model that fails before it answers loses nothing: the next message carries the conversation over again
	second := &llmtest.Scripted{Replies: []any{
		errors.New("connection reset"),
		answer("I tagged **orders** as pii."),
		answer("Any time."),
	}}
	h.use(&renamed{Scripted: second, name: "two", mark: "b"}, "Two")
	d := &events{}
	h.clock = h.clock.Add(time.Second)
	if err := h.svc.Decide(t.Context(), h.alice, a.ID, true, d); err != nil {
		t.Fatal(err)
	}
	if len(h.api.writes()) != 1 {
		t.Fatalf("writes = %+v", h.api.writes())
	}
	opening := second.Turns[0]
	for _, want := range []string{"who owns orders?", "owned by the data team", "Tag orders as pii (done)", "HTTP 200", "<data-"} {
		if !strings.Contains(opening.Text, want) {
			t.Errorf("the new model is not told %q:\n%s", want, opening.Text)
		}
	}
	if len(opening.Results) != 0 || len(second.Opened) > 2 {
		t.Errorf("it was sent another model's history: %s %+v", second.Opened, opening.Results)
	}
	notices := messagesOf(t, d, "notice")
	if len(notices) != 1 || notices[0]["text"] != movedNotice("Two", true, false) {
		t.Errorf("notices = %v", notices)
	}

	d = &events{}
	h.clock = h.clock.Add(time.Second)
	if err := h.svc.Send(t.Context(), h.alice, id, "ok", nil, d); err != nil {
		t.Fatal(err)
	}
	if again := second.Turns[1].Text; !strings.Contains(again, "who owns orders?") || !strings.HasSuffix(again, "\nok") {
		t.Errorf("the second try is told:\n%s", again)
	}
	if got := messagesOf(t, d, "notice"); len(got) != 0 {
		t.Errorf("the person is told once, not again: %v", got)
	}

	// From there it reads its own history
	d = &events{}
	h.clock = h.clock.Add(time.Second)
	if err := h.svc.Send(t.Context(), h.alice, id, "thanks", nil, d); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(second.Opened), `{"b": [{"Text"`) || strings.Contains(second.Turns[2].Text, "began on another model") || len(messagesOf(t, d, "notice")) != 0 {
		t.Errorf("carried over again: opened with %s\n%s\n%v", second.Opened, second.Turns[2].Text, d.list)
	}
}

// Two models of one protocol read the same history, which was checked against the Claude API with signed reasoning in it, so a change between them loses nothing. The person is still told, once, since the conversation may have gone to another provider.
func TestAnotherModelOfTheSameProtocolKeepsTheHistory(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	h.use(&renamed{Scripted: &llmtest.Scripted{Replies: []any{answer("Hello.")}}, name: "one"}, "One")
	e := &events{}
	h.clock = h.clock.Add(time.Second)
	if err := h.svc.Send(t.Context(), h.alice, "", "hi", nil, e); err != nil {
		t.Fatal(err)
	}
	id := conversationID(t, e)
	second := &llmtest.Scripted{Replies: []any{answer("Hello again.")}}
	h.use(&renamed{Scripted: second, name: "two"}, "Two")
	e = &events{}
	h.clock = h.clock.Add(time.Second)
	if err := h.svc.Send(t.Context(), h.alice, id, "hi again", nil, e); err != nil {
		t.Fatal(err)
	}
	if len(second.Opened) <= 2 || len(second.Turns) != 1 {
		t.Errorf("opened with %s, events %v", second.Opened, e.list)
	}
	if got := messagesOf(t, e, "notice"); len(got) != 1 || got[0]["text"] != movedNotice("Two", false, false) {
		t.Errorf("notices = %v", got)
	}

	// One whose server will not take it is given what the person can see instead, once
	third := &llmtest.Scripted{Replies: []any{errors.New("messages api: status 400 (request r): invalid signature"), answer("Hello from me.")}}
	h.use(&renamed{Scripted: third, name: "three"}, "Three")
	e = &events{}
	h.clock = h.clock.Add(time.Second)
	if err := h.svc.Send(t.Context(), h.alice, id, "still there?", nil, e); err != nil {
		t.Fatal(err)
	}
	if len(third.Turns) != 2 || !strings.Contains(third.Turns[1].Text, "Hello again.") || len(messagesOf(t, e, "notice")) != 1 || len(messagesOf(t, e, "error")) != 0 {
		t.Errorf("turns = %+v, events = %v", third.Turns, e.list)
	}
}

// The person is told each time the conversation moves to another connection, and not while it stays, whether or not the turns between were answered.
func TestEveryMoveToAnotherConnectionIsShown(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	id := ""
	at := h.clock
	for i, step := range []struct {
		conn, name string
		edited     bool
		reply      any
		want       string
	}{
		{"local", "Local", false, answer("Hello."), ""},
		{"local", "Local", false, answer("Hello."), ""},
		{"hosted", "Hosted", false, errors.New("connection reset"), movedNotice("Hosted", false, false)},
		{"hosted", "Hosted", false, answer("Hello."), ""},
		{"other", "Other", false, errors.New("connection reset"), movedNotice("Other", false, false)},
		{"local", "Local", false, answer("Hello."), movedNotice("Local", false, false)},
		{"local", "Local", true, answer("Hello."), movedNotice("Local", false, false)},
		{"local", "Local", true, answer("Hello."), ""},
	} {
		h.clock = h.clock.Add(time.Minute)
		if step.edited && step.want != "" {
			at = h.clock.Add(-time.Second)
		}
		conn := modelconn.Connection{ID: step.conn, Name: step.name, ContextTokens: 200_000, UpdatedAt: at}
		if !step.edited {
			conn.UpdatedAt = time.Time{}
		}
		h.models.res = &modelconn.Resolved{Model: &llmtest.Scripted{Replies: []any{step.reply}}, Connection: conn}
		e := &events{}
		if err := h.svc.Send(t.Context(), h.alice, id, "thanks", nil, e); err != nil {
			t.Fatal(err)
		}
		if id == "" {
			id = conversationID(t, e)
		}
		got := messagesOf(t, e, "notice")
		if step.want == "" && len(got) != 0 || step.want != "" && (len(got) != 1 || got[0]["text"] != step.want) {
			t.Errorf("step %d on %s: notices = %v, want %q", i, step.name, got, step.want)
		}
	}
	d, err := h.svc.Conversation(t.Context(), h.alice.UserID, id)
	if err != nil {
		t.Fatal(err)
	}
	stored := 0
	for _, m := range d.Messages {
		if m.Role == "notice" {
			stored++
		}
	}
	if stored != 4 {
		t.Errorf("%d notices are stored, want 4", stored)
	}
}

// A model in the configuration has no time of its last edit, so a restart that points it elsewhere is known by its address.
func TestAConfiguredModelThatMovedIsShown(t *testing.T) {
	h := newHarness(t, PlanLimits{})
	id := ""
	for i, step := range []struct {
		protocol modelconn.Protocol
		url      string
		want     bool
	}{
		{modelconn.ProtocolOpenAI, "http://localhost:11434/v1", false},
		{modelconn.ProtocolOpenAI, "http://localhost:11434/v1", false},
		{modelconn.ProtocolOpenAI, "https://models.example.com/v1", true},
		{modelconn.ProtocolOpenAI, "https://models.example.com/v1", false},
		{modelconn.ProtocolAnthropic, "https://models.example.com/v1", true},
	} {
		h.clock = h.clock.Add(time.Minute)
		conn := modelconn.Connection{ID: "config:local", Name: "Local", Protocol: step.protocol, BaseURL: step.url, ContextTokens: 200_000, ReadOnly: true}
		h.models.res = &modelconn.Resolved{Model: &llmtest.Scripted{Replies: []any{answer("Hello.")}}, Connection: conn}
		e := &events{}
		if err := h.svc.Send(t.Context(), h.alice, id, "thanks", nil, e); err != nil {
			t.Fatal(err)
		}
		if id == "" {
			id = conversationID(t, e)
		}
		got := messagesOf(t, e, "notice")
		if !step.want && len(got) != 0 || step.want && (len(got) != 1 || got[0]["text"] != movedNotice("Local", false, false)) {
			t.Errorf("step %d at %s: notices = %v, want one: %v", i, step.url, got, step.want)
		}
	}
	var stored int
	if err := h.svc.store.db.QueryRow(t.Context(), `SELECT COUNT(*) FROM assistant_turns WHERE connection_id LIKE '%example%' OR connection_id LIKE '%localhost%'`).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("%d turns keep the address, %v", stored, err)
	}
}
