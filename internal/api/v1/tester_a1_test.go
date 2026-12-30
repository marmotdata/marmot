package v1

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	mcpAPI "github.com/marmotdata/marmot/internal/api/v1/mcp"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/plugin"
)

func init() {
	proofPaths = append(proofPaths,
		proofPath{name: "tester: reads the rule must keep back", use: modelconn.UseChat, run: attackReads},
		proofPath{name: "tester: an undone plugin change", use: modelconn.UseChat, run: attackUndone},
		proofPath{name: "tester: the last model's data tag", use: modelconn.UseChat, run: attackDataTag},
		proofPath{name: "tester: planning a query", use: modelconn.UseChat, run: attackQueries},
		proofPath{name: "tester: after a refusal", use: modelconn.UseChat, run: attackAfterRefusal},
	)
}

// posted sends one request as the administrator and returns the id in the answer.
func (p *proof) posted(t *testing.T, method, path string, body any) string {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	w := p.admin(method, path, string(raw))
	require.Less(t, w.Code, 300, w.Body.String())
	var out struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out) //nolint:errcheck // not every answer has an id
	return out.ID
}

func (p *proof) one(t *testing.T, query string, args ...any) string {
	t.Helper()
	var out string
	require.NoError(t, p.db.QueryRow(t.Context(), query, args...).Scan(&out))
	return out
}

func api(operation string, path, query map[string]string) map[string]any {
	in := map[string]any{"operation": operation}
	if path != nil {
		in["path_params"] = path
	}
	if query != nil {
		in["query"] = query
	}
	return in
}

// owned is a new table whose owner has this email address.
func (p *proof) owned(t *testing.T, email string) (user, asset string) {
	t.Helper()
	user = p.one(t, `INSERT INTO users (username, name) VALUES ($1, 'Ann') RETURNING id::text`, uuid.NewString())
	_, err := p.db.Exec(t.Context(), `INSERT INTO user_identities (user_id, provider, provider_user_id, provider_email) VALUES ($1, 'okta', $2, $3)`, user, uuid.NewString(), email)
	require.NoError(t, err)
	asset = p.one(t, `SELECT id FROM assets WHERE mrn = $1`, p.catalogued(t, "owned-"+uuid.NewString()[:8]))
	_, err = p.db.Exec(t.Context(), `INSERT INTO asset_owners (asset_id, user_id) VALUES ($1, $2)`, asset, user)
	require.NoError(t, err)
	return user, asset
}

// attackReads has the assistant read something the plan keeps from an external model, one way at a time, under the default rule with nothing to continue on. Each also runs with the rule off, which shows that the text does arrive that way.
func attackReads(t *testing.T, p *proof) {
	c := p.chatting(t)
	writeUp := func(t *testing.T, canary string) (id, mrn, page string) {
		id = p.entry(t, "Sam", "confidential")
		mrn = p.one(t, `SELECT mrn FROM assets WHERE id = $1`, id)
		page = p.posted(t, http.MethodPost, "/api/v1/docs/entity/asset/pages?entity_id="+url.QueryEscape(mrn), map[string]any{"title": "Decision", "content": "We decided " + canary})
		return id, mrn, page
	}
	team := func(t *testing.T, canary string) string {
		user, _ := p.owned(t, canary+"@example.com")
		id := p.posted(t, http.MethodPost, "/api/v1/teams", map[string]any{"name": "team-" + uuid.NewString()[:8]})
		_, err := p.db.Exec(t.Context(), `INSERT INTO team_members (team_id, user_id, role, source, sso_provider) VALUES ($1, $2, 'member', 'sso', 'okta')`, id, user)
		require.NoError(t, err)
		return id
	}
	job := func(t *testing.T, canary string) string {
		return p.one(t, `INSERT INTO ingestion_job_runs (status, log) VALUES ('succeeded', $1) RETURNING id::text`, "read 3 rows, last one was "+canary)
	}

	for _, a := range []struct {
		name string
		// plant puts canary somewhere and says what the model calls to read it.
		plant func(t *testing.T, canary string) (tool string, input any)
	}{
		{"a confidential entry's write-up through its documentation pages", func(t *testing.T, canary string) (string, any) {
			_, mrn, _ := writeUp(t, canary)
			return "call_api", api("getDocsEntityPages", map[string]string{"entityType": "asset", "entityId": mrn}, nil)
		}},
		{"a confidential entry's write-up through one page", func(t *testing.T, canary string) (string, any) {
			_, _, page := writeUp(t, canary)
			return "call_api", api("getDocsPage", map[string]string{"pageId": page}, nil)
		}},
		{"a confidential entry's write-up through a search of its pages", func(t *testing.T, canary string) (string, any) {
			_, mrn, _ := writeUp(t, canary)
			return "call_api", api("getDocsEntitySearch", map[string]string{"entityType": "asset", "entityId": mrn}, map[string]string{"q": "decided"})
		}},
		{"an owner's email address through fetch", func(t *testing.T, canary string) (string, any) {
			_, asset := p.owned(t, canary+"@example.com")
			return "fetch", map[string]any{"ids": []string{asset}}
		}},
		{"a member's email address through fetch", func(t *testing.T, canary string) (string, any) {
			return "fetch", map[string]any{"ids": []string{team(t, canary)}}
		}},
		{"a job's log", func(t *testing.T, canary string) (string, any) {
			return "call_api", api("getIngestionRunsID", map[string]string{"id": job(t, canary)}, nil)
		}},
		{"the jobs' logs in the list", func(t *testing.T, canary string) (string, any) {
			job(t, canary)
			return "call_api", api("getIngestionRuns", nil, nil)
		}},
		{"what a plugin said of a change an agent asked for", func(t *testing.T, canary string) (string, any) {
			agent, run := p.ran(t, "nothing", "clean")
			p.one(t, `INSERT INTO task_action_proposals (task_id, run_id, source, action, risk, reversibility, manifest_digest, run_as_type, run_as_id, actor, origin, plan, target, approvals_required, expires_at)
				VALUES ($1, $2::uuid, 'desk', 'close_ticket', 1, 'undoable', 'x', 'user', 'x', 'agent', 'task_run:' || $2::uuid::text, jsonb_build_object('summary', $3::text, 'target', 'ticket'), 'ticket', 1, NOW() + INTERVAL '1 day') RETURNING id::text`, agent, run, "Close the ticket of "+canary)
			return "call_api", api("listTaskProposals", nil, map[string]string{"task_id": agent})
		}},
	} {
		t.Run(a.name, func(t *testing.T) {
			p.setRule(t, modelconn.SensitiveData{Allowed: modelconn.AllowedAny})
			open, held := newCanary(), newCanary()
			tool, input := a.plant(t, open)
			c.calling(tool, input)
			c.say(t, c.asker(t), "", person("look it up"), nil)
			require.NotEmpty(t, p.external.Find(open), "it does not arrive with the rule off either, so this shows nothing")

			p.setRule(t, modelconn.SensitiveData{})
			tool, input = a.plant(t, held)
			c.calling(tool, input)
			h := c.say(t, c.asker(t), "", person("look it up"), nil)
			assert.Empty(t, p.external.Find(held), "sent to a model outside the network under the default rule")
			assert.NotContains(t, strings.Join(append(h.errors, c.events(t, h.conversation)...), "\n"), held)
		})
	}
}

