//go:build e2e

// Package chat takes Marmot's Slack app through a day's use on a Slack that is not one (fakes/slack): accounts are linked, a question is answered in a direct message and in a thread, someone approves a change of their own, and a change an agent asks for is refused to the person who may not approve it, claimed in a channel, approved by the pipeline's owner and undone. A question in a channel is answered with no more than the channel's team may see. The answers are scripted (fakes/model) and the agent's change is made by the test plugin faketools, which keeps a counter in a file.
//
// It starts its own Marmot, since the way to the fake is in the process's environment and a bot is heard by one Marmot only.
package chat

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/fakes/model"
	"github.com/marmotdata/marmot/test/e2e/fakes/slack"
	"github.com/marmotdata/marmot/test/e2e/harness"
)

var fx = &harness.Fixture{Dir: filepath.Join(harness.Root(), "suites", "chat"), Project: harness.ProjectName("suite-chat")}

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// patience is longer than any pause of Marmot's own between an event and its answer.
const patience = time.Minute

// The people of the workspace. Olive is the admin, who owns the counter, alice has an agent that may ask for changes to it and sam has no account in Marmot.
const (
	olive, alice, sam = "UOLIVE", "UALICE", "USAM"
	oliveDM, aliceDM  = "DOLIVE", "DALICE"
	channel           = "C1"
	// changes is where the team hears of changes that wait.
	changes = "C2"
)

// office is what every subtest shares.
type office struct {
	slack *slack.Slack
	model *model.Model
	admin *harness.Client
	alice *harness.Person
	file  string
}

func TestSlack(t *testing.T) {
	o := open(t)
	for _, step := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"a question in a direct message", o.question},
		{"a mention in a thread", o.mention},
		{"a change asked for in chat", o.ownChange},
		{"a change by an agent that the owner approves and undoes", o.agentChange},
		{"a question in the channel about what its team may not see", o.beyondTeam},
	} {
		// Each goes on from the one before.
		if !t.Run(step.name, step.run) {
			return
		}
	}
}

