package converse

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/slack"
)

// describes is a model asking to change the description of the asset a1.
func describes(text string) *llm.Reply {
	in, _ := json.Marshal(map[string]any{"operation": "putAssetsID", "path_params": map[string]string{"id": "a1"}, "body": map[string]string{"description": text}})
	return &llm.Reply{Calls: []llm.ToolCall{{ID: "c1", Name: "call_api", Input: in}}, Stop: llm.StopToolUse}
}

func asking(t *testing.T, replies ...any) *world {
	t.Helper()
	w := newWorld(t, replies...)
	w.api.get["/api/v1/assets/a1"] = `{"id":"a1","name":"orders","description":"Old words."}`
	return w
}

func TestAChangeIsApprovedInADirectMessage(t *testing.T) {
	w := asking(t, describes("Every order."), says("I described orders."))
	w.say(w.dm("alice", "Describe orders"))
	card := w.card("change")
	assert.Contains(t, card.Body, "Every order.")
	assert.Contains(t, card.Body, "PUT /api/v1/assets/a1")
	assert.Empty(t, w.api.writes(), "nothing before it is approved")

	assert.Empty(t, w.pressed("alice", "Approve").Reply)
	writes := w.api.writes()
	require.Len(t, writes, 1)
	assert.Equal(t, "/api/v1/assets/a1", writes[0].path)
	assert.JSONEq(t, `{"description":"Every order."}`, writes[0].body)
	assert.Equal(t, w.people["alice"].ID, writes[0].principal.ID())
	assert.Contains(t, w.card("change").Body, "Done.")
	id, _ := w.button("Approve")
	assert.Empty(t, id)
	assert.Contains(t, w.last(), "I described orders.")
	assert.Equal(t, 1, w.conversations())
}

func TestAChangeIsCancelled(t *testing.T) {
	w := asking(t, describes("Every order."), says("Left as it is."))
	w.say(w.dm("alice", "Describe orders"))
	assert.Empty(t, w.pressed("alice", "Cancel").Reply)
	assert.Empty(t, w.api.writes())
	assert.Contains(t, w.card("change").Body, "Nothing changed")
}

func TestAChangeTooLongToShowIsNotApprovedHere(t *testing.T) {
	w := asking(t, describes(strings.Repeat("A long description. ", 200)))
	w.say(w.dm("alice", "Describe orders"))
	assert.Contains(t, w.card("change").Body, "too long to show here in full")
	assert.Contains(t, w.card("change").URL, "/?ask=")
	id, _ := w.button("Approve")
	assert.Empty(t, id)
	id, _ = w.button("Cancel")
	assert.NotEmpty(t, id)
}

func TestInAChannelAChangeIsOnlyCancelled(t *testing.T) {
	w := asking(t, describes("Every order."), says("Left as it is."))
	w.answersIn("C1", "alice", "bob")
	w.say(w.mention("alice", "C1", "T1", "Describe orders"))
	_, on := w.button("Approve")
	assert.Equal(t, "dm-alice", on.ChannelID, "it is only offered to her alone")
	assert.Contains(t, w.card("change").Body, sentToYou)
	assert.Equal(t, notYours, w.pressed("bob", "Cancel").Reply)
	assert.Empty(t, w.pressed("alice", "Cancel").Reply)
	assert.Contains(t, w.card("change").Body, "Nothing changed")
	for _, c := range w.platform.Calls() {
		if c.Op == "send" && c.To.ChannelID != "dm-alice" {
			assert.Equal(t, chat.Target{ChannelID: "C1", ThreadID: "T1"}, c.To)
		}
	}

	// A button that approves does so nowhere but in a direct message, whoever made it
	b := newButton(w.conn, pressApprove, "t c a ", "", w.people["alice"].ID, time.Now().Add(time.Hour))
	require.NoError(t, w.svc.store.keep(w.ctx, []*button{b}))
	assert.Contains(t, w.press("alice", b.id, chat.Ref{ChannelID: "C1", MessageID: "m"}).Reply, "direct message")
	assert.Empty(t, w.api.writes())
}

