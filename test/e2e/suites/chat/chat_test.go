//go:build e2e

// Package chat takes Marmot's Slack app through a day's use on a Slack that is not one (fakes/slack): accounts are linked, a question is answered in a direct message and in a thread, someone approves a change of their own, and a change an agent asks for is refused to the person who may not approve it, approved by the pipeline's owner and undone. The answers are scripted (fakes/model) and the agent's change is made by the test plugin faketools, which keeps a counter in a file.
//
// It starts its own Marmot, since the way to the fake is in the process's environment and a bot is heard by one Marmot only.
package chat

import (
	"net/http"
	"os"
	"path/filepath"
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
	o := &office{slack: slack.Start(t, map[string]string{channel: "data-help"}), file: filepath.Join(t.TempDir(), "counter")}
	if err := os.WriteFile(o.file, []byte("2"), 0o600); err != nil {
		t.Fatal(err)
	}
	models := model.Start(t)
	o.model = models.Model("talker")
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for _, c := range []string{channel, oliveDM, aliceDM} {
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
	var team struct {
		ID string `json:"id"`
	}
	o.admin.JSON(t, http.MethodPost, "/api/v1/teams", map[string]string{"name": "Data"}, http.StatusCreated, &team)
	if r := o.admin.Do(t, http.MethodPost, "/api/v1/teams/"+team.ID+"/members", map[string]string{"user_id": o.alice.ID, "role": "member"}); r.Status >= http.StatusMultipleChoices {
		t.Fatalf("adding alice to the team: %d %s", r.Status, r.Body)
	}
	o.admin.JSON(t, http.MethodPost, "/api/v1/teams/"+team.ID+"/chat-destinations", map[string]any{"connection_id": bot.ID, "channel_id": channel, "answers": true}, http.StatusCreated, nil)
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
}

// refuses has someone press Approve on a message that was sent to someone else, and waits for them to be told why nothing happens. Slack passes on whatever a person's app sends, so Marmot takes nobody's word for a button being theirs.
func (o *office) refuses(t *testing.T, user string, m slack.Message) {
	t.Helper()
	o.slack.Press(user, m, "Approve")
	harness.Until(t, patience, user+" being told why nothing happened", func() bool {
		return strings.Contains(strings.Join(o.slack.Told(user), "\n"), "Only the person this was shown to can press that.")
	})
}

// approves has someone press Approve and waits for done. While the answer around a change is still being written Marmot says so and asks them to press again, so they do.
func (o *office) approves(t *testing.T, user string, m slack.Message, done func() bool) {
	t.Helper()
	busy := func() int { return strings.Count(strings.Join(o.slack.Told(user), "\n"), "still working") }
	n := busy()
	o.slack.Press(user, m, "Approve")
	harness.Until(t, patience, "what "+user+" approved being made", func() bool {
		if now := busy(); now > n {
			n = now
			o.slack.Press(user, m, "Approve")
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
	o.refuses(t, olive, asked)
	if got := theme(); got == "dark" {
		t.Fatal("the change was made on a press of someone else's")
	}
	o.approves(t, alice, asked, func() bool { return theme() == "dark" })
	o.sees(t, aliceDM, "It is dark now.")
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
	o.refuses(t, alice, asked)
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