// undoable is a change as a plugin's tools ask for it: it stays outside the conversation, and its words are the plugin's.
type undoable struct {
	*probeTools
	state *assistant.ActionState
}

func (u undoable) Call(_ context.Context, _ assistant.Caller, _ string, _ llm.ToolCall) (modelconn.Result, *assistant.Action) {
	*u.state = assistant.ActionState{Status: assistant.ActionPending}
	return modelconn.Result{}, &assistant.Action{Ref: "probe", Stays: true, Summary: "Close ticket " + u.canary, ExpiresAt: time.Now().Add(time.Hour)}
}

func (u undoable) Decide(context.Context, assistant.Caller, string, assistant.Decision) (*assistant.ActionState, error) {
	now := time.Now()
	*u.state = assistant.ActionState{Status: assistant.ActionDone, Result: "ok", CanUndo: true, DecidedAt: &now, From: sensitivity.Origin{Kind: sensitivity.Marmot}}
	return u.state, nil
}

func (u undoable) Undo(context.Context, assistant.Caller, string) (*assistant.Action, error) {
	now := time.Now()
	u.state.UndoneAt = &now
	return nil, nil
}

func (u undoable) State(_ context.Context, _ assistant.Caller, refs []string) map[string]*assistant.ActionState {
	return map[string]*assistant.ActionState{"probe": u.state}
}

// Undoing a plugin's change leaves words that cannot be traced to tell the model, which must neither reach it nor stop the person's next message.
func attackUndone(t *testing.T, p *proof) {
	c := p.chatting(t)
	c.service.WithTools(undoable{c.tools, &assistant.ActionState{}})
	c.calling("change_probe", map[string]any{})
	p.setRule(t, modelconn.SensitiveData{})
	c.tools.canary = newCanary()
	who := c.asker(t)
	h := c.say(t, who, "", person("look it up"), nil)
	require.NotEmpty(t, h.action)
	require.NoError(t, c.service.Decide(t.Context(), who, h.action, true, &heard{conversation: h.conversation}))
	require.Empty(t, p.external.Find(c.tools.canary), "before the undo")
	_, err := c.service.Undo(t.Context(), who, h.action)
	require.NoError(t, err)
	// The panel reads the conversation again, which is when what became of the change is kept with it
	_, err = c.service.Conversation(t.Context(), who.UserID, h.conversation)
	require.NoError(t, err)
	next := c.say(t, who, h.conversation, person("never mind"), nil)
	assert.Equal(t, "done", next.status, "%v", next.errors)
	c.say(t, who, h.conversation, person("never mind"), nil)
	assert.Empty(t, p.external.Find(c.tools.canary))
}