func TestACardOutlivesNeitherItsAudienceNorItsConversation(t *testing.T) {
	w := asking(t, describes("Every order."))
	w.person("ada", "admin")
	w.answersIn("C1", "ada")
	w.say(w.mention("ada", "C1", "T1", "Describe orders"))
	w.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual')`, w.team, w.people["alice"].ID)
	assert.Equal(t, pressedLate, w.pressed("ada", "Cancel").Reply)
	assert.Len(t, w.model.Turns, 1, "nothing more was read into the channel")
}

func TestAButtonIsPressedOnce(t *testing.T) {
	w := asking(t, describes("Every order."), says("Done that."))
	w.say(w.dm("alice", "Describe orders"))
	approve, on := w.button("Approve")
	stop, _ := w.button("Cancel")
	assert.Equal(t, notYours, w.press("bob", approve, on).Reply)
	assert.Contains(t, w.press("mallory", approve, on).Reply, "/marmot link")
	assert.Empty(t, w.press("alice", approve, on).Reply)
	assert.Equal(t, pressedLate, w.press("alice", approve, on).Reply)
	assert.Equal(t, pressedLate, w.press("alice", stop, on).Reply)
	assert.Equal(t, pressedLate, w.press("alice", "NOSUCHBUTTON", on).Reply)
	assert.Len(t, w.api.writes(), 1)
}

func TestAPressWaitsForTheTurnItsCardCameWith(t *testing.T) {
	w := asking(t, describes("Every order."), says("Done that."))
	w.say(w.dm("alice", "Describe orders"))
	id, on := w.button("Approve")
	w.exec(`UPDATE chat_threads SET locked_until = NOW() + INTERVAL '1 hour'`)
	w.svc.pressWait = pressAgain
	assert.Contains(t, w.press("alice", id, on).Reply, "still working")
	assert.Empty(t, w.api.writes())
	w.exec(`UPDATE chat_threads SET locked_until = NOW() + INTERVAL '300 milliseconds'`)
	w.svc.pressWait = 10 * time.Second
	assert.Empty(t, w.press("alice", id, on).Reply)
	assert.Len(t, w.api.writes(), 1)
}

func TestAButtonThatWaitedTooLong(t *testing.T) {
	w := asking(t, describes("Every order."))
	w.say(w.dm("alice", "Describe orders"))
	w.svc.now = func() time.Time { return time.Now().Add(30 * 24 * time.Hour) }
	assert.Equal(t, pressElapsed, w.pressed("alice", "Approve").Reply)
	assert.Empty(t, w.api.writes())
}

func TestApprovingFromChatIsSwitchedOff(t *testing.T) {
	w := asking(t, describes("Every order."), says("ok"))
	w.say(w.dm("alice", "Describe orders"))
	_, err := w.bots.SetApproveFromChat(w.ctx, false, w.people["alice"].ID)
	require.NoError(t, err)
	assert.Empty(t, w.pressed("alice", "Approve").Reply)
	assert.Empty(t, w.api.writes())
	assert.Contains(t, w.card("change").Body, "switched off")
	id, _ := w.button("Approve")
	assert.Empty(t, id)
	assert.Empty(t, w.pressed("alice", "Cancel").Reply, "it can still be turned down")
	assert.Contains(t, w.card("change").Body, "Nothing changed")
}

func TestWritingOnClosesAChange(t *testing.T) {
	w := asking(t, describes("Every order."), says("Hello."))
	w.say(w.dm("alice", "Describe orders"))
	w.say(w.dm("alice", "hello"))
	assert.Contains(t, w.card("change").Body, "went on without it")
	id, _ := w.button("Approve")
	assert.Empty(t, id)
}

func TestAChangeIsShownAsItIs(t *testing.T) {
	for in, want := range map[string]string{
		"plain":                   "`plain`",
		"zero\u200bwidth":         `\u200b`,
		"turned\u202eround":       `\u202e`,
		"with ` a tick":           `\x60`,
		"a\ttab":                  `a\ttab`,
		"":                        `""`,
		"two\nlines":              "```\ntwo\nlines\n```",
		"```\nout\n```\n**bold**": `\x60\x60\x60`,
	} {
		assert.Contains(t, exactly(in), want, "%q", in)
		assert.NotContains(t, exactly(in), "\u202e")
	}
	assert.Equal(t, "`a`: `1`\n`b`: `\"true\"`\n`c`: `true`\n`d`: `null`", values(json.RawMessage(`{"c":true,"a":1,"b":"true","d":null}`)))
	assert.Contains(t, values(json.RawMessage(`{"n":12345678901234567890}`)), "12345678901234567890")
}

