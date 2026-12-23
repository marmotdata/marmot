package tasks

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// addChannel makes a team with a chat channel and returns the ids of both.
func (h *harness) addChannel(t *testing.T, name string) (team, channel string) {
	t.Helper()
	db := h.svc.store.db
	if err := db.QueryRow(t.Context(), `INSERT INTO teams (name) VALUES ($1) RETURNING id::text`, "Team "+name).Scan(&team); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), `INSERT INTO chat_connections (id, provider, name, workspace_id) VALUES ('bot', 'slack', 'Acme', 'T1') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(t.Context(), `INSERT INTO chat_destinations (team_id, provider, connection_id, channel_id, channel_name, events, answers)
		VALUES ($1, 'slack', 'bot', $2, $2, '{}', TRUE) RETURNING id::text`, team, name).Scan(&channel); err != nil {
		t.Fatal(err)
	}
	return team, channel
}

func (h *harness) join(t *testing.T, team, userID string) {
	t.Helper()
	if _, err := h.svc.store.db.Exec(t.Context(), `INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual')`, team, userID); err != nil {
		t.Fatal(err)
	}
}

func TestAnAgentReportsToAChannelOfATeamItsSaverIsIn(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	team, channel := h.addChannel(t, "sales")
	_, other := h.addChannel(t, "finance")
	in := ordersTask()
	in.ReportsTo = &ReportsTo{Type: ReportsToChannel, ID: channel, Name: "ignored", Provider: "ignored"}
	refused := func(who string, by Actor, to *ReportsTo, field string) {
		t.Helper()
		again := in
		again.ReportsTo = to
		_, err := h.svc.Create(ctx, by, again)
		if err == nil {
			t.Fatalf("%s: accepted", who)
		}
		wantInvalid(t, err, field)
	}
	refused("someone outside the team", h.alice, in.ReportsTo, "reports_to")
	h.join(t, team, h.alice.Principal.ID())
	refused("another team's channel", h.alice, &ReportsTo{Type: ReportsToChannel, ID: other}, "reports_to")
	refused("no such channel", h.alice, &ReportsTo{Type: ReportsToChannel, ID: uuid.NewString()}, "reports_to")
	refused("the channel's id on the platform", h.alice, &ReportsTo{Type: ReportsToChannel, ID: "sales"}, "reports_to.id")
	refused("not a kind", h.alice, &ReportsTo{Type: "room", ID: channel}, "reports_to.type")

	want := ReportsTo{Type: ReportsToChannel, ID: channel, Name: "sales", Provider: "slack", place: "bot sales"}
	task, err := h.svc.Create(ctx, h.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	if task.ReportsTo == nil || *task.ReportsTo != want {
		t.Fatalf("created: %+v", task.ReportsTo)
	}
	if task, err = h.svc.Get(ctx, task.ID); err != nil || task.ReportsTo == nil || *task.ReportsTo != want {
		t.Fatalf("read: %+v %v", task, err)
	}

	// Leaving the team keeps the channel on an edit, and choosing it anew takes being in it
	if _, err := h.svc.store.db.Exec(ctx, `DELETE FROM team_members WHERE team_id = $1`, team); err != nil {
		t.Fatal(err)
	}
	if task, err = h.svc.Update(ctx, h.alice, task.ID, in); err != nil || task.ReportsTo == nil || *task.ReportsTo != want {
		t.Fatalf("kept: %+v %v", task, err)
	}
	in.ReportsTo = nil
	if task, err = h.svc.Update(ctx, h.alice, task.ID, in); err != nil || task.ReportsTo != nil {
		t.Fatalf("cleared: %+v %v", task, err)
	}
	in.ReportsTo = &want
	_, err = h.svc.Update(ctx, h.alice, task.ID, in)
	wantInvalid(t, err, "reports_to")

	// An administrator may choose any channel in use, and nobody one that is switched off
	bob := person(bobID)
	bob.Roles = asRole("admin")
	h.addUser(t, bob)
	admin := Actor{Principal: asUser(bob)}
	in.Name, in.ReportsTo = "by an admin", &ReportsTo{Type: ReportsToChannel, ID: other}
	if task, err = h.svc.Create(ctx, admin, in); err != nil || task.ReportsTo == nil || task.ReportsTo.Name != "finance" {
		t.Fatalf("an administrator: %+v %v", task, err)
	}
	if _, err := h.svc.store.db.Exec(ctx, `UPDATE chat_destinations SET enabled = FALSE WHERE id = $1`, channel); err != nil {
		t.Fatal(err)
	}
	refused("a channel switched off", admin, &want, "reports_to")

	// Removing the channel leaves the agent with its owner
	if _, err := h.svc.store.db.Exec(ctx, `DELETE FROM chat_destinations WHERE id = $1`, other); err != nil {
		t.Fatal(err)
	}
	if task, err = h.svc.Get(ctx, task.ID); err != nil || task.ReportsTo != nil {
		t.Errorf("the channel was removed: %+v %v", task, err)
	}
}

// The channel is posted to by whatever keeps the chat bots. Marmot's own notifications must not take its id for a person's.
func TestAChannelIsNotToldInMarmot(t *testing.T) {
	n, sent, _ := newReport()
	task, run := reportedRun(StatusSucceeded)
	task.ReportsTo = to(ReportsToChannel, bobID)
	n.RunFinished(t.Context(), task, run)
	if len(sent.sent) != 0 {
		t.Errorf("a result: %+v", sent.sent)
	}
	task, run = reportedRun(StatusFailed)
	task.ReportsTo = to(ReportsToChannel, bobID)
	n.RunFinished(t.Context(), task, run)
	if len(sent.sent) != 1 || sent.sent[0].Recipients[0] != (notification.Recipient{Type: "user", ID: reportOwner}) {
		t.Errorf("a failure is still for the owner: %+v", sent.sent)
	}
	n, sent, _ = newReport()
	task.Owner = nil
	n.NeedsYou(t.Context(), task, "Task events held", "Many.", nil)
	if len(sent.sent) != 0 {
		t.Errorf("needs you: %+v", sent.sent)
	}
}

// An agent that reports to a channel is shown its last result with something to tell, not one that found nothing and not one found with someone else's access.
func TestAnAgentReadsItsOwnLastNews(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	team, channel := h.addChannel(t, "sales")
	h.join(t, team, h.alice.Principal.ID())
	in := ordersTask()
	in.ReportsTo = &ReportsTo{Type: ReportsToChannel, ID: channel}
	task, err := h.svc.Create(ctx, h.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	run := func(outcome, summary string) (*Run, string) {
		t.Helper()
		h.model.turns, h.model.replies = nil, []func(llm.Turn) *llm.Reply{reply(toolCall("c1", "submit_result", map[string]any{"outcome": outcome, "summary": summary}))}
		if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
			t.Fatal(err)
		}
		return h.runOne(t), h.model.turns[0].Text
	}
	first, text := run("completed", "Order Blue is late.")
	if first.Status != StatusSucceeded || strings.Contains(text, "last result") {
		t.Fatalf("the first run: %+v %q", first, text)
	}
	second, text := run("nothing_found", "No other order is late.")
	if second.Status != StatusSucceeded || second.Outcome != agent.OutcomeNothingFound || second.Result == nil || !strings.Contains(text, "Order Blue is late.") {
		t.Fatalf("the second run: %+v %q", second, text)
	}
	if _, text = run("nothing_found", "No other order is late."); !strings.Contains(text, "Order Blue is late.") || strings.Contains(text, "No other order") {
		t.Errorf("a run that found nothing is no news: %q", text)
	}
	last, _, err := h.svc.lastTold(ctx, task)
	if err != nil || last == nil || last.RunID != first.ID || !last.At.Equal(*first.FinishedAt) {
		t.Errorf("where it came from: %+v %v", last, err)
	}
	if _, err := h.svc.store.db.Exec(ctx, `UPDATE task_runs SET run_as_id = $2 WHERE id = $1`, first.ID, bobID); err != nil {
		t.Fatal(err)
	}
	if _, text = run("nothing_found", "No other order is late."); strings.Contains(text, "Blue") {
		t.Errorf("found with someone else's access: %q", text)
	}

	in.ReportsTo = nil
	if _, err := h.svc.Update(ctx, h.alice, task.ID, in); err != nil {
		t.Fatal(err)
	}
	run("completed", "Order Green is late.")
	if _, text = run("completed", "Order Green is late."); strings.Contains(text, "Green") || strings.Contains(text, "channel") {
		t.Errorf("an agent that reports to a person: %q", text)
	}
}

// What a run read decides whether its channel may have the result, and the result it was shown counts as read. One sensitive run keeps back its own result and the next, not every later one.
func TestARunRecordsWhetherItReadSensitiveData(t *testing.T) {
	h := newHarness(t)
	ctx := t.Context()
	const table = "mrn://asset/table/warehouse/customers"
	h.catalog.assets = map[string]*asset.Asset{table: {Name: new("customers"), Tags: []string{"PII"}}}
	team, channel := h.addChannel(t, "sales")
	h.join(t, team, h.alice.Principal.ID())
	in := ordersTask()
	in.ReportsTo = &ReportsTo{Type: ReportsToChannel, ID: channel}
	task, err := h.svc.Create(ctx, h.alice, in)
	if err != nil {
		t.Fatal(err)
	}
	run := func(query bool, summary string) (*Run, string) {
		t.Helper()
		submit := reply(toolCall("c2", "submit_result", map[string]any{"outcome": "completed", "summary": summary}))
		h.model.turns, h.model.replies = nil, []func(llm.Turn) *llm.Reply{submit}
		if query {
			h.model.replies = []func(llm.Turn) *llm.Reply{reply(toolCall("c1", "run_query", map[string]any{"source": "warehouse", "statement": "SELECT country FROM customers"})), submit}
		}
		if _, err := h.svc.RunNow(ctx, h.alice, task.ID); err != nil {
			t.Fatal(err)
		}
		r := h.runOne(t)
		if r.Status != StatusSucceeded {
			t.Fatalf("the run: %+v", r)
		}
		return r, h.model.turns[0].Text
	}
	is := func(r *Run, want bool) {
		t.Helper()
		if got, err := keptBack(ctx, h.svc, r.ID); err != nil || got != want {
			t.Errorf("sensitive: %v %v, want %v", got, err, want)
		}
	}
	h.queries.result = &dataquery.QueryResult{ReferencedMRNs: []string{table}, Columns: []dataquery.QueryColumn{{Name: "country"}}, Rows: [][]any{{"NL"}}}

	r, _ := run(false, "Order Blue is late.")
	is(r, false)
	first, _ := run(true, "Order Green is late.")
	is(first, true)
	second, text := run(false, "Order Red is late.")
	if !strings.Contains(text, "Green") {
		t.Fatalf("it was not shown its last result: %q", text)
	}
	is(second, true)
	m, err := h.svc.store.readMark(ctx, second.ID)
	if err != nil || !m.ByLast || m.LastRunID != first.ID {
		t.Errorf("where that came from: %+v %v", m, err)
	}
	third, text := run(false, "Order Pink is late.")
	if strings.Contains(text, "Red") {
		t.Errorf("a result kept back for the one before it is not handed on: %q", text)
	}
	is(third, false)

	// A query that names no catalogued table, and a run that recorded nothing
	h.queries.result = nil
	r, _ = run(true, "Order Grey is late.")
	is(r, true)
	if _, err := h.svc.store.db.Exec(ctx, `DELETE FROM task_run_steps WHERE run_id = $1`, third.ID); err != nil {
		t.Fatal(err)
	}
	is(third, true)
}
