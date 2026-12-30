package assets

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/plugin"
)

var (
	aPerson  = auth.NewUserPrincipal(&user.User{ID: pageAna, Username: "ana", Name: "Ana"})
	aMachine = auth.NewServiceAccountPrincipal("00000000-0000-0000-0000-000000000009", "terraform", nil, nil)
)

// newTakenOffEnv has pipelines that judge what people wrote as the server does.
func newTakenOffEnv(t *testing.T) *pageEnv {
	e := newProtectedEnv(t)
	e.svc = e.h.assetService
	e.h.assetRuleService = noLinks{}
	e.pipelines = runs.NewService(runs.NewPostgresRepository(e.db), e.svc, lineage.NewService(lineage.NewPostgresRepository(e.db), e.svc), nil, nil, noRecorder{})
	return e
}

// sends has a pipeline of that name find these tables and nothing else, and gives its warnings.
func (e *pageEnv) sends(pipeline string, names ...string) string {
	e.t.Helper()
	r, err := e.pipelines.StartRun(e.t.Context(), pipeline, "postgresql", "tester", plugin.RawPluginConfig{})
	require.NoError(e.t, err)
	var in []runs.CreateAssetInput
	for _, n := range names {
		m := "mrn://asset/table/postgresql/wh.raw." + n
		in = append(in, runs.CreateAssetInput{Name: n, MRN: &m, Type: "Table", Providers: []string{"PostgreSQL"}, Schema: map[string]any{"public": `[{"name":"total","type":"int"}]`}})
	}
	out, err := e.pipelines.ProcessEntities(e.t.Context(), r.RunID, in, nil, nil, nil, nil, pipeline, "postgresql")
	require.NoError(e.t, err)
	require.NoError(e.t, e.pipelines.CompleteRun(e.t.Context(), r.RunID, plugin.StatusCompleted, nil, ""))
	return strings.Join(out.Warnings, "\n")
}

// signedIn is the context of a request made with a sign-in to Marmot itself.
func signedIn(ctx context.Context, who auth.Principal) context.Context {
	return context.WithValue(context.WithValue(ctx, common.PrincipalContextKey, who), common.ContextKey("credential"), auth.Credential{Type: auth.CredentialSession})
}

func (e *pageEnv) takesOff(who auth.Principal, id, tag string) {
	e.t.Helper()
	raw, _ := json.Marshal(TagRequest{Tag: tag})
	r := httptest.NewRequest(http.MethodDelete, "/", bytes.NewReader(raw))
	r = r.WithContext(signedIn(e.t.Context(), who))
	r.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	e.h.removeTag(rec, r)
	require.Equal(e.t, http.StatusOK, rec.Code, rec.Body.String())
	assert.NotContains(e.t, e.table("old").Tags, tag)
}

func (e *pageEnv) writes(query string, args ...any) {
	e.t.Helper()
	_, err := e.db.Exec(e.t.Context(), query, args...)
	require.NoError(e.t, err)
}

// protectedOnce has the table go from p with what somebody wrote on it, and q make it again.
func (e *pageEnv) protectedOnce(write string) string {
	e.t.Helper()
	e.sends("p", "old", "new")
	e.writes(write, e.table("old").ID)
	e.sends("p", "new")
	warned := e.sends("q", "old", "new")
	require.Contains(e.t, e.table("old").Tags, "sensitive")
	return warned
}

const confidential = `UPDATE assets SET user_description = 'Confidential, zebra' WHERE id = $1`

func TestASensitiveTagAPersonTakesOffStaysOff(t *testing.T) {
	for name, write := range map[string]string{
		"a description":            confidential,
		"a note on another column": `INSERT INTO asset_field_annotations (asset_id, schema_name, field_path, description) VALUES ($1, 'public', 'gone', 'Holds the passport number')`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newTakenOffEnv(t)
			e.protectedOnce(write)
			e.takesOff(aPerson, e.table("old").ID, "sensitive")
			for range 3 {
				e.sends("q", "new")
				e.sends("q", "old", "new")
				assert.NotContains(t, e.table("old").Tags, "sensitive", "it left and came back")
			}
			e.sends("q", "new")
			e.sends("r", "old", "new")
			assert.NotContains(t, e.table("old").Tags, "sensitive", "a third pipeline")
			e.sends("r", "new")
			e.madeAgain(e.h.createAsset, http.MethodPost)
			assert.NotContains(t, e.table("old").Tags, "sensitive", "made by hand")
			require.NoError(t, e.svc.Delete(t.Context(), e.table("old").ID))

			e.sends("p", "old", "new")
			assert.NotContains(t, e.table("old").Tags, "sensitive", "its first source")
			e.sends("p", "new")
			e.sends("s", "old", "new")
			assert.NotContains(t, e.table("old").Tags, "sensitive", "the same words went once more")
		})
	}
}

