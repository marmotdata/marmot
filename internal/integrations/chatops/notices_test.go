package chatops

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
	"github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

const secretResult = "Order `Blue` is late."

// changes shows a change to whoever may read what agents did, and says that whoever may approve tools may approve it.
type changes struct{ w *world }

func (c changes) Get(ctx context.Context, by auth.Principal, id string) (*actions.Proposal, error) {
	if !by.IsAdmin() && !by.HasPermission("tasks", "read") {
		return nil, actions.ErrNotFound
	}
	p := &actions.Proposal{ID: id, Action: "restart_service", Target: "payments <!channel>", Source: "k8s", ApprovalReason: "it writes", ApprovalsRequired: 2, ExpiresAt: time.Now().Add(time.Hour)}
	err := c.w.db.QueryRow(ctx, `
		SELECT status, COALESCE(task_id::text, ''), decided_by, COALESCE(undo_of::text, ''), undo_asked_by,
			COALESCE((SELECT COALESCE(NULLIF(u.name, ''), u.username) FROM users u WHERE u.id::text = undo_asked_by), '')
		FROM task_action_proposals WHERE id = $1`, id).Scan(&p.Status, &p.TaskID, &p.DecidedBy, &p.UndoOf, &p.UndoAskedByID, &p.UndoAskedBy)
	if err != nil {
		return nil, actions.ErrNotFound
	}
	if p.Status != actions.StatusPending {
		p.Approvals = []actions.Approval{{Username: "ada", Name: "Ada Byron"}}
	}
	p.CanApprove = by.HasPermission("tool", "approve")
	return p, nil
}

// Card shows what depends on a target to whoever may view assets.
func (c changes) Card(_ context.Context, by auth.Principal, p *actions.Proposal) (*actions.Card, error) {
	if c.w.noCard {
		return nil, errors.New("the catalog is away")
	}
	card := &actions.Card{How: "Directly.", Risk: "Small change", Undo: "Can be undone afterwards."}
	if by.HasPermission("assets", "view") {
		card.Dependents = &actions.Dependents{Count: 1, Assets: []actions.CardAsset{{Name: "checkout <!channel> *now*"}}}
	}
	return card, nil
}

// robots are service accounts nobody here made.
type robots struct{}

func (robots) Get(_ context.Context, id string) (*serviceaccount.ServiceAccount, error) {
	return &serviceaccount.ServiceAccount{ID: id, Active: true}, nil
}

// telling is a world with agents, whose service posts what they do when notice is called.
type telling struct {
	*world
	conn *Connection
	n    *noticer
	task string
}

func newTelling(t *testing.T) *telling {
	w := newWorld(t)
	w.agents = tasks.NewService(tasks.Config{}, tasks.Deps{DB: w.db, Access: tasks.NewFlatAccess(w.users, robots{}, func(*serviceaccount.ServiceAccount) bool { return false })})
	w.changes, w.audience = changes{w}, auth.NewFlatAudience(w.db)
	w.svc = w.service(w.conns, nil)
	tl := &telling{world: w, conn: w.connect("one-a"), n: newNoticer(w.svc)}
	tl.task = tl.agent("Late orders", w.alice)
	return tl
}

// allRead lets everyone read what agents found.
func (tl *telling) allRead() {
	tl.exec(`INSERT INTO role_permissions (role_id, permission_id) SELECT r.id, p.id FROM roles r, permissions p WHERE r.name = 'user' AND p.name = 'read_tasks' ON CONFLICT DO NOTHING`)
}

