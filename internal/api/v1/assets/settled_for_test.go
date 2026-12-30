package assets

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/pkg/config"
)

const restTable = "mrn://asset/table/postgresql/wh.raw.new"

// anas is Ana's API key.
type anas struct{ user.Service }

func (anas) ValidateAPIKey(context.Context, string) (*user.User, error) { return aPerson.AsUser(), nil }

// sendsAt has a pipeline find these tables, by their MRNs, and nothing else.
func (e *pageEnv) sendsAt(pipeline string, tables ...runs.CreateAssetInput) {
	e.t.Helper()
	r, err := e.pipelines.StartRun(e.t.Context(), pipeline, "postgresql", "tester", plugin.RawPluginConfig{})
	require.NoError(e.t, err)
	_, err = e.pipelines.ProcessEntities(e.t.Context(), r.RunID, tables, nil, nil, nil, nil, pipeline, "postgresql")
	require.NoError(e.t, err)
	require.NoError(e.t, e.pipelines.CompleteRun(e.t.Context(), r.RunID, plugin.StatusCompleted, nil, ""))
}

func tableOf(m string, before ...string) runs.CreateAssetInput {
	return runs.CreateAssetInput{Name: m[strings.LastIndex(m, ".")+1:], MRN: &m, Type: "Table", Providers: []string{"PostgreSQL"}, PreviousMRNs: before}
}

func (e *pageEnv) tagged(m string) bool {
	e.t.Helper()
	a, err := e.svc.GetByMRN(e.t.Context(), m)
	require.NoError(e.t, err)
	return slices.Contains(a.Tags, "sensitive")
}

func (e *pageEnv) idOf(m string) string {
	e.t.Helper()
	a, err := e.svc.GetByMRN(e.t.Context(), m)
	require.NoError(e.t, err)
	return a.ID
}

func (e *pageEnv) saysOf(m, words string) {
	e.t.Helper()
	_, err := e.svc.Update(e.t.Context(), e.idOf(m), asset.UpdateInput{UserDescription: &words})
	require.NoError(e.t, err)
}

func (e *pageEnv) settles(m string) {
	e.t.Helper()
	require.True(e.t, e.tagged(m))
	_, err := e.svc.TakeTagOff(e.t.Context(), e.idOf(m), "sensitive")
	require.NoError(e.t, err)
	require.False(e.t, e.tagged(m))
}

// What an agent takes off comes back with the item, also when somebody has written something else on it since.
func TestNobodyButAPersonOnThePageSettlesASensitiveTag(t *testing.T) {
	taking := func(e *pageEnv, id string) *http.Request {
		raw, _ := json.Marshal(TagRequest{Tag: "sensitive"})
		r := httptest.NewRequest(http.MethodDelete, "/api/v1/assets/tags/"+id, bytes.NewReader(raw))
		r.SetPathValue("id", id)
		return r
	}
	for name, off := range map[string]func(e *pageEnv, id string) int{
		"a service account": func(e *pageEnv, id string) int { e.takesOff(aMachine, id, "sensitive"); return http.StatusOK },
		"an MCP client": func(e *pageEnv, id string) int {
			_, err := e.svc.RemoveTag(e.t.Context(), id, "sensitive")
			require.NoError(e.t, err)
			return http.StatusOK
		},
		"Ask Marmot": func(e *pageEnv, id string) int {
			rec := httptest.NewRecorder()
			e.h.removeTag(rec, taking(e, id).WithContext(signedIn(origin.WithAssistant(e.t.Context()), aPerson)))
			return rec.Code
		},
		"nobody knows how": func(e *pageEnv, id string) int {
			rec := httptest.NewRecorder()
			e.h.removeTag(rec, taking(e, id).WithContext(context.WithValue(e.t.Context(), common.PrincipalContextKey, aPerson)))
			return rec.Code
		},
		"a person's API key": func(e *pageEnv, id string) int {
			rec, r := httptest.NewRecorder(), taking(e, id)
			r.Header.Set("X-API-Key", "ana's")
			common.WithAuth(anas{}, nil, &config.Config{})(e.h.removeTag)(rec, r)
			return rec.Code
		},
	} {
		for _, next := range []string{"q", "r"} {
			t.Run(name+", then "+next, func(t *testing.T) {
				e := newTakenOffEnv(t)
				e.protectedOnce(confidential)
				require.Equal(t, http.StatusOK, off(e, e.table("old").ID))
				require.False(t, e.tagged(oldTable))
				e.saysOf(oldTable, "About orders")
				e.sends("q", "new")
				e.sends(next, "old", "new")
				assert.True(t, e.tagged(oldTable))
			})
		}
	}
}