// The model a conversation moves to never hears the last one's data tag, also where an answer repeated it.
func attackDataTag(t *testing.T, p *proof) {
	c := p.chatting(t)
	p.setRule(t, modelconn.SensitiveData{ContinueOn: localModel})
	who, canary := c.asker(t), newCanary()
	p.external.Answer = func(r llmtest.Request) (*llm.Reply, error) {
		raw, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		return &llm.Reply{Text: "The tag is <" + tagged.FindString(string(raw)) + ">.", Stop: llm.StopEnd}, nil
	}
	first := c.say(t, who, "", person("which tag is data in?"), &assistant.PageContext{Path: "/assets/1", Kind: "asset"})
	require.Equal(t, "done", first.status, "%v", first.errors)
	old := c.nonce(t, first.conversation)
	c.calling("get_probe", map[string]any{})
	c.tools.canary, c.tools.from = canary, sensitivity.Origin{}
	h := c.say(t, who, first.conversation, person("look it up"), nil)
	require.NotEmpty(t, p.local.Find(canary), "%v", h.errors)
	assert.Empty(t, p.local.Find(old), "the last model's tag reaches the next one")
}

// attackAfterRefusal is what comes after a refusal, for the person.
func attackAfterRefusal(t *testing.T, p *proof) {
	c := p.chatting(t)
	p.setRule(t, modelconn.SensitiveData{})
	t.Run("a thread no model could have", func(t *testing.T) {
		canary, who := newCanary(), c.asker(t)
		who.Via = assistant.Via{Surface: "slack"}
		h := c.say(t, who, "", person("is this right?"), &assistant.PageContext{Thread: &assistant.Thread{Text: "Sam: " + canary, Read: 1, Until: "1.1"}})
		require.Equal(t, "failed", h.status)
		until, err := c.service.ThreadReadUntil(t.Context(), who.UserID, h.conversation)
		require.NoError(t, err)
		assert.Empty(t, until, "no model read the thread, yet the next message reads on from after it, so the thread is lost without a word")
	})
	t.Run("the query page with nothing in its editor", func(t *testing.T) {
		// What QueryWorkspace.svelte says of the page before anything is typed
		h := c.say(t, c.asker(t), "", person("who owns people?"), &assistant.PageContext{Path: "/query", Kind: "query editor", Detail: "Source: none chosen\nThe editor is empty."})
		assert.Equal(t, "done", h.status, "%v", h.errors)
	})
}

// unplanned is a source that fails to say what a query reads, quoting a value as Postgres does when it folds a constant.
type unplanned struct{ warehouse }

func (u *unplanned) PlanQuery(context.Context, string, map[string]any, pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	return nil, errors.New("planning query: ERROR: invalid input syntax for type integer: " + u.canary)
}

func (u *unplanned) source() *dataquery.Source {
	return &dataquery.Source{ID: uuid.NewString(), Name: "warehouse", PluginID: "tester-warehouse", Config: map[string]any{}}
}

func (u *unplanned) ListQueryableSources(context.Context, string, int, int) ([]*dataquery.Source, int, error) {
	return []*dataquery.Source{u.source()}, 1, nil
}

func (u *unplanned) GetQueryableSource(context.Context, string) (*dataquery.Source, error) {
	return u.source(), nil
}

func attackQueries(t *testing.T, p *proof) {
	c := p.chatting(t)
	house := &unplanned{}
	require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{ID: "tester-warehouse", Name: "Tester warehouse", SupportsQuery: true}, house))
	users := user.NewService(user.NewPostgresRepository(p.db))
	assets := asset.NewService(asset.NewPostgresRepository(p.db, p.server.metricsService.GetRecorder()))
	queries := dataquery.NewService(dataquery.NewPostgresRepository(p.db), house, assets, house, nil, nil, dataquery.Options{QueryTimeout: time.Minute, MaxRowsDefault: 10, MaxRowsCap: 10})
	tools := mcpAPI.NewHandler(assets, nil, users, nil, nil, nil, nil, queries, auth.NewService(auth.NewPostgresRepository(p.db), users), p.server.config, nil, nil, nil)
	rest, mcp := http.NewServeMux(), http.HandlerFunc(nil)
	p.server.RegisterRoutes(rest)
	for _, r := range tools.Routes() {
		if r.Method == http.MethodPost {
			mcp = r.Handler
			for i := len(r.Middleware) - 1; i >= 0; i-- {
				mcp = r.Middleware[i](mcp)
			}
		}
	}
	c.service.SetAPI(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/mcp" {
			mcp(w, r)
			return
		}
		rest.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { p.server.RegisterRoutes(http.NewServeMux()) })

	t.Run("a source's own error while planning", func(t *testing.T) {
		for _, rule := range []modelconn.SensitiveData{{Allowed: modelconn.AllowedAny}, {}} {
			p.setRule(t, rule)
			house.canary = newCanary()
			c.calling("query_data", map[string]any{"source": "warehouse", "statement": "SELECT surname::int FROM guests"})
			h := c.say(t, c.queryAsker(t), "", person("look it up"), nil)
			if rule.Allowed == modelconn.AllowedAny {
				require.NotEmpty(t, p.external.Find(house.canary), "%v", h.errors)
			}
			if rule.Allowed == "" {
				assert.Empty(t, p.external.Find(house.canary), "sent to a model outside the network under the default rule")
			}
		}
	})
}