// guests is a team of one person who may do nothing.
func (tl *telling) guests() string {
	tl.t.Helper()
	tl.exec(`INSERT INTO roles (name, description) VALUES ('guest', '')`)
	var id string
	require.NoError(tl.t, tl.db.QueryRow(tl.ctx, `INSERT INTO teams (name) VALUES ('Guests') RETURNING id::text`).Scan(&id))
	tl.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'member', 'manual')`, id, tl.person("gus", "guest").ID)
	return id
}

func (tl *telling) agent(name string, owner *user.User) string {
	tl.t.Helper()
	var id string
	require.NoError(tl.t, tl.db.QueryRow(tl.ctx, `
		INSERT INTO tasks (name, description, prompt, enabled, trigger_type, cron, run_as_type, run_as_id, run_as_name, owner_user_id, max_steps, max_queries, max_rows, max_tokens, timeout_seconds, created_by, updated_by, updated_at)
		VALUES ($1, '', 'Look for late orders.', TRUE, 'schedule', '0 9 * * *', 'user', $2::text, 'x', $2::uuid, 10, 5, 100, 100000, 60, 'x', 'x', NOW() - interval '1 hour') RETURNING id::text`, name, owner.ID).Scan(&id))
	return id
}

func (tl *telling) ran(task, status, outcome string) string {
	tl.t.Helper()
	var result any
	if outcome != "" {
		result = `{"outcome":"` + outcome + `","summary":"x","template":"Order ` + "`Blue`" + ` is late.","figures":[],"tables":[],"queries":[]}`
	}
	problem := ""
	if status != tasks.StatusSucceeded {
		problem = "The step limit was *reached*."
	}
	var id string
	require.NoError(tl.t, tl.db.QueryRow(tl.ctx, `
		INSERT INTO task_runs (task_id, status, triggered_by, outcome, result, error, run_as_type, run_as_id, started_at, finished_at)
		SELECT id, $2, 'schedule', $3, $4::jsonb, $5, run_as_type, run_as_id, NOW(), NOW() FROM tasks WHERE id = $1 RETURNING id::text`, task, status, outcome, result, problem).Scan(&id))
	return id
}

func (tl *telling) asked(task string) string {
	tl.t.Helper()
	id := uuid.NewString()
	tl.exec(`
		INSERT INTO task_action_proposals (id, task_id, source, action, risk, reversibility, manifest_digest, run_as_type, run_as_id, actor, origin, approvals_required, expires_at)
		VALUES ($1, $2, 'k8s', 'restart_service', 2, 'reversible', 'd', 'user', 'x', 'x', $3, 1, NOW() + interval '1 day')`, id, task, "task_run:"+id)
	return id
}

// channel sets a channel up for a team, a while ago.
func (tl *telling) channel(team, channelID string, by *user.User, in DestinationInput) string {
	tl.t.Helper()
	in.ConnectionID, in.ChannelID = tl.conn.ID, channelID
	if len(in.Events) == 0 {
		in.Answers = true
	}
	d, err := tl.svc.CreateDestination(tl.ctx, tl.as(by), team, in)
	require.NoError(tl.t, err)
	tl.exec(`UPDATE chat_destinations SET created_at = NOW() - interval '1 hour', updated_at = NOW() - interval '1 hour' WHERE id = $1`, d.ID)
	return d.ID
}

func (tl *telling) reportsTo(task, channel string) {
	tl.exec(`UPDATE tasks SET reports_to_chat_destination_id = $2 WHERE id = $1`, task, channel)
}

func (tl *telling) notice() {
	tl.t.Helper()
	require.NoError(tl.t, tl.n.pass(tl.ctx))
}

func (tl *telling) cards() []*chat.Card {
	var out []*chat.Card
	for _, o := range tl.fake.Screen() {
		out = append(out, o.Card)
	}
	return out
}

// Alice shares what her agent finds with the channel she chose, so her team reads it though it may not read what other agents found.
func TestAnAgentsOwnerSharesItsResultsWithItsChannel(t *testing.T) {
	const sensitive = "It read data marked sensitive, so the result is only in Marmot."
	tl := newTelling(t)
	own := tl.channel(tl.team, "C1", tl.alice, DestinationInput{})
	tl.reportsTo(tl.task, own)
	last := func(marks ...string) *chat.Card {
		t.Helper()
		before := len(tl.cards())
		run := tl.ran(tl.task, "succeeded", "completed")
		tl.exec(`DELETE FROM task_run_steps WHERE run_id = $1`, run)
		for i, m := range marks {
			tl.exec(`INSERT INTO task_run_steps (run_id, seq, kind, input) VALUES ($1, $2, 'note', $3::jsonb)`, run, i+1, m)
		}
		tl.notice()
		require.Len(t, tl.cards(), before+1)
		c := tl.cards()[before]
		assert.Equal(t, "Late orders has a new result", c.Title)
		assert.Equal(t, "https://marmot.example/agents/"+tl.task+"/runs/"+run, c.URL)
		return c
	}
	clean := `{"read_sensitive":false}`
	assert.Equal(t, secretResult, last(clean).Body)
	assert.Equal(t, sensitive, last(`{"read_sensitive":true}`).Body)
	assert.Equal(t, sensitive, last(`{"read_sensitive":true,"by_last_result":true}`).Body, "through the result before it")
	assert.Equal(t, sensitive, last().Body, "a run that does not say what it read")

	// What was sent to the agent is posted only while it is saved to do so, to the channel it was saved for
	fromOutside, chosen := "It was sent text from outside Marmot, so the result is only in Marmot.", `{"read_sensitive":false,"received":true,"posts_to":"`+tl.conn.ID+` C1"}`
	assert.Equal(t, fromOutside, last(`{"read_sensitive":false,"received":true}`).Body)
	assert.Equal(t, fromOutside, last(chosen).Body, "chosen when it ran and not any more")
	tl.exec(`UPDATE tasks SET posts_received_to = $2 WHERE id = $1`, tl.task, tl.conn.ID+" C1")
	assert.Equal(t, secretResult, last(chosen).Body)
	assert.Equal(t, fromOutside, last(`{"read_sensitive":false,"received":true}`).Body, "chosen only since it ran")
	assert.Equal(t, fromOutside, last(`{"read_sensitive":false,"received":true,"posts_to":"another"}`).Body)
	assert.Equal(t, sensitive, last(strings.Replace(chosen, "false", "true", 1)).Body)

	// Another team in the same channel reads it as well, and a setting that shows results does not lift what holds for the owner's
	tl.channel(tl.guests(), "C1", tl.admin, DestinationInput{Events: []string{EventResult}, IncludeResults: true})
	assert.Equal(t, secretResult, last(clean).Body)
	tl.svc.audience = nil
	assert.Equal(t, secretResult, last(clean).Body)
	tl.allRead()
	assert.Equal(t, sensitive, last(`{"read_sensitive":true}`).Body)
	tl.exec(`DELETE FROM role_permissions WHERE permission_id IN (SELECT id FROM permissions WHERE name = 'read_tasks') AND role_id IN (SELECT id FROM roles WHERE name = 'user')`)

	// Alice may no longer have it run as this account, so she may not read what it finds either
	link := "Open the run in Marmot to read it."
	var robot string
	require.NoError(t, tl.db.QueryRow(tl.ctx, `INSERT INTO service_accounts (name) VALUES ('robot') RETURNING id::text`).Scan(&robot))
	tl.exec(`UPDATE tasks SET run_as_type = 'service_account', run_as_id = $2 WHERE id = $1`, tl.task, robot)
	assert.Equal(t, link, last(clean).Body)
	tl.exec(`UPDATE tasks SET run_as_type = 'user', run_as_id = $2 WHERE id = $1`, tl.task, tl.alice.ID)
	assert.Equal(t, secretResult, last(clean).Body)

	tl.exec(`UPDATE users SET active = FALSE WHERE id = $1`, tl.alice.ID)
	assert.Equal(t, link, last(clean).Body)
	tl.exec(`UPDATE users SET active = TRUE WHERE id = $1`, tl.alice.ID)
	tl.exec(`UPDATE tasks SET owner_user_id = NULL WHERE id = $1`, tl.task)
	assert.Equal(t, link, last(clean).Body)
}

// A channel's own setting shares nobody's results but those everyone there may read.
func TestAChannelsSettingShowsAResultOnlyWhenItsWholeTeamMayReadIt(t *testing.T) {
	tl := newTelling(t)
	tl.channel(tl.team, "C1", tl.admin, DestinationInput{Events: []string{EventResult}, IncludeResults: true})
	tl.ran(tl.task, "succeeded", "completed")
	tl.notice()
	require.Len(t, tl.cards(), 1)
	assert.Equal(t, "Open the run in Marmot to read it.", tl.cards()[0].Body)

	tl.allRead()
	tl.ran(tl.task, "succeeded", "completed")
	tl.notice()
	require.Len(t, tl.cards(), 2)
	assert.Equal(t, secretResult, tl.cards()[1].Body)

	// Another team in the same channel reads it too, so it must be allowed as well
	guests := tl.guests()
	tl.channel(guests, "C1", tl.admin, DestinationInput{Events: []string{EventProposal}})
	tl.ran(tl.task, "succeeded", "completed")
	tl.notice()
	require.Len(t, tl.cards(), 3)
	assert.Equal(t, "An agent has a new result", tl.cards()[2].Title)
	assert.NotContains(t, tl.cards()[2].Body, "Blue")

	// And when nobody can say who reads the channel
	tl.exec(`DELETE FROM chat_destinations WHERE team_id = $1`, guests)
	tl.svc.audience = nil
	tl.ran(tl.task, "succeeded", "completed")
	tl.notice()
	require.Len(t, tl.cards(), 4)
	assert.NotContains(t, tl.cards()[3].Body, "Blue")
}

func TestWhatAnAgentTellsItsChannel(t *testing.T) {
	tl := newTelling(t)
	tl.reportsTo(tl.task, tl.channel(tl.team, "C1", tl.alice, DestinationInput{}))
	for _, c := range []struct{ status, outcome, want string }{
		{"succeeded", "nothing_found", ""},
		{"succeeded", "completed", "Late orders has a new result"},
		{"succeeded", "partial", "Late orders finished part of its work"},
		{"failed", "not_completed", "Late orders could not do what it was asked"},
		{"failed", "declined", "Late orders could not do what it was asked"},
		{"failed", "", "Late orders failed"},
		{"cancelled", "", "Late orders was stopped"},
	} {
		before := len(tl.cards())
		tl.ran(tl.task, c.status, c.outcome)
		tl.notice()
		tl.notice()
		got := tl.cards()[before:]
		if c.want == "" {
			assert.Empty(t, got, "%+v", c)
			continue
		}
		require.Len(t, got, 1, "%+v", c)
		assert.Equal(t, c.want, got[0].Title)
	}
	last := tl.cards()[len(tl.cards())-1]
	assert.Contains(t, last.Body, `The step limit was \*reached\*`, "words that are not Marmot's are no markup")

	// What a limit on all agents or a missing price stops is told once, not with every run until the month ends. What the agent's own limit stops is not told at all: its owner hears that it rests
	before := len(tl.cards())
	for _, c := range []struct {
		code string
		told int
	}{{"budget_reached", 0}, {"limit_exceeded", 1}, {"no_price", 1}} {
		tl.ran(tl.task, "succeeded", "completed")
		tl.notice()
		before = len(tl.cards())
		for range 3 {
			id := tl.ran(tl.task, "failed", "")
			tl.exec(`UPDATE task_runs SET error_code = $2 WHERE id = $1`, id, c.code)
		}
		tl.notice()
		assert.Len(t, tl.cards(), before+c.told, c.code)
	}

	// A run that never started, one from before the agent was saved this way and one of long ago are no news
	id := tl.ran(tl.task, "cancelled", "")
	tl.exec(`UPDATE task_runs SET started_at = NULL WHERE id = $1`, id)
	tl.exec(`UPDATE tasks SET updated_at = NOW() + interval '1 second'`)
	tl.ran(tl.task, "succeeded", "completed")
	tl.notice()
	assert.Len(t, tl.cards(), before+1)
	tl.exec(`UPDATE tasks SET updated_at = NOW() - interval '2 days'`)
	tl.exec(`UPDATE task_runs SET finished_at = NOW() - interval '1 day'`)
	tl.exec(`DELETE FROM chat_seen`)
	tl.notice()
	assert.Len(t, tl.cards(), before+1)
}

func TestAChannelHearsTheEventsItsTeamChose(t *testing.T) {
	tl := newTelling(t)
	tl.allRead()
	other := tl.agent("Stock", tl.bob)
	setting := tl.channel(tl.team, "C1", tl.alice, DestinationInput{Events: []string{EventResult}, TaskIDs: []string{tl.task}})
	tl.ran(tl.task, "failed", "")
	tl.ran(other, "succeeded", "completed")
	tl.asked(tl.task)
	tl.notice()
	assert.Empty(t, tl.cards(), "only results, and only of the agent it chose")

	tl.ran(tl.task, "succeeded", "completed")
	tl.notice()
	require.Len(t, tl.cards(), 1)
	assert.NotContains(t, tl.cards()[0].Body, "Blue", "results are shown only where they were asked for")

	tl.exec(`UPDATE chat_destinations SET include_results = TRUE WHERE id = $1`, setting)
	tl.ran(tl.task, "succeeded", "completed")
	tl.notice()
	require.Len(t, tl.cards(), 2)
	assert.Equal(t, secretResult, tl.cards()[1].Body)

	// Once whoever set it up is gone, nobody asks for it
	tl.exec(`UPDATE users SET active = FALSE WHERE id = $1`, tl.alice.ID)
	tl.ran(tl.task, "succeeded", "completed")
	tl.notice()
	assert.Len(t, tl.cards(), 2)
	tl.exec(`UPDATE users SET active = TRUE WHERE id = $1`, tl.alice.ID)
	tl.exec(`UPDATE chat_destinations SET enabled = FALSE`)
	tl.now = tl.now.Add(time.Hour)
	tl.notice()
	assert.Len(t, tl.cards(), 2, "a channel switched off hears nothing")
}

func TestOneChannelOfTwoTeamsIsToldOnce(t *testing.T) {
	tl := newTelling(t)
	tl.exec(`INSERT INTO teams (name) VALUES ('Finance')`)
	var finance string
	require.NoError(t, tl.db.QueryRow(tl.ctx, `SELECT id::text FROM teams WHERE name = 'Finance'`).Scan(&finance))
	for _, team := range []string{tl.team, finance} {
		tl.channel(team, "C1", tl.admin, DestinationInput{Events: []string{EventResult}})
	}
	tl.ran(tl.task, "succeeded", "completed")
	tl.notice()
	assert.Len(t, tl.cards(), 1)
	assert.Equal(t, 2, tl.count(`chat_destinations WHERE last_sent_at IS NOT NULL AND last_error IS NULL`))
}

func TestAMessageAboutAChangeSaysWhatBecameOfIt(t *testing.T) {
	tl := newTelling(t)
	tl.allRead()
	tl.channel(tl.team, "C1", tl.alice, DestinationInput{Events: []string{EventProposal}})
	id := tl.asked(tl.task)
	tl.notice()
	tl.notice()
	require.Len(t, tl.cards(), 1)
	first := tl.fake.Screen()[0]
	assert.Equal(t, "Late orders asks for a change", first.Card.Title)
	assert.Equal(t, "https://marmot.example/actions/"+id, first.Card.URL)
	assert.Contains(t, first.Card.Fields, chat.Field{Label: "On", Value: "payments <!channel>"})
	require.Len(t, first.Buttons, 1, "a channel never approves")
	assert.Equal(t, "Claim", first.Buttons[0].Label)
	assert.Equal(t, 1, tl.count(`chat_buttons WHERE id = $1 AND kind = 'claim' AND ref = $2 AND user_id IS NULL`, first.Buttons[0].ID, id))
	assert.Len(t, tl.fake.Calls(), 1, "nothing changed, so nothing is edited")

	tl.exec(`UPDATE task_action_proposals SET status = 'executing', decided_by = 'ada' WHERE id = $1`, id)
	tl.notice()
	tl.exec(`UPDATE task_action_proposals SET status = 'succeeded' WHERE id = $1`, id)
	tl.notice()
	tl.notice()
	require.Len(t, tl.cards(), 1, "the first message is edited")
	last := tl.fake.Screen()[0]
	assert.Equal(t, "Late orders made its change", last.Card.Title)
	assert.Equal(t, "Approved by Ada Byron. Done.", last.Card.Body)
	assert.Empty(t, last.Buttons)
	assert.Len(t, tl.fake.Calls(), 3)
	assert.Equal(t, 1, tl.count(`chat_posts WHERE kind = 'proposal' AND ref = $1 AND state = 'done'`, id))

	// Undone a while after its message was closed
	tl.exec(`UPDATE task_action_proposals SET status = 'undone', updated_at = NOW() WHERE id = $1`, id)
	for range 3 {
		tl.notice()
	}
	last = tl.fake.Screen()[0]
	assert.Equal(t, "A change by Late orders was undone", last.Card.Title)
	assert.Equal(t, "Approved by Ada Byron. It ran and was undone later.", last.Card.Body)
	assert.Len(t, tl.fake.Calls(), 4, "it is said once")

	// One decided before anyone could be told is told of nowhere, and one whose message is gone is left
	gone := tl.asked(tl.task)
	tl.exec(`UPDATE task_action_proposals SET status = 'rejected' WHERE id = $1`, gone)
	tl.notice()
	assert.Len(t, tl.cards(), 1)
	removed := tl.asked(tl.task)
	tl.notice()
	calls := tl.fake.Calls()
	tl.fake.Remove(calls[len(calls)-1].Ref)
	tl.exec(`UPDATE task_action_proposals SET status = 'expired' WHERE id = $1`, removed)
	tl.notice()
	tl.notice()
	assert.Len(t, tl.fake.Calls(), len(calls)+1)

	// A direct message about a change is somebody else's to edit
	tl.exec(`INSERT INTO chat_posts (connection_id, channel_id, message_id, kind, ref, state) VALUES ($1, 'D1', '99', 'proposal', $2, 'streaming')`, tl.conn.ID, id+" "+tl.alice.ID+" v1")
	tl.notice()
	assert.Len(t, tl.fake.Calls(), len(calls)+1)
}

func TestAnUndoIsToldAsWhoAskedForIt(t *testing.T) {
	tl := newTelling(t)
	tl.allRead()
	tl.channel(tl.team, "C1", tl.alice, DestinationInput{Events: []string{EventProposal}})
	first := tl.asked(tl.task)
	tl.exec(`UPDATE task_action_proposals SET status = 'succeeded' WHERE id = $1`, first)
	undo := tl.asked(tl.task)
	tl.exec(`UPDATE task_action_proposals SET undo_of = $2, undo_asked_by = $3 WHERE id = $1`, undo, first, tl.bob.ID)
	for _, c := range []struct{ status, title string }{
		{"pending", "bob asks to undo a change by Late orders"},
		{"executing", "bob is undoing a change by Late orders"},
		{"succeeded", "bob undid a change by Late orders"},
	} {
		tl.exec(`UPDATE task_action_proposals SET status = $2 WHERE id = $1`, undo, c.status)
		tl.notice()
		require.Len(t, tl.cards(), 1)
		assert.Equal(t, c.title, tl.cards()[0].Title)
	}
}

func TestAChangeATeamMayNotSeeIsOnlyAnnounced(t *testing.T) {
	tl := newTelling(t)
	tl.channel(tl.team, "C1", tl.alice, DestinationInput{Events: []string{EventProposal}})
	id := tl.asked(tl.task)
	tl.notice()
	require.Len(t, tl.cards(), 1)
	assert.Equal(t, "Late orders asks for a change", tl.cards()[0].Title)
	assert.Empty(t, tl.cards()[0].Fields)
	tl.exec(`UPDATE task_action_proposals SET status = 'rejected', decided_by = 'ada' WHERE id = $1`, id)
	tl.notice()
	assert.Equal(t, "Declined. Nothing changed.", tl.cards()[0].Body)
}

func TestAChangeThatWaitsSaysWhatItsCardSays(t *testing.T) {
	tl := newTelling(t)
	tl.allRead()
	tl.channel(tl.team, "C1", tl.alice, DestinationInput{Events: []string{EventProposal}})
	id := tl.asked(tl.task)
	tl.notice()
	fields := func() map[string]string {
		out := map[string]string{}
		for _, f := range tl.cards()[0].Fields {
			out[f.Label] = f.Value
		}
		return out
	}
	got := fields()
	for label, value := range map[string]string{"How": "Directly.", "Depends on it": `"checkout <!channel> *now*"`, "Risk": "Small change", "Undo": "Can be undone afterwards.", "Needs approval because": "it writes", "On": "payments <!channel>"} {
		assert.Equal(t, value, got[label], label)
	}
	assert.NotEmpty(t, got["Expires"])
	require.Len(t, tl.fake.Calls()[0].Out.Buttons, 1)
	assert.Equal(t, "Claim", tl.fake.Calls()[0].Out.Buttons[0].Label)

	tl.exec(`UPDATE task_action_proposals SET status = 'rejected' WHERE id = $1`, id)
	tl.notice()
	assert.NotContains(t, fields(), "Depends on it", "nobody decides any more")
}

func TestAChannelReadsOfAChangeWhatEachOfItsTeamsMaySee(t *testing.T) {
	for name, order := range map[string][2]string{"the first may view assets": {"seer", "blind"}, "the second may": {"blind", "seer"}} {
		t.Run(name, func(t *testing.T) {
			tl := newTelling(t)
			tl.svc.audience = teamsInTurn{&[]string{order[0], order[1]}}
			tl.svc.changes = changes{tl.world}
			out, err := tl.svc.composeChange(tl.ctx, &notice{ref: tl.asked(tl.task), status: actions.StatusPending, connectionID: tl.conn.ID, channelID: tl.twoTeams()}, chat.Limits{})
			require.NoError(t, err)
			assert.Contains(t, out.Card.Fields, chat.Field{Label: "Undo", Value: "Can be undone afterwards."})
			assert.Contains(t, out.Card.Fields, chat.Field{Label: "Depends on it", Value: "Marmot cannot tell"}, "one of its teams may not view assets")
		})
	}
}

// twoTeams has two teams use one channel, and returns it.
func (tl *telling) twoTeams() string {
	tl.t.Helper()
	var other string
	require.NoError(tl.t, tl.db.QueryRow(tl.ctx, `INSERT INTO teams (name) VALUES ('Others') RETURNING id::text`).Scan(&other))
	tl.exec(`INSERT INTO team_members (team_id, user_id, role, source) VALUES ($1, $2, 'owner', 'manual')`, other, tl.alice.ID)
	for _, team := range []string{tl.team, other} {
		tl.channel(team, "C1", tl.alice, DestinationInput{Events: []string{EventProposal}})
	}
	return "C1"
}

// teamsInTurn gives each team it is asked about the next kind of reader.
type teamsInTurn struct{ kinds *[]string }

func (a teamsInTurn) Audience(context.Context, string) (auth.Principal, error) {
	kind := (*a.kinds)[0]
	*a.kinds = (*a.kinds)[1:]
	may := []user.Permission{{ResourceType: "tasks", Action: "read"}}
	if kind == "seer" {
		may = append(may, user.Permission{ResourceType: "assets", Action: "view"})
	}
	return auth.NewUserPrincipal(&user.User{ID: uuid.NewString(), Username: kind, Active: true, Roles: []user.Role{{Name: kind, Permissions: may}}}), nil
}

func TestAChangeWhoseCardCannotBeReadSaysSo(t *testing.T) {
	tl := newTelling(t)
	tl.allRead()
	tl.noCard = true
	tl.channel(tl.team, "C1", tl.alice, DestinationInput{Events: []string{EventProposal}})
	tl.asked(tl.task)
	tl.notice()
	assert.Contains(t, tl.cards()[0].Fields, chat.Field{Label: "What manages it, what depends on it and whether it can be undone", Value: "Marmot cannot tell just now"})
}

func TestClaimingAChange(t *testing.T) {
	tl := newTelling(t)
	tl.allRead()
	tl.channel(tl.team, "C1", tl.alice, DestinationInput{Events: []string{EventProposal}})
	id := tl.asked(tl.task)
	tl.notice()
	on := tl.fake.Calls()[0].Ref
	claim := func(u *user.User, proposal string, on chat.Ref) (string, *chat.Outgoing) {
		reply, update, err := tl.svc.Claim(tl.ctx, tl.conn.ID, u.ID, proposal, on)
		require.NoError(t, err)
		return reply, update
	}
	gus := tl.person("gus", "user")
	tl.exec(`DELETE FROM user_roles WHERE user_id = $1`, gus.ID)
	for name, c := range map[string]struct {
		by       *user.User
		proposal string
		on       chat.Ref
	}{
		"someone who may do nothing": {gus, id, on},
		"another message":            {tl.alice, id, chat.Ref{ChannelID: "C2", MessageID: on.MessageID}},
		"another change":             {tl.alice, uuid.NewString(), on},
		"no id":                      {tl.alice, "x", on},
	} {
		reply, update := claim(c.by, c.proposal, c.on)
		assert.Contains(t, reply, "is not there any more", name)
		assert.Nil(t, update, name)
	}
	assert.Zero(t, tl.count(`chat_proposal_claims`))

	reply, update := claim(tl.bob, id, on)
	assert.Contains(t, reply, "https://marmot.example/actions/"+id)
	require.NotNil(t, update)
	assert.Contains(t, update.Card.Body, "bob is looking at it.")
	assert.Empty(t, update.Buttons)
	reply, update = claim(tl.alice, id, on)
	assert.Equal(t, "bob is already looking at it.", reply)
	assert.Nil(t, update)

	// Every other message about it says so too
	tl.notice()
	assert.Contains(t, tl.cards()[0].Body, "bob is looking at it.")
	tl.exec(`UPDATE task_action_proposals SET status = 'rejected' WHERE id = $1`, id)
	reply, _ = claim(tl.bob, id, on)
	assert.Equal(t, "That change no longer waits for approval.", reply)
}

func TestAMessageThatCouldNotBePostedIsTriedAgain(t *testing.T) {
	tl := newTelling(t)
	setting := tl.channel(tl.team, "C1", tl.alice, DestinationInput{Events: []string{EventResult}})
	tl.ran(tl.task, "succeeded", "completed")
	tl.fake.Fail = func(string, int) error { return errors.New("no answer from one-a") }
	tl.notice()
	tl.notice()
	assert.Len(t, tl.fake.Calls(), 1, "not at once")
	var said string
	require.NoError(t, tl.db.QueryRow(tl.ctx, `SELECT last_error FROM chat_destinations WHERE id = $1`, setting).Scan(&said))
	assert.NotEmpty(t, said)
	assert.NotContains(t, said, "one-a", "the token is no part of it")

	tl.now = tl.now.Add(time.Minute)
	tl.fake.Fail = nil
	tl.notice()
	tl.notice()
	assert.Len(t, tl.cards(), 1)
	assert.Zero(t, tl.count(`chat_destinations WHERE last_error IS NOT NULL`))

	// What was posted and could not be recorded is not posted again
	tl.exec(`ALTER TABLE chat_posts RENAME TO chat_posts_away`)
	tl.ran(tl.task, "succeeded", "completed")
	for range 3 {
		_ = tl.n.pass(tl.ctx)
	}
	assert.Len(t, tl.cards(), 2)
	tl.exec(`ALTER TABLE chat_posts_away RENAME TO chat_posts`)
	tl.notice()
	assert.Len(t, tl.cards(), 2)
	assert.Equal(t, 2, tl.count(`chat_posts WHERE kind = 'report'`))
}

// The person who saved the agent was told of C1. Its team then points the same setting at another channel.
func TestWhatAnAgentReceivedDoesNotFollowASettingToAnotherChannel(t *testing.T) {
	tl := newTelling(t)
	own := tl.channel(tl.team, "C1", tl.alice, DestinationInput{})
	tl.reportsTo(tl.task, own)
	tl.exec(`UPDATE tasks SET posts_received_to = $2 WHERE id = $1`, tl.task, tl.conn.ID+" C1")
	run := tl.ran(tl.task, "succeeded", "completed")
	tl.exec(`DELETE FROM task_run_steps WHERE run_id = $1`, run)
	tl.exec(`INSERT INTO task_run_steps (run_id, seq, kind, input) VALUES ($1, 1, 'note', $2::jsonb)`, run, `{"read_sensitive":false,"received":true,"posts_to":"`+tl.conn.ID+` C1"}`)
	tl.notice()
	require.Len(t, tl.cards(), 1)
	require.Equal(t, secretResult, tl.cards()[0].Body)

	_, err := tl.svc.UpdateDestination(tl.ctx, tl.as(tl.admin), tl.team, own, DestinationInput{ChannelID: "C2", Answers: true})
	require.NoError(t, err)
	tl.exec(`UPDATE chat_destinations SET updated_at = NOW() - interval '1 hour' WHERE id = $1`, own)
	tl.notice()
	require.Len(t, tl.cards(), 2, "C2 is told of the run")
	assert.NotContains(t, tl.cards()[1].Body, secretResult)
}

func TestAChannelWithANewIDIsNotToldAgain(t *testing.T) {
	tl := newTelling(t)
	tl.channel(tl.team, "C1", tl.alice, DestinationInput{Events: []string{EventResult}})
	tl.exec(`UPDATE tasks SET posts_received_to = $2 WHERE id = $1`, tl.task, tl.conn.ID+" C1")
	tl.ran(tl.task, "succeeded", "completed")
	tl.notice()
	require.NoError(t, tl.svc.store.channelChanged(tl.ctx, tl.conn.ID, chat.ChannelChange{Channel: chat.Channel{ID: "C9", Name: "data"}, Was: "C1"}, tl.now))
	tl.exec(`UPDATE chat_destinations SET updated_at = NOW() - interval '1 hour'`)
	tl.notice()
	assert.Len(t, tl.cards(), 1)
	assert.Equal(t, 1, tl.count(`tasks WHERE posts_received_to = '`+tl.conn.ID+` C9'`), "it is the same channel, so what an agent may post there moves along")
}

// Two replicas run while agents finish, and the one that posts stops with a message under way that the platform never took.
func TestTwoReplicasTellAChannelOnce(t *testing.T) {
	tl := newTelling(t)
	tl.reportsTo(tl.task, tl.channel(tl.team, "C1", tl.alice, DestinationInput{}))
	replicas := []*Service{tl.replica(tl.conns), tl.replica(NewConnections(tl.db, tl.encryptor, tl.platforms...))}
	for _, s := range replicas {
		s.listener.noticesEvery = 5 * time.Millisecond
		s.Start(tl.ctx)
		defer s.Stop()
	}
	for range 5 {
		tl.ran(tl.task, "succeeded", "completed")
	}
	eventually(t, "all are told", func() bool { return len(tl.cards()) == 5 })

	eventually(t, "somebody listens", func() bool { return holder(replicas[0]) != holder(replicas[1]) })
	first, second := replicas[0], replicas[1]
	if holder(second) {
		first, second = second, first
	}
	var once sync.Once
	dying := make(chan struct{})
	tl.fake.Fail = func(op string, _ int) error {
		died := false
		once.Do(func() { died = true })
		if died {
			close(dying)
			return chat.ErrUnreachable
		}
		return nil
	}
	tl.ran(tl.task, "failed", "")
	<-dying
	first.Stop()
	eventually(t, "the other one takes over and tells it", func() bool { return len(tl.cards()) == 6 })
	assert.True(t, holder(second) || len(tl.cards()) == 6)
	time.Sleep(100 * time.Millisecond)
	assert.Len(t, tl.cards(), 6)
	assert.Equal(t, 6, tl.count(`chat_posts WHERE kind = 'report'`))
	assert.True(t, strings.HasSuffix(tl.cards()[5].Title, "failed"))
}
