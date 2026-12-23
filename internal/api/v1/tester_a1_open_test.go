package v1

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/modelconn"
)

func init() {
	proofPaths = append(proofPaths, proofPath{name: "tester: what is left out", use: modelconn.UseChat, run: attackLeftOut})
}

func (p *proof) writtenUp(t *testing.T, canary string) (id, mrn string) {
	t.Helper()
	id = p.entry(t, "Sam", "confidential")
	mrn = p.one(t, `SELECT mrn FROM assets WHERE id = $1`, id)
	p.posted(t, http.MethodPost, "/api/v1/docs/entity/asset/pages?entity_id="+url.QueryEscape(mrn), map[string]any{"title": "Decision", "content": "We decided " + canary})
	return id, mrn
}

// attackLeftOut looks for what still goes out when only an address is left out, and for addresses that are not seen as one.
func attackLeftOut(t *testing.T, p *proof) {
	c := p.chatting(t)
	fetch := func(ids ...string) (string, any) { return "fetch", map[string]any{"ids": ids} }
	named := func(email func(string) string) func(*testing.T, string) (string, any) {
		return func(t *testing.T, canary string) (string, any) {
			_, a := p.owned(t, email(canary))
			return fetch(a)
		}
	}
	for _, a := range []struct {
		name  string
		plant func(t *testing.T, canary string) (string, any)
	}{
		{"a confidential entry read together with a table that has an address", func(t *testing.T, canary string) (string, any) {
			id, _ := p.writtenUp(t, canary)
			_, table := p.owned(t, "ann@example.com")
			return fetch(id, table)
		}},
		{"an agent's untraced result read together with a table that has an address", func(t *testing.T, canary string) (string, any) {
			agent, _ := p.ran(t, canary, "untraced")
			_, table := p.owned(t, "ann@example.com")
			return fetch(agent, table)
		}},
		{"an address whose name ends in an accent", named(func(s string) string { return s + "é@example.com" })},
		{"an address at a domain with an accent", named(func(s string) string { return s + "@bücher.example" })},
		{"an address inside a network with no dot", named(func(s string) string { return s + "@mail" })},
		{"an address with a quoted name", named(func(s string) string { return "\"" + s + " smith\"@example.com" })},
		{"a username that is an address, on a pipeline's run", func(t *testing.T, canary string) (string, any) {
			id := p.one(t, `INSERT INTO runs (pipeline_name, source_name, run_id, status, started_at, created_by) VALUES ('shop', 'shop', $1, 'completed', NOW(), $2) RETURNING id::text`, uuid.NewString(), canary+"@example.com")
			return "call_api", api("getRunsID", map[string]string{"id": id}, nil)
		}},
		{"what a plugin said of a change that waits, in the overview", func(t *testing.T, canary string) (string, any) {
			agent, run := p.ran(t, "nothing", "clean")
			p.one(t, `INSERT INTO task_action_proposals (task_id, run_id, source, action, risk, reversibility, manifest_digest, run_as_type, run_as_id, actor, origin, plan, target, approvals_required, expires_at)
				VALUES ($1, $2::uuid, 'desk', 'close_ticket', 1, 'undoable', 'x', 'user', 'x', 'agent', 'task_run:' || $2::uuid::text, jsonb_build_object('summary', $3::text, 'target', 'ticket'), 'ticket', 1, NOW() + INTERVAL '1 day') RETURNING id::text`, agent, run, "Close the ticket of "+canary)
			return "call_api", api("getTaskOverview", nil, nil)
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
			c.say(t, c.asker(t), "", person("look it up"), nil)
			assert.Empty(t, p.external.Find(held), "sent to a model outside the network under the default rule")
		})
	}
}