// Whoever makes it by hand isn't shown the mark on a column it lacks, so the tag stands for it. Another pipeline has the mark itself, which a tag that is taken off says nothing of.
func TestATagThatStandsForAColumnMarkIsSettledOnlyWhereItStoodForIt(t *testing.T) {
	const mark = `INSERT INTO asset_field_annotations (asset_id, schema_name, field_path, pii) VALUES ($1, 'public', 'gone', true)`
	e := newTakenOffEnv(t)
	e.sends("p", "old", "new")
	e.writes(mark, e.table("old").ID)
	e.sends("p", "new")
	again := func() []string {
		e.madeAgain(e.h.createAsset, http.MethodPost)
		return e.table("old").Tags
	}
	require.Contains(t, again(), "sensitive")
	e.takesOff(aPerson, e.table("old").ID, "sensitive")
	require.NoError(t, e.svc.Delete(t.Context(), e.table("old").ID))
	assert.NotContains(t, again(), "sensitive")

	e = newTakenOffEnv(t)
	e.sends("p", "old", "new")
	e.writes(mark, e.table("old").ID)
	e.writes(confidential, e.table("old").ID)
	e.sends("p", "new")
	e.sends("q", "old", "new")
	e.takesOff(aPerson, e.table("old").ID, "sensitive")
	require.NoError(t, e.svc.Delete(t.Context(), e.table("old").ID))
	assert.Contains(t, again(), "sensitive", "the mark on the column was never settled")
}

func TestANewWordThatProtectsDoesSoAfterTheTagWasTakenOff(t *testing.T) {
	const other = `UPDATE assets SET user_description = 'Personal data of customers' WHERE id = $1`
	const term = `INSERT INTO asset_terms (asset_id, glossary_term_id, source) VALUES ($1, '00000000-0000-0000-0000-00000000000a', 'user')`
	for name, later := range map[string]func(e *pageEnv){
		"on the new item": func(e *pageEnv) {
			e.writes(other, e.table("old").ID)
			e.sends("q", "new")
		},
		"on the first, once it is back": func(e *pageEnv) {
			e.sends("q", "new")
			e.sends("p", "old", "new")
			e.writes(other, e.table("old").ID)
			e.sends("p", "new")
		},
		"on a column that was marked": func(e *pageEnv) {
			e.sends("q", "new")
			e.sends("p", "old", "new")
			e.writes(`INSERT INTO asset_field_annotations (asset_id, schema_name, field_path, pii) VALUES ($1, 'public', 'gone', true)`, e.table("old").ID)
			e.sends("p", "new")
		},
		"a tag typed by hand": func(e *pageEnv) {
			_, err := e.svc.AddTag(e.t.Context(), e.table("old").ID, "sensitive")
			require.NoError(e.t, err)
			e.sends("q", "new")
		},
		"a term": func(e *pageEnv) {
			e.writes(term, e.table("old").ID)
			e.sends("q", "new")
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTakenOffEnv(t)
			e.protectedOnce(confidential)
			e.takesOff(aPerson, e.table("old").ID, "sensitive")
			later(e)
			e.madeAgain(e.h.createAsset, http.MethodPost)
			assert.Contains(t, e.table("old").Tags, "sensitive")
		})
	}
	t.Run("a term linked once more", func(t *testing.T) {
		e := newTakenOffEnv(t)
		e.sends("p", "old", "new")
		first := e.table("old").ID
		e.writes(term, first)
		e.sends("p", "new")
		e.madeAgain(e.h.createAsset, http.MethodPost)
		e.takesOff(aPerson, e.table("old").ID, "sensitive")
		require.NoError(t, e.svc.Delete(t.Context(), e.table("old").ID))
		e.sends("p", "old", "new")
		e.writes(`DELETE FROM asset_terms WHERE asset_id = $1`, first)
		e.writes(term, first)
		e.sends("p", "new")
		e.madeAgain(e.h.createAsset, http.MethodPost)
		assert.Contains(t, e.table("old").Tags, "sensitive")
	})
}

func TestOnlyAPersonTakesASensitiveTagOffForGood(t *testing.T) {
	for name, off := range map[string]func(e *pageEnv, id string){
		"a service account": func(e *pageEnv, id string) { e.takesOff(aMachine, id, "sensitive") },
		"somebody who is not signed in": func(e *pageEnv, id string) {
			e.takesOff(auth.NewUserPrincipal(&user.User{ID: pageAna, Username: "anonymous"}), id, "sensitive")
		},
		"an agent": func(e *pageEnv, id string) {
			_, err := e.svc.RemoveTag(e.t.Context(), id, "sensitive")
			require.NoError(e.t, err)
		},
		"a pipeline that sends it without": func(e *pageEnv, id string) { e.sends("q", "old", "new") },
		"another tag":                      func(e *pageEnv, id string) { e.takesOff(aPerson, id, "other") },
	} {
		t.Run(name, func(t *testing.T) {
			e := newTakenOffEnv(t)
			e.protectedOnce(confidential)
			off(e, e.table("old").ID)
			e.sends("q", "new")
			e.sends("r", "old", "new")
			assert.Contains(t, e.table("old").Tags, "sensitive")
		})
	}
}