func open(t *testing.T) *office {
	target := harness.LoadTarget(t)
	harness.RequireLocal(t, target)
	fx.Up(t)
	o := &office{slack: slack.Start(t, map[string]string{channel: "data-help", changes: "data-changes"}), file: filepath.Join(t.TempDir(), "counter")}
	if err := os.WriteFile(o.file, []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	models := model.Start(t)
	o.model = models.Model("talker")
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for _, c := range []string{channel, changes, oliveDM, aliceDM} {
			for _, m := range o.slack.Shown(c) {
				t.Logf("%s, %s: %s", c, m.User, m.Text)
			}
		}
		if sent := o.model.Sent(); len(sent) > 0 {
			t.Logf("the model was last told: %.2000s", sent[len(sent)-1].Told())
		}
	})
	o.admin = startMarmot(t, target.Bin, append(o.slack.Env, "MARMOT_PLUGINS_DIR="+filepath.Join(filepath.Dir(target.Bin), "plugins"), "MARMOT_PLUGINS_ALLOWED_FILE_PATHS="+o.file)...)

	// Only admins may use the source of a pipeline until someone lets others.
	o.admin.JSON(t, http.MethodPost, "/api/v1/roles", map[string]any{"name": "analyst", "description": "May query", "permission_keys": []string{"assets:query"}}, http.StatusOK, nil)
	o.alice = o.admin.NewPerson(t, "alice", "user", "analyst")
	var conn struct {
		ID string `json:"id"`
	}
	o.admin.JSON(t, http.MethodPost, "/api/v1/models", map[string]any{"name": "talker", "protocol": "openai", "base_url": models.URL, "location": "local", "model": "talker", "context_tokens": 200000, "api_key": "a-key"}, http.StatusCreated, &conn)
	o.admin.JSON(t, http.MethodPut, "/api/v1/models/defaults", map[string]string{"chat_model_id": conn.ID, "tasks_model_id": conn.ID}, http.StatusOK, nil)
	counter := o.admin.CreatePipeline(t, "counter", "faketools", map[string]any{"state_file": o.file})
	o.admin.JSON(t, http.MethodPut, "/api/v1/pipeline-tools/"+counter.ID, map[string]any{"tools": []string{"put_count"}, "triggers": map[string]any{}}, http.StatusOK, nil)
	harness.Until(t, 90*time.Second, "the runner taking put_count", func() bool {
		var now struct {
			Tools []struct {
				Name    string `json:"name"`
				Serving bool   `json:"serving"`
			} `json:"tools"`
		}
		o.admin.JSON(t, http.MethodGet, "/api/v1/pipeline-tools/"+counter.ID, nil, http.StatusOK, &now)
		for _, tool := range now.Tools {
			if tool.Name == "put_count" {
				return tool.Serving
			}
		}
		return false
	})

	o.admin.JSON(t, http.MethodPost, "/api/v1/assets", map[string]any{"name": "orders", "type": "Table", "providers": []string{"PostgreSQL"}, "description": "One row for each basket paid for"}, http.StatusCreated, nil)

	var bot struct {
		ID string `json:"id"`
	}
	o.admin.JSON(t, http.MethodPost, "/api/v1/chat/connections", map[string]string{"provider": "slack", "bot_token": slack.BotToken, "app_token": slack.AppToken}, http.StatusCreated, &bot)
	o.link(t, o.admin, olive)
	o.link(t, o.alice.Client, alice)
	// Ben may see what is in the catalog and not how it gets there, so the team he and alice are in may not read about pipeline runs.
	o.admin.JSON(t, http.MethodPost, "/api/v1/roles", map[string]any{"name": "visitor", "description": "May look around", "permission_keys": []string{"assets:view", "glossary:view", "teams:view"}}, http.StatusOK, nil)
	ben := o.admin.NewPerson(t, "ben", "visitor")
	o.admin.JSON(t, http.MethodPost, "/api/v1/runs/start", map[string]any{"pipeline_name": "winter-stocktake", "source_name": "e2e"}, http.StatusOK, nil)
	var team struct {
		ID string `json:"id"`
	}
	o.admin.JSON(t, http.MethodPost, "/api/v1/teams", map[string]string{"name": "Data"}, http.StatusCreated, &team)
	for _, id := range []string{o.alice.ID, ben.ID} {
		if r := o.admin.Do(t, http.MethodPost, "/api/v1/teams/"+team.ID+"/members", map[string]string{"user_id": id, "role": "member"}); r.Status >= http.StatusMultipleChoices {
			t.Fatalf("adding someone to the team: %d %s", r.Status, r.Body)
		}
	}
	o.admin.JSON(t, http.MethodPost, "/api/v1/teams/"+team.ID+"/chat-destinations", map[string]any{"connection_id": bot.ID, "channel_id": channel, "answers": true}, http.StatusCreated, nil)
	o.admin.JSON(t, http.MethodPost, "/api/v1/teams/"+team.ID+"/chat-destinations", map[string]any{"connection_id": bot.ID, "channel_id": changes, "events": []string{"task_proposal"}}, http.StatusCreated, nil)
	return o
}