func TestCardsOfAnAnswer(t *testing.T) {
	limits := (&slack.Client{}).Limits()
	var rows [][]string
	for i := range 50 {
		rows = append(rows, []string{fmt.Sprint(i), strings.Repeat("wide ", 40)})
	}
	body, err := json.Marshal(map[string]any{"source": "shop", "columns": []string{"id", "note"}, "rows": rows, "row_count": 120, "basis": "Covers only rows where status is *paid*."})
	require.NoError(t, err)
	out, ok := queryCard(limits, root, root+"/?ask=1", body)
	require.True(t, ok)
	require.NoError(t, chat.Fit(limits, out))
	assert.NotEmpty(t, out.Card.Table.Rows)
	assert.Equal(t, 120, out.Card.Table.More+len(out.Card.Table.Rows))
	assert.Contains(t, chat.Visible(out.Card.Body, root), "*paid*", "read as text")
	_, ok = queryCard(limits, root, "", json.RawMessage(`{"columns":["a"],"superseded":true}`))
	assert.False(t, ok)

	var items []map[string]string
	for i := range 200 {
		items = append(items, map[string]string{"name": fmt.Sprintf("table_%d [x](https://evil.example)", i), "type": "Table", "href": fmt.Sprintf("/discover/%d", i)})
	}
	body, err = json.Marshal(map[string]any{"items": items})
	require.NoError(t, err)
	out, ok = itemsCard(limits, root, root+"/?ask=1", body)
	require.True(t, ok)
	require.NoError(t, chat.Fit(limits, out))
	assert.Contains(t, out.Card.Body, root+"/discover/0")
	assert.Contains(t, out.Card.Body, "more in Marmot")
	for _, b := range chat.Parse(out.Card.Body, chat.ParseOptions{LinkBase: root}) {
		for _, s := range b.Spans {
			assert.NotContains(t, s.URL, "evil")
		}
	}

	out, ok = pageCard(limits, root, json.RawMessage(`{"path":"/plugins","label":"Plugins"}`))
	require.True(t, ok)
	assert.Equal(t, root+"/plugins", out.Card.URL)
	out, _ = pageCard(limits, root, json.RawMessage(`{"path":"//evil.example","label":"x"}`))
	assert.True(t, strings.HasPrefix(out.Card.URL, root+"/"), "a page is always under Marmot's own address")
	_, ok = pageCard(limits, root, json.RawMessage(`{"path":"https://evil.example","label":"x"}`))
	assert.False(t, ok)
}

func TestASummaryATitleCutsIsShownInFull(t *testing.T) {
	l := chat.Limits{Text: 4000, Title: 40, Body: 3000, Card: 4000, Buttons: 5, ButtonLabel: 40, ButtonBytes: 64}
	shown := func(title string) (chat.Outgoing, []*button) {
		return changeView{title: title, full: "the plan", note: "Approve it?", approve: &button{id: "a"}}.message(l, "")
	}
	long := "Scale web to 3 " + strings.Repeat("and more ", 10) + "and delete the database"
	out, used := shown(long)
	require.Len(t, used, 1)
	assert.Contains(t, out.Card.Body, "and delete the database")
	assert.Contains(t, out.Card.Body, "the plan")

	out, _ = shown("Scale\tweb")
	assert.Contains(t, out.Card.Body, `Scale\tweb`, "what a title alters is shown as it is too")
	out, _ = shown("Scale web")
	assert.NotContains(t, out.Card.Body, "Scale web")

	// What does not fit even so is not approved here
	out, used = shown(strings.Repeat("a long summary ", 300))
	assert.Empty(t, used)
	assert.Contains(t, out.Card.Body, tooLong)
}

func TestAChangeNobodyApprovedIsNotCalledApproved(t *testing.T) {
	for _, rule := range []string{actions.RuleNone, actions.RuleEarlier} {
		p := &actions.Proposal{Status: actions.StatusSucceeded, ApprovalRule: rule}
		assert.Equal(t, "It needed no approval. Done.", outcome(p, true))
		assert.Equal(t, "It needed no approval. Done.", bareOutcome(p, time.Now()))
	}
}