// The item q made waits with its tag, and so do the first one's words, which are beside the tag when somebody takes it off.
func TestATagTakenOffBesideTheWordsThemselvesProtectsTheNextItemStill(t *testing.T) {
	e := newTakenOffEnv(t)
	e.protectedOnce(confidential)
	e.sends("q", "new")
	e.sends("p", "old", "new")
	require.Equal(t, "Confidential, zebra", *e.table("old").UserDescription)
	require.Contains(t, e.table("old").Tags, "sensitive")
	e.takesOff(aPerson, e.table("old").ID, "sensitive")
	e.sends("p", "new")
	e.sends("p", "old", "new")
	assert.NotContains(t, e.table("old").Tags, "sensitive", "the words are there and protect it")
	e.sends("p", "new")
	e.sends("r", "old", "new")
	assert.Contains(t, e.table("old").Tags, "sensitive", "the words are not there")
}

// What waits with a tag Marmot put on doesn't bring it back either.
func TestATagTakenOffStaysOffTheOtherItemsOfTheName(t *testing.T) {
	e := newTakenOffEnv(t)
	e.protectedOnce(confidential)
	e.sends("q", "new")
	e.sends("r", "old", "new")
	require.Contains(t, e.table("old").Tags, "sensitive")
	e.takesOff(aPerson, e.table("old").ID, "sensitive")
	e.sends("r", "new")
	e.sends("q", "old", "new")
	assert.NotContains(t, e.table("old").Tags, "sensitive")
}

func (e *pageEnv) told(id string) string {
	e.t.Helper()
	a, err := e.svc.Get(e.t.Context(), id)
	require.NoError(e.t, err)
	r := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(context.WithValue(e.t.Context(), common.PrincipalContextKey, aPerson))
	raw, err := json.Marshal(e.h.enrichAssetResponse(r, a))
	require.NoError(e.t, err)
	return string(raw)
}

func TestAnAssetAndTheRunSayWhereItsSensitiveTagIsFrom(t *testing.T) {
	const says, warns = `"protected_by_earlier":true`, "`sensitive`"
	e := newTakenOffEnv(t)
	warned := e.protectedOnce(confidential)
	assert.Contains(t, warned, warns)
	assert.NotContains(t, warned, "zebra")
	id := e.table("old").ID
	told := e.told(id)
	assert.Contains(t, told, says)
	for _, secret := range []string{"zebra", "Confidential", "Ana"} {
		assert.NotContains(t, told, secret)
	}
	assert.NotContains(t, e.told(e.table("new").ID), says)
	assert.NotContains(t, e.sends("q", "old", "new"), warns, "said once")
	assert.Contains(t, e.told(id), says, "after its next run too")

	e.sends("q", "new")
	assert.Contains(t, e.sends("q", "old", "new"), warns)
	assert.Contains(t, e.told(e.table("old").ID), says, "it left and came back")

	e.takesOff(aPerson, e.table("old").ID, "sensitive")
	assert.NotContains(t, e.told(e.table("old").ID), says)
	_, err := e.svc.AddTag(t.Context(), e.table("old").ID, "sensitive")
	require.NoError(t, err)
	assert.NotContains(t, e.told(e.table("old").ID), says, "somebody put this one on")

	// A rename onto the MRN says so as well.
	e = newTakenOffEnv(t)
	e.sends("p", "old", "new")
	e.writes(confidential, e.table("old").ID)
	e.sends("p", "new")
	r, err := e.pipelines.StartRun(t.Context(), "p", "postgresql", "tester", plugin.RawPluginConfig{})
	require.NoError(t, err)
	m := oldTable
	out, err := e.pipelines.ProcessEntities(t.Context(), r.RunID, []runs.CreateAssetInput{{Name: "old", MRN: &m, Type: "Table", Providers: []string{"PostgreSQL"}, PreviousMRNs: []string{"mrn://asset/table/postgresql/wh.raw.new"}}}, nil, nil, nil, nil, "p", "postgresql")
	require.NoError(t, err)
	if assert.Contains(t, e.table("old").Tags, "sensitive") {
		assert.Contains(t, strings.Join(out.Warnings, "\n"), warns)
	}
}