// A person settles it for the item they look at. The one it was written on may have had its name once, or have the same in another zone.
func TestASensitiveTagIsSettledForOneItemAlone(t *testing.T) {
	const secret = "mrn://asset/table/postgresql/wh.raw.secret"
	in := func(zone string) string {
		m, err := mrn.ParseMRN(oldTable)
		require.NoError(t, err)
		return m.WithZone(zone).String()
	}
	rest := tableOf(restTable)
	away := func(t *testing.T) *pageEnv {
		e := newTakenOffEnv(t)
		e.sendsAt("p", tableOf(oldTable), rest)
		e.saysOf(oldTable, "Confidential")
		return e
	}
	t.Run("a new item under a former name", func(t *testing.T) {
		e := away(t)
		require.NoError(t, e.svc.MoveMRN(t.Context(), e.idOf(oldTable), secret, "renamed"))
		e.sendsAt("p", tableOf(secret), rest)
		e.sendsAt("p", rest)
		e.sendsAt("q", tableOf(oldTable), rest)
		e.settles(oldTable)
		e.sendsAt("r", tableOf(secret))
		assert.True(t, e.tagged(secret), "it was written on this one")
		e.sendsAt("q", rest)
		e.sendsAt("q", tableOf(oldTable), rest)
		assert.False(t, e.tagged(oldTable))
	})
	t.Run("another zone", func(t *testing.T) {
		e := away(t)
		e.sendsAt("p", rest)
		dev, prod := in("dev"), in("prod")
		again := func(m string) {
			e.t.Helper()
			name := "old"
			_, err := e.svc.Create(t.Context(), asset.CreateInput{Name: &name, MRN: &m, Type: "Table", Providers: []string{"PostgreSQL"}, CreatedBy: "ana"})
			require.NoError(t, err)
		}
		again(dev)
		again(prod)
		e.settles(dev)
		for m, want := range map[string]bool{dev: false, prod: true} {
			require.NoError(t, e.svc.Delete(t.Context(), e.idOf(m)))
			again(m)
			assert.Equal(t, want, e.tagged(m), m)
		}
	})
	t.Run("one the first was merged into", func(t *testing.T) {
		e := newTakenOffEnv(t)
		e.sendsAt("p", tableOf(oldTable), tableOf(secret), rest)
		e.saysOf(oldTable, "Confidential")
		e.sendsAt("p", tableOf(secret), rest)
		e.sendsAt("q", tableOf(oldTable), rest)
		e.settles(oldTable)
		e.sendsAt("q", rest)
		e.sendsAt("p", tableOf(oldTable), tableOf(secret), rest)
		e.saysOf(secret, "Confidential")
		_, err := e.svc.Merge(t.Context(), e.idOf(oldTable), e.idOf(secret))
		require.NoError(t, err)
		e.sendsAt("p", rest)
		e.sendsAt("r", tableOf(secret))
		assert.True(t, e.tagged(secret))
	})
	t.Run("itself under a new name", func(t *testing.T) {
		e := away(t)
		e.sendsAt("p", rest)
		e.sendsAt("q", tableOf(oldTable), rest)
		e.settles(oldTable)
		e.saysOf(oldTable, "About orders")
		e.sendsAt("q", tableOf(secret, oldTable), rest)
		assert.False(t, e.tagged(secret))
		e.sendsAt("q", rest)
		e.sendsAt("r", tableOf(secret, oldTable))
		assert.False(t, e.tagged(secret))
	})
}

func TestNothingToGuessFromIsLeftOfWhatIsForgotten(t *testing.T) {
	e := newTakenOffEnv(t)
	e.sends("p", "old", "new")
	first := e.table("old").ID
	e.saysOf(oldTable, "Confidential")
	e.sends("p", "new")
	e.sends("q", "old", "new")
	digests := func() (n int) {
		require.NoError(t, e.db.QueryRow(t.Context(), `SELECT count(*) FROM removed_marks WHERE said <> ''`).Scan(&n))
		return n
	}
	require.Equal(t, 1, digests())
	require.NoError(t, asset.NewPostgresRepository(e.db, noRecorder{}).ForgetPutAway(t.Context(), first))
	assert.Zero(t, digests())
	assert.True(t, e.tagged(oldTable))
	assert.Contains(t, e.told(e.table("old").ID), "protected_by_earlier")
}
