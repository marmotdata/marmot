package assets

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/plugin"
)

// The fourth round, by the same tester: what a person's key and a second person do through the handlers.

const oldTable = "mrn://asset/table/postgresql/wh.raw.old"

// as calls a handler as a person.
func (e *pageEnv) as(who string, h http.HandlerFunc, id string, body map[string]any) {
	e.t.Helper()
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest(http.MethodPut, "/", bytes.NewReader(raw))
	r = r.WithContext(context.WithValue(e.t.Context(), common.PrincipalContextKey, auth.NewUserPrincipal(&user.User{ID: who, Username: who, Name: who})))
	r.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	h(rec, r)
	require.Less(e.t, rec.Code, 300, rec.Body.String())
}

const pageBob = "00000000-0000-0000-0000-000000000008"

// send is one good run of p with assets given in full.
func (e *pageEnv) send(in ...runs.CreateAssetInput) {
	e.t.Helper()
	r, err := e.pipelines.StartRun(e.t.Context(), "p", "postgresql", "tester", plugin.RawPluginConfig{})
	require.NoError(e.t, err)
	_, err = e.pipelines.ProcessEntities(e.t.Context(), r.RunID, in, nil, nil, nil, nil, "p", "postgresql")
	require.NoError(e.t, err)
	require.NoError(e.t, e.pipelines.CompleteRun(e.t.Context(), r.RunID, plugin.StatusCompleted, nil, ""))
}

func typed(typ string) runs.CreateAssetInput {
	m := oldTable
	return runs.CreateAssetInput{Name: "old", MRN: &m, Type: typ, Providers: []string{"PostgreSQL"}, Tags: []string{"raw"}}
}

func byMRN(more map[string]any) map[string]any {
	body := map[string]any{"mrn": oldTable, "name": "old", "type": "Table", "providers": []string{"PostgreSQL"}}
	for k, v := range more {
		body[k] = v
	}
	return body
}

func TestTester4_AKeyThatSendsAKeptAssetLeavesPeoplesTags(t *testing.T) {
	for name, tag := range map[string]func(e *pageEnv, id string){
		"added on its page": func(e *pageEnv, id string) {
			e.as(pageBob, e.h.updateAsset, id, map[string]any{"tags": []string{"raw", "month-end"}})
		},
		"added by the CLI or an agent": func(e *pageEnv, id string) {
			_, err := e.svc.AddTag(e.t.Context(), id, "month-end")
			require.NoError(e.t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newPageEnv(t)
			e.run("old", "new")
			id := e.table("old").ID
			tag(e, id)
			e.leave("old")
			require.Contains(t, e.table("old").Tags, "month-end")
			e.as(pageAna, e.h.upsertByMRN, "", byMRN(map[string]any{"tags": []string{"terraform"}}))
			assert.Contains(t, e.table("old").Tags, "month-end", "an asset sent again comes back with the words still on it")
			assert.Contains(t, e.table("old").Tags, "terraform")
		})
	}
}

// Both have the page of a kept asset open. On an asset a source describes, each keeps their own tag.
func TestTester4_TwoPeopleTagAKeptAssetFromPagesOpenAtOnce(t *testing.T) {
	for _, kept := range []bool{false, true} {
		t.Run(map[bool]string{false: "described", true: "kept"}[kept], func(t *testing.T) {
			e := newPageEnv(t)
			e.run("old", "new")
			id := e.table("old").ID
			e.as(pageAna, e.h.updateAsset, id, map[string]any{"user_description": "Refunds are left out"})
			if kept {
				e.leave("old")
			}
			e.as(pageBob, e.h.updateAsset, id, map[string]any{"tags": []string{"raw", "from-bob"}})
			e.as(pageAna, e.h.updateAsset, id, map[string]any{"tags": []string{"raw", "from-ana"}})
			assert.ElementsMatch(t, []string{"raw", "from-bob", "from-ana"}, e.table("old").Tags)
		})
	}
}

func TestTester4_TagsOnAnOrdinaryAsset(t *testing.T) {
	tags := func(tags ...string) runs.CreateAssetInput {
		in := typed("Table")
		in.Tags = tags
		return in
	}
	page := func(e *pageEnv, who string, tags ...string) {
		e.as(who, e.h.updateAsset, e.table("old").ID, map[string]any{"tags": tags})
	}
	for name, c := range map[string]struct {
		do   func(e *pageEnv)
		want []string
	}{
		"added": {func(e *pageEnv) { page(e, pageAna, "raw", "x") }, []string{"raw", "x"}},
		"added twice": {func(e *pageEnv) {
			page(e, pageAna, "raw", "x")
			page(e, pageAna, "raw", "x", "y")
		}, []string{"raw", "x", "y"}},
		"taken off": {func(e *pageEnv) {
			page(e, pageAna, "raw", "x", "y")
			page(e, pageAna, "raw", "y")
		}, []string{"raw", "y"}},
		"a person's first, then the source's too": {func(e *pageEnv) {
			page(e, pageAna, "raw", "x")
			e.send(tags("raw", "x"))
			page(e, pageAna, "raw", "x", "y")
			e.send(tags("raw"))
		}, []string{"raw", "x", "y"}},
		"both a person's and the source's, taken off": {func(e *pageEnv) {
			page(e, pageAna, "raw", "x")
			e.send(tags("raw", "x"))
			page(e, pageAna, "raw")
			e.send(tags("raw"))
		}, []string{"raw"}},
		"the same tag from two people, one takes it off": {func(e *pageEnv) {
			page(e, pageAna, "raw", "x")
			_, err := e.svc.AddTag(e.t.Context(), e.table("old").ID, "y")
			require.NoError(e.t, err)
			page(e, pageBob, "raw", "x", "y", "z")
			page(e, pageBob, "raw", "x", "y")
		}, []string{"raw", "x", "y"}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newPageEnv(t)
			e.send(tags("raw"))
			c.do(e)
			assert.ElementsMatch(t, c.want, e.table("old").Tags)
		})
	}
}

// Ana made one of the two by hand and tagged the other.
func TestTester4_AMergeOfAnEditAndAnAssetMadeByHand(t *testing.T) {
	for _, handInto := range []bool{false, true} {
		t.Run(map[bool]string{false: "by hand into the source's", true: "the source's into by hand"}[handInto], func(t *testing.T) {
			e := newPageEnv(t)
			e.run("old", "new")
			sourced := e.table("old").ID
			e.as(pageAna, e.h.updateAsset, sourced, map[string]any{"tags": []string{"raw", "month-end"}})
			e.as(pageAna, e.h.upsertByMRN, "", map[string]any{"mrn": "mrn://asset/table/postgresql/wh.raw.hand", "name": "hand", "type": "Sheet", "providers": []string{"PostgreSQL"}, "tags": []string{"mine"}, "metadata": map[string]any{"contact": "ana"}})
			hand := e.table("hand").ID
			from, into, name, typ := hand, sourced, "old", "Table"
			if handInto {
				from, into, name, typ = sourced, hand, "hand", "Sheet"
			}
			merged, err := e.svc.Merge(t.Context(), from, into)
			require.NoError(t, err)
			assert.Equal(t, name, *merged.Name, "the asset you keep changes its name")
			assert.Equal(t, typ, merged.Type, "the asset you keep changes its type")
			assert.Subset(t, merged.Tags, []string{"raw", "month-end", "mine"})
			assert.Equal(t, "ana", merged.Metadata["contact"])
			assert.Equal(t, "7", merged.Metadata["rows"])
		})
	}
}