// link links someone's Slack account as people do, by typing the code Marmot gives them.
func (o *office) link(t *testing.T, c *harness.Client, user string) {
	t.Helper()
	var code struct {
		Command string `json:"command"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/chat/links/code", map[string]string{"provider": "slack"}, http.StatusCreated, &code)
	if said := o.slack.Type(user, code.Command); !strings.HasPrefix(said, "Linked to Marmot user ") {
		t.Fatalf("%s typed the code and was told %q", user, said)
	}
	if said := o.slack.Type(user, code.Command); strings.HasPrefix(said, "Linked to") {
		t.Fatalf("a code worked twice for %s: %q", user, said)
	}
}

// sees waits for a message from Marmot in a channel that holds text, and returns it.
func (o *office) sees(t *testing.T, channel, text string) slack.Message {
	t.Helper()
	var found slack.Message
	harness.Until(t, patience, "a message in "+channel+" with "+text, func() bool {
		for _, m := range o.slack.Shown(channel) {
			if m.User == slack.Bot && strings.Contains(m.Text, text) {
				found = m
				return true
			}
		}
		return false
	})
	return found
}

// said waits until Marmot has written want messages in a channel and fails when there are more, so that nothing is said twice. It returns them.
func (o *office) said(t *testing.T, channel string, want int) []slack.Message {
	t.Helper()
	var out []slack.Message
	harness.Until(t, patience, fmt.Sprintf("%d messages from Marmot in %s", want, channel), func() bool {
		out = slices.DeleteFunc(o.slack.Shown(channel), func(m slack.Message) bool { return m.User != slack.Bot })
		return len(out) >= want
	})
	if len(out) != want {
		t.Fatalf("Marmot has written %d messages in %s, want %d: %+v", len(out), channel, want, out)
	}
	return out
}

func (o *office) holds(t *testing.T, want string) {
	t.Helper()
	got, err := os.ReadFile(o.file)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("the counter is %s, want %s", got, want)
	}
}

func (o *office) question(t *testing.T) {
	o.model.Script(model.Use("search", map[string]any{"query": "orders"}), model.Say("Each row of orders is a basket paid for."))
	o.slack.Write(alice, aliceDM, "", "what is in the orders table?")
	o.sees(t, aliceDM, "Each row of orders is a basket paid for.")
	sent := o.model.Sent()
	if len(sent) != 2 || !strings.Contains(sent[0].Told(), "what is in the orders table?") || !strings.Contains(sent[1].Told(), "One row for each basket paid for") {
		t.Fatalf("the model was asked %d times, or without the question or what the catalog has", len(sent))
	}

	// Sam has linked no account, so is told how to and reaches no model.
	o.slack.Write(sam, "DSAM", "", "what is in the orders table?")
	m := o.sees(t, "DSAM", "")
	if b, ok := m.Button("Get a code"); !ok || !strings.HasSuffix(b.URL, "/account/chat?link=slack") {
		t.Errorf("sam is not shown how to link an account: %s", m.Raw)
	}
	if n := len(o.model.Sent()); n != 2 {
		t.Fatalf("someone without an account reached the model: %d requests", n)
	}
}

func (o *office) mention(t *testing.T) {
	root := o.slack.Write(sam, channel, "", "The shelf in Leeds holds 7 boxes, not 2.")
	o.slack.Write(sam, channel, root.TS, "I counted twice.")
	before := len(o.model.Sent())
	o.model.Script(model.Use("search", map[string]any{"query": "shelf"}), model.Say("Sam counted 7 boxes in Leeds."))
	o.slack.Write(alice, channel, root.TS, "<@"+slack.Bot+"> what did sam count?")
	if m := o.sees(t, channel, "Sam counted 7 boxes in Leeds."); m.Thread != root.TS {
		t.Errorf("the answer is in the thread %q, want %q", m.Thread, root.TS)
	}
	sent := o.model.Sent()[before:]
	if len(sent) != 2 || !strings.Contains(sent[0].Everything(), "holds 7 boxes") || !strings.Contains(sent[0].Everything(), "I counted twice.") {
		t.Fatalf("the model was asked %d times, or without what the thread says", len(sent))
	}
	o.said(t, channel, 1)
}

// refuses has someone press Approve where it does nothing, such as on a message that was sent to someone else, and waits for them to be told why nothing happens. Slack passes on whatever a person's app sends, so Marmot takes nobody's word for a button being theirs.
func (o *office) refuses(t *testing.T, user string, m slack.Message, why string) {
	t.Helper()
	o.slack.Press(user, m, "Approve")
	harness.Until(t, patience, user+" being told: "+why, func() bool {
		return strings.Contains(strings.Join(o.slack.Told(user), "\n"), why)
	})
}

// Why a press does nothing.
const (
	notTheirs = "Only the person this was shown to can press that."
	spent     = "That button no longer does anything."
)

// approves has someone press Approve and waits for done. While the answer around a change is still being written Marmot says so and asks them to press again, so they do.
func (o *office) approves(t *testing.T, user string, m slack.Message, done func() bool) {
	t.Helper()
	o.presses(t, user, m, "Approve", "still working", done)
}

// presses has someone press a button and waits for done, pressing again each time they are told what again says.
func (o *office) presses(t *testing.T, user string, m slack.Message, label, again string, done func() bool) {
	t.Helper()
	told := func() int { return strings.Count(strings.Join(o.slack.Told(user), "\n"), again) }
	n := told()
	o.slack.Press(user, m, label)
	harness.Until(t, patience, "what comes of "+user+" pressing "+label, func() bool {
		if now := told(); now > n {
			n = now
			o.slack.Press(user, m, label)
		}
		return done()
	})
}

func (o *office) ownChange(t *testing.T) {
	theme := func() string {
		var me struct {
			Preferences struct {
				Theme string `json:"theme"`
			} `json:"preferences"`
		}
		o.alice.JSON(t, http.MethodGet, "/api/v1/users/me", nil, http.StatusOK, &me)
		return me.Preferences.Theme
	}
	o.model.Script(
		model.Use("call_api", map[string]any{"operation": "putUsersPreferences", "body": map[string]any{"preferences": map[string]any{"theme": "dark"}}, "reason": "Use the dark theme."}),
		model.Say("It is dark now."),
	)
	o.slack.Write(alice, aliceDM, "", "switch me to dark mode")
	asked := o.sees(t, aliceDM, "dark")
	if _, ok := asked.Button("Approve"); !ok {
		t.Fatalf("alice is given no way to approve her own change: %s", asked.Raw)
	}
	o.refuses(t, olive, asked, notTheirs)
	if got := theme(); got == "dark" {
		t.Fatal("the change was made on a press of someone else's")
	}
	o.approves(t, alice, asked, func() bool { return theme() == "dark" })
	o.sees(t, aliceDM, "It is dark now.")
	harness.Until(t, patience, "Approve going from the change alice approved", func() bool {
		for _, m := range o.slack.Shown(aliceDM) {
			if _, ok := m.Button("Approve"); ok && m.TS == asked.TS {
				return false
			}
		}
		return true
	})

	// Slack passes on a press from an app that still shows the button, and by then she may have changed her mind.
	o.alice.JSON(t, http.MethodPut, "/api/v1/users/preferences", map[string]any{"preferences": map[string]any{"theme": "light"}}, http.StatusOK, nil)
	o.refuses(t, alice, asked, spent)
	if got := theme(); got != "light" {
		t.Errorf("a spent button made the change again: the theme is %s", got)
	}
}

// claims has olive press Claim on the change the channel was told of. The answer takes the message's place, so that nobody else presses it, and decides nothing. Marmot also edits the message now and then, so what is looked at is the answer itself. A press in the moment before Marmot has recorded its message finds no change, so she presses again.
func (o *office) claims(t *testing.T) {
	t.Helper()
	waits := o.sees(t, changes, "asks for a change")
	o.presses(t, olive, waits, "Claim", "That change is not there any more", func() bool {
		return slices.ContainsFunc(o.slack.Shown(changes), func(m slack.Message) bool { return m.TS == waits.TS && m.Answer != nil })
	})
	left := o.said(t, changes, 1)[0].Answer
	if _, open := left.Button("Claim"); open || !strings.Contains(left.Text, "is looking at it.") {
		t.Errorf("the answer to Claim does not say who looks at the change, or lets others press it: %s", left.Raw)
	}
	harness.Until(t, patience, "olive being told that the change is hers to look at", func() bool {
		return strings.Contains(strings.Join(o.slack.Told(olive), "\n"), "It is yours to look at.")
	})
}

func (o *office) agentChange(t *testing.T) {
	var agent struct {
		ID string `json:"id"`
	}
	o.alice.JSON(t, http.MethodPost, "/api/v1/tasks", map[string]any{
		"name": "Shelf keeper", "prompt": "Keep the counter right.", "trigger": map[string]string{"type": "manual"}, "actions": []map[string]any{{"source": "counter", "action": "put_count"}},
	}, http.StatusCreated, &agent)
	o.model.Script(
		model.Use("propose_action", map[string]any{"source": "counter", "action": "put_count", "params": map[string]any{"count": 7}, "reason": "The shelf was counted again."}),
		model.Use("submit_result", map[string]any{"outcome": "completed", "summary": "I asked for the change."}),
	)
	o.alice.JSON(t, http.MethodPost, "/api/v1/tasks/"+agent.ID+"/runs", nil, http.StatusAccepted, nil)
	asked := o.sees(t, oliveDM, "set to 7")
	o.refuses(t, alice, asked, notTheirs)
	o.claims(t)
	o.holds(t, "2")

	o.approves(t, olive, asked, func() bool {
		raw, err := os.ReadFile(o.file)
		return err == nil && string(raw) == "7"
	})
	made := o.sees(t, oliveDM, "Approved by")
	if _, ok := made.Button("Approve"); ok || made.TS != asked.TS {
		t.Errorf("the message olive approved does not say what became of it: %s", made.Raw)
	}

	var list struct {
		Actions []struct {
			ID     string `json:"id"`
			Action string `json:"action"`
		} `json:"actions"`
	}
	o.admin.JSON(t, http.MethodGet, "/api/v1/actions"+harness.Q("status", "succeeded", "limit", "100"), nil, http.StatusOK, &list)
	if len(list.Actions) != 1 || list.Actions[0].Action != "put_count" {
		t.Fatalf("the changes made are %+v, want one put_count", list.Actions)
	}
	var undo struct {
		ID      string `json:"id"`
		Version string `json:"version"`
		Status  string `json:"status"`
	}
	o.admin.JSON(t, http.MethodPost, "/api/v1/actions/"+list.Actions[0].ID+"/undo", nil, http.StatusCreated, &undo)
	o.holds(t, "7")
	o.admin.JSON(t, http.MethodPost, "/api/v1/actions/"+undo.ID+"/approve", map[string]string{"version": undo.Version}, http.StatusOK, &undo)
	if undo.Status != "succeeded" {
		t.Fatalf("the undo is %s", undo.Status)
	}
	o.holds(t, "2")
	// Whoever reads the old message must not think the change still stands.
	if m := o.sees(t, oliveDM, "undone"); m.TS != asked.TS {
		t.Errorf("the message olive approved still reads as it did: %+v", o.slack.Shown(oliveDM))
	}
}

// beyondTeam asks the same in a direct message and in the channel. What alice may read and the team as a whole may not is kept from the channel, and from the model that answers there.
func (o *office) beyondTeam(t *testing.T) {
	for i, ask := range []struct {
		question, operation string
		// secret is in what alice reads, and why is what the model is told in the channel.
		secret, why string
	}{
		// Her own agent is hers alone, and nothing that is one person's is read in a channel.
		{"which agents do I have?", "listTasks", "Shelf keeper", "not available in a channel"},
		// Pipeline runs are open to channels, but ben may not read about them.
		{"which pipelines ran?", "getRuns", "winter-stocktake", "Permission denied"},
	} {
		look := model.Use("call_api", map[string]any{"operation": ask.operation})
		for _, in := range []struct {
			channel, text, answer, told string
		}{
			{aliceDM, ask.question, fmt.Sprintf("Here is answer %d.", i+1), ask.secret},
			{channel, "<@" + slack.Bot + "> " + ask.question, fmt.Sprintf("I cannot say that here, %d.", i+1), ask.why},
		} {
			before := len(o.model.Sent())
			o.model.Script(look, model.Say(in.answer))
			root := o.slack.Write(alice, in.channel, "", in.text)
			if m := o.sees(t, in.channel, in.answer); m.Thread != root.TS {
				t.Errorf("the answer is in the thread %q, want %q", m.Thread, root.TS)
			}
			sent := o.model.Sent()[before:]
			for _, r := range sent {
				if in.channel == channel && strings.Contains(r.Everything(), ask.secret) {
					t.Fatalf("in the channel the model was told what only alice may read: %.2000s", r.Told())
				}
			}
			if len(sent) != 2 || !strings.Contains(sent[1].Told(), in.told) {
				t.Fatalf("asked in %s, the model was asked %d times, or not told %q: %.2000s", in.channel, len(sent), in.told, sent[len(sent)-1].Told())
			}
		}
	}

	// By now anything said twice or in answer to itself is there to see. Alice has four answers, the change she approved and, for three questions, a list of links to what was found.
	o.said(t, channel, 3)
	o.said(t, aliceDM, 8)
	o.said(t, oliveDM, 2)
}
