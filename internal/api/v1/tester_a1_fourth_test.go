package v1

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/modelconn"
)

func init() {
	proofPaths = append(proofPaths, proofPath{name: "tester: fourth round", use: modelconn.UseChat, run: attackFourth})
}

// attackFourth looks for addresses that still go out of a knowledge entry, beside a zone or written as part of a link.
func attackFourth(t *testing.T, p *proof) {
	c := p.chatting(t)
	written := func(t *testing.T, content string, tags ...string) (id, mrn string) {
		id = p.entry(t, "Sam", tags...)
		mrn = p.one(t, `SELECT mrn FROM assets WHERE id = $1`, id)
		p.posted(t, http.MethodPost, "/api/v1/docs/entity/asset/pages?entity_id="+url.QueryEscape(mrn), map[string]any{"title": "Decision", "content": content})
		return id, mrn
	}
	read := func(content func(string) string) func(*testing.T, string) (string, any) {
		return func(t *testing.T, x string) (string, any) {
			id, _ := written(t, content(x))
			return "read_knowledge", map[string]any{"id": id}
		}
	}
	asset := func(t *testing.T, name, mrn string) string {
		return p.posted(t, http.MethodPost, "/api/v1/assets", map[string]any{"name": name, "mrn": mrn, "type": "Table", "providers": []string{"PostgreSQL"}})
	}
	for _, a := range []struct {
		name  string
		plant func(t *testing.T, canary string) (string, any)
	}{
		{"read_knowledge asked for a table named after an address", func(t *testing.T, x string) (string, any) {
			return "read_knowledge", map[string]any{"id": asset(t, x+"@example.com", "mrn://asset/table/postgresql/t-"+uuid.NewString()[:8])}
		}},
		{"a marked entry with an address, read_knowledge", func(t *testing.T, x string) (string, any) {
			id, _ := written(t, "Ask "+x+"@example.com", "confidential")
			return "read_knowledge", map[string]any{"id": id}
		}},
		{"words of a marked entry with an address, read_knowledge", func(t *testing.T, x string) (string, any) {
			id, _ := written(t, x+", ask ann@example.com", "confidential")
			return "read_knowledge", map[string]any{"id": id}
		}},
		{"words of a marked entry with an address, getKnowledgeEntry", func(t *testing.T, x string) (string, any) {
			return "call_api", api("getKnowledgeEntry", map[string]string{"asset_id": p.entry(t, x+" ann@example.com", "confidential")}, nil)
		}},
		{"an entry whose description has an address, beside a table named after it", func(t *testing.T, x string) (string, any) {
			id := asset(t, x+"@example.com", "mrn://asset/table/postgresql/t-"+uuid.NewString()[:8])
			entry := p.entry(t, "Sam")
			_, err := p.db.Exec(t.Context(), `UPDATE assets SET user_description = $2 WHERE id = $1`, entry, "About "+x+"@example.com")
			require.NoError(t, err)
			return "fetch", map[string]any{"ids": []string{entry, id}}
		}},
		{"an address escaped twice in a link", read(func(s string) string {
			return "https://example.com/login?next=%2Fu%3Fby%3D" + s + "%2540example.com"
		})},
		{"an escaped address whose name ends in an accent", read(func(s string) string { return "https://example.com/?by=" + s + "é%40example.com" })},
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
	t.Run("the answer to an approved change of an entry", func(t *testing.T) {
		for _, tags := range [][]string{nil, {"confidential"}} {
			p.setRule(t, modelconn.SensitiveData{})
			canary, who := newCanary(), c.asker(t)
			id := p.entry(t, canary+"@example.com", tags...)
			in := api("postKnowledgeEntryStatus", map[string]string{"asset_id": id}, nil)
			in["body"] = map[string]any{"from": "accepted", "to": "proposed"}
			c.calling("call_api", in)
			h := c.say(t, who, "", person("look it up"), nil)
			require.NotEmpty(t, h.action, "%v", h.errors)
			next := &heard{conversation: h.conversation}
			require.NoError(t, c.service.Decide(t.Context(), who, h.action, true, next))
			require.Equal(t, "done", p.one(t, `SELECT status FROM assistant_actions WHERE id = $1`, h.action))
			assert.Empty(t, p.external.Find(canary))
		}
	})
	t.Run("the title of the page that is open", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{})
		canary := newCanary()
		c.calling("get_probe", map[string]any{})
		c.say(t, c.asker(t), "", person("look it up"), &assistant.PageContext{Path: "/knowledge/1", Kind: "knowledge entry", Title: canary + "@example.com"})
		assert.Empty(t, p.external.Find(canary))
	})
	t.Run("ordinary text of an entry stays whole", func(t *testing.T) {
		p.setRule(t, modelconn.SensitiveData{})
		for _, said := range []string{
			"See [orders](/discover/table/postgresql%40prod/orders) first",
			"See mrn://asset/table/postgresql@prod/orders first",
		} {
			mark := newCanary()
			id, _ := written(t, mark+" "+said)
			c.calling("read_knowledge", map[string]any{"id": id})
			c.say(t, c.asker(t), "", person("look it up"), nil)
			assert.NotEmpty(t, p.external.Find(mark), said)
			assert.NotEmpty(t, p.external.Find(mark+" "+said), "a word that is no address was left out: %s", said)
		}
	})
}
