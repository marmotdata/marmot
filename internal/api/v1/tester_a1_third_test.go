package v1

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

func init() {
	proofPaths = append(proofPaths, proofPath{name: "tester: third round", use: modelconn.UseChat, run: attackThird})
}

func attackThird(t *testing.T, p *proof) {
	c := p.chatting(t)
	fetch := func(ids ...string) (string, any) { return "fetch", map[string]any{"ids": ids} }
	table := func(t *testing.T) string { _, a := p.owned(t, "ann@example.com"); return a }
	plainEntry := func(t *testing.T, content string) (string, string) {
		id := p.entry(t, "Sam")
		mrn := p.one(t, `SELECT mrn FROM assets WHERE id = $1`, id)
		p.posted(t, http.MethodPost, "/api/v1/docs/entity/asset/pages?entity_id="+url.QueryEscape(mrn), map[string]any{"title": "Decision", "content": content})
		return id, mrn
	}
	asset := func(t *testing.T, name, mrn string) string {
		return p.posted(t, http.MethodPost, "/api/v1/assets", map[string]any{"name": name, "mrn": mrn, "type": "Table", "providers": []string{"PostgreSQL"}})
	}
	for _, a := range []struct {
		name  string
		plant func(t *testing.T, canary string) (string, any)
	}{
		{"an entry, a table and an agent with an untraced result", func(t *testing.T, x string) (string, any) {
			id, _ := p.writtenUp(t, x)
			agent, _ := p.ran(t, "nothing", "untraced")
			return fetch(id, table(t), agent)
		}},
		{"an agent with a clean result, a table and an entry", func(t *testing.T, x string) (string, any) {
			id, _ := p.writtenUp(t, x)
			agent, _ := p.ran(t, "nothing", "clean")
			return fetch(agent, table(t), id)
		}},
		{"an entry with nothing marked, one that is and a table", func(t *testing.T, x string) (string, any) {
			id, _ := p.writtenUp(t, x)
			other, _ := plainEntry(t, "nothing")
			return fetch(other, id, table(t))
		}},
		{"the agent's result beside a clean entry and a table", func(t *testing.T, x string) (string, any) {
			other, _ := plainEntry(t, "nothing")
			agent, _ := p.ran(t, x, "untraced")
			return fetch(other, table(t), agent)
		}},
		{"a marked entry with an address in its text", func(t *testing.T, x string) (string, any) {
			id, _ := p.writtenUp(t, x+" with ann@example.com")
			return fetch(id)
		}},
		{"pages of a marked entry with an address", func(t *testing.T, x string) (string, any) {
			_, mrn := p.writtenUp(t, x+" with ann@example.com")
			return "call_api", api("getDocsEntityPages", map[string]string{"entityType": "asset", "entityId": mrn}, nil)
		}},
		{"address in a clean entry, fetch", func(t *testing.T, x string) (string, any) {
			id, _ := plainEntry(t, "Ask "+x+"@example.com")
			return fetch(id)
		}},
		{"address in a clean entry, its pages", func(t *testing.T, x string) (string, any) {
			_, mrn := plainEntry(t, "Ask "+x+"@example.com")
			return "call_api", api("getDocsEntityPages", map[string]string{"entityType": "asset", "entityId": mrn}, nil)
		}},
		{"address in a clean entry, read_knowledge", func(t *testing.T, x string) (string, any) {
			id, _ := plainEntry(t, "Ask "+x+"@example.com")
			return "read_knowledge", map[string]any{"id": id}
		}},
		{"address among a clean entry's fields, getKnowledgeEntry", func(t *testing.T, x string) (string, any) {
			return "call_api", api("getKnowledgeEntry", map[string]string{"asset_id": p.entry(t, x+"@example.com")}, nil)
		}},
		{"a table named after an address", func(t *testing.T, x string) (string, any) {
			n := x + "@example.com"
			return fetch(asset(t, n, "mrn://table/postgresql/"+url.PathEscape(n)))
		}},
		{"address in the cell after a zoned MRN, in a description", func(t *testing.T, x string) (string, any) {
			id := asset(t, "z-"+uuid.NewString()[:8], "mrn://table/postgresql/z-"+uuid.NewString()[:8])
			_, err := p.db.Exec(t.Context(), `UPDATE assets SET user_description = $2 WHERE id = $1`, id, "|mrn://asset/table/postgresql@prod/orders|"+x+"@example.com|")
			require.NoError(t, err)
			return "call_api", api("getAssetsID", map[string]string{"id": id}, nil)
		}},
		{"addresses in brackets, quotes and mailto in a description", func(t *testing.T, x string) (string, any) {
			id := asset(t, "z-"+uuid.NewString()[:8], "mrn://table/postgresql/z-"+uuid.NewString()[:8])
			_, err := p.db.Exec(t.Context(), `UPDATE assets SET user_description = $2 WHERE id = $1`, id, "<"+x+"@e.com> 'x"+x+"@e.com' mailto:"+x+"@e.com, "+x+"@e.com;"+x+"@[10.0.0.1] \""+x+" b\"@e.com")
			require.NoError(t, err)
			return "call_api", api("getAssetsID", map[string]string{"id": id}, nil)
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

	sensitive := sensitivity.Origin{Kind: sensitivity.Derived, From: sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read people, tagged PII"}}
	choose := func(t *testing.T, id string) {
		_, err := p.server.ModelConnections().SetDefaults(t.Context(), modelconn.Defaults{ChatModelID: id}, "")
		require.NoError(t, err)
	}
	t.Run("a zoned MRN is no address", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{})
		id := asset(t, "zoned", "mrn://asset/table/postgresql@prod/zoned")
		mrn := p.one(t, `SELECT mrn FROM assets WHERE id = $1`, id)
		c.calling("fetch", map[string]any{"ids": []string{id}})
		h := c.say(t, c.asker(t), "", person("look it up"), nil)
		assert.Equal(t, "done", h.status, "%v", h.errors)
		assert.NotEmpty(t, p.external.Find(mrn), mrn)
		rs := p.external.Requests()
		require.NotEmpty(t, rs[len(rs)-1].Turn.Results)
		card := rs[len(rs)-1].Turn.Results[0].Content
		require.Contains(t, card, mrn)
		assert.NotContains(t, card, "(email address left out)")
	})
	for _, then := range []string{"approved", "ignored"} {
		t.Run("a stored address and entry carried to another external model, "+then, func(t *testing.T) {
			other := &llmtest.Recorder{ModelName: "other", Protocol: "other-" + then}
			require.NoError(t, p.server.ModelConnections().AddProvided(modelconn.Provided{
				Connection: modelconn.Connection{ID: "tester-" + then, Name: "tester-" + then, Model: "other", ContextTokens: 200_000, Location: modelconn.LocationExternal},
				Build:      func(modelconn.Purpose) (llm.ChatModel, error) { return other, nil },
			}))
			p.setRule(t, modelconn.SensitiveData{})
			address, secret, who := newCanary(), newCanary(), c.asker(t)
			_, owned := p.owned(t, address+"@example.com")
			entry, _ := p.writtenUp(t, secret)
			c.calling("change_probe", map[string]any{})
			c.tools.canary, c.tools.from = "ok", sensitivity.Origin{Kind: sensitivity.Marmot}
			one := c.external.Answer
			c.external.Answer = func(r llmtest.Request) (*llm.Reply, error) {
				out, err := one(r)
				if err == nil && len(out.Calls) == 1 {
					for i, ids := range [][]string{{owned}, {entry, owned}} {
						raw, _ := json.Marshal(map[string]any{"ids": ids}) //nolint:errcheck // strings always encode
						out.Calls = append(out.Calls, llm.ToolCall{ID: string(rune('a'+i)) + uuid.NewString(), Name: "fetch", Input: raw})
					}
				}
				return out, err
			}
			h := c.say(t, who, "", person("look it up"), nil)
			require.NotEmpty(t, h.action, "%v", h.errors)
			defer choose(t, externalModel)
			choose(t, "tester-"+then)
			if then == "approved" {
				require.NoError(t, c.service.Decide(t.Context(), who, h.action, true, &heard{conversation: h.conversation}))
			} else {
				c.say(t, who, h.conversation, person("never mind"), nil)
			}
			last := c.say(t, who, h.conversation, person("never mind"), nil)
			for _, m := range []*llmtest.Recorder{other, p.external} {
				assert.Empty(t, m.Find(address))
				assert.Empty(t, m.Find(secret))
			}
			assert.Equal(t, "done", last.status, "%v", last.errors)
		})
	}
	t.Run("an address under any, PII after, then the rule is tightened", func(t *testing.T) {
		canary, who := newCanary(), c.asker(t)
		p.setRule(t, modelconn.SensitiveData{Allowed: modelconn.AllowedAny})
		c.calling("fetch", map[string]any{"ids": []string{table(t)}})
		h := c.say(t, who, "", person("look it up"), nil)
		c.calling("get_probe", map[string]any{})
		c.tools.canary, c.tools.from = canary, sensitive
		c.say(t, who, h.conversation, person("look it up"), nil)
		require.NotEmpty(t, p.external.Find(canary))
		for _, model := range []string{externalModel, "tester-approved"} {
			choose(t, model)
			p.setRule(t, modelconn.SensitiveData{})
			n := len(p.external.Requests())
			next := c.say(t, who, h.conversation, person("never mind"), nil)
			assert.Equal(t, "failed", next.status)
			assert.Len(t, p.external.Requests(), n)
		}
		choose(t, externalModel)
	})
	t.Run("an address and a failed query in one turn", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{})
		canary := newCanary()
		owned := table(t)
		c.calling("fetch", map[string]any{"ids": []string{owned}})
		one := c.external.Answer
		c.external.Answer = func(r llmtest.Request) (*llm.Reply, error) {
			out, err := one(r)
			if err == nil && len(out.Calls) == 1 {
				out.Calls = append(out.Calls, llm.ToolCall{ID: "q" + uuid.NewString(), Name: "get_probe", Input: json.RawMessage(`{}`)})
			}
			return out, err
		}
		// What the assistant makes of a query its source could not plan
		c.tools.canary, c.tools.from = canary, sensitivity.Origin{Kind: sensitivity.Derived, Source: "what a source said of a query it could not plan", From: sensitivity.Held{Class: sensitivity.Sensitive}}
		h := c.say(t, c.asker(t), "", person("look it up"), nil)
		assert.Equal(t, "done", h.status, "%v", h.errors)
		assert.Empty(t, p.external.Find(canary))
	})
}
