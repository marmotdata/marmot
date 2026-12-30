package assets

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

const pageAna = "00000000-0000-0000-0000-000000000001"

// pageEnv is Ana on the asset page, whose tag box saves with PUT /assets/{id} and the whole list of tags (saveTags in the page), next to a pipeline.
type pageEnv struct {
	t         *testing.T
	db        *pgxpool.Pool
	h         *Handler
	svc       asset.Service
	pipelines runs.Service
}

func newPageEnv(t *testing.T) *pageEnv {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `INSERT INTO users (id, username, name) VALUES ('`+pageAna+`', 'ana', 'Ana')`)
	require.NoError(t, err)
	svc := asset.NewService(asset.NewPostgresRepository(db, noRecorder{}))
	return &pageEnv{t: t, db: db, svc: svc,
		pipelines: runs.NewService(runs.NewPostgresRepository(db), svc, lineage.NewService(lineage.NewPostgresRepository(db), svc), nil, nil, noRecorder{}),
		h:         &Handler{assetService: svc, teamService: team.NewService(team.NewPostgresRepository(db)), details: assetdetail.NewStore(db)}}
}

// run is one good run of p that finds these tables, and gives its warnings.
func (e *pageEnv) run(names ...string) []string {
	e.t.Helper()
	r, err := e.pipelines.StartRun(e.t.Context(), "p", "postgresql", "tester", plugin.RawPluginConfig{})
	require.NoError(e.t, err)
	var in []runs.CreateAssetInput
	for _, n := range names {
		m, about := "mrn://asset/table/postgresql/wh.raw."+n, "from the source"
		in = append(in, runs.CreateAssetInput{Name: n, MRN: &m, Type: "Table", Providers: []string{"PostgreSQL"}, Description: &about, Metadata: map[string]any{"rows": "7"}, Tags: []string{"raw"}})
	}
	out, err := e.pipelines.ProcessEntities(e.t.Context(), r.RunID, in, nil, nil, nil, nil, "p", "postgresql")
	require.NoError(e.t, err)
	require.NoError(e.t, e.pipelines.CompleteRun(e.t.Context(), r.RunID, plugin.StatusCompleted, nil, ""))
	return out.Warnings
}

// leave takes the pipeline off a table as earlier releases did, so it stays for what people wrote on it alone.
func (e *pageEnv) leave(name string) {
	e.t.Helper()
	a := e.table(name)
	contribs, err := e.svc.Contributions(e.t.Context(), a.ID)
	require.NoError(e.t, err)
	for _, c := range contribs {
		if strings.HasPrefix(c.Writer, "run:") {
			left, err := e.svc.Withdraw(e.t.Context(), a.ID, c.Writer)
			require.NoError(e.t, err)
			require.True(e.t, left.Written)
		}
	}
	_, err = e.db.Exec(e.t.Context(), `UPDATE run_checkpoints SET operation = 'deleted' WHERE entity_mrn = $1`, *a.MRN)
	require.NoError(e.t, err)
}

func (e *pageEnv) table(name string) *asset.Asset {
	e.t.Helper()
	a, err := e.svc.GetByMRN(e.t.Context(), "mrn://asset/table/postgresql/wh.raw."+name)
	require.NoError(e.t, err)
	return a
}

func (e *pageEnv) save(id string, body map[string]any) {
	e.t.Helper()
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest(http.MethodPut, "/", bytes.NewReader(raw))
	r = r.WithContext(context.WithValue(e.t.Context(), common.PrincipalContextKey, auth.NewUserPrincipal(&user.User{ID: pageAna, Username: "ana", Name: "Ana"})))
	r.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	e.h.updateAsset(rec, r)
	require.Less(e.t, rec.Code, 300, rec.Body.String())
}

func TestTester2_ATagFromTheAssetPageLeavesAKeptAssetAsItWas(t *testing.T) {
	e := newPageEnv(t)
	e.run("old", "new")
	id := e.table("old").ID
	e.save(id, map[string]any{"user_description": "Refunds are left out"})
	e.leave("old")
	require.Equal(t, "7", e.table("old").Metadata["rows"], "kept as its source left it")
	e.save(id, map[string]any{"tags": []string{"raw", "month-end"}})
	assert.Equal(t, "7", e.table("old").Metadata["rows"], "a tag added on the page empties what the last source left")
}

func TestTester2_ATableTaggedOnItsPageIsWarnedAboutAndComesBackAsItWas(t *testing.T) {
	e := newPageEnv(t)
	e.run("old", "new")
	id := e.table("old").ID
	e.save(id, map[string]any{"user_description": "Refunds are left out", "tags": []string{"raw", "month-end"}})
	warnings := strings.Join(e.run("new"), " ")
	assert.Contains(t, warnings, "1 item people had written on", "no source describes it any more, and nobody is told")
	_, err := e.svc.Get(t.Context(), id)
	require.ErrorIs(t, err, asset.ErrAssetNotFound)
	e.run("old", "new")
	back := e.table("old")
	assert.Equal(t, id, back.ID)
	assert.Equal(t, "7", back.Metadata["rows"], "it is rewritten from the tags alone")
	assert.ElementsMatch(t, []string{"raw", "month-end"}, back.Tags)
	assert.Equal(t, "Refunds are left out", *back.UserDescription)
}

func TestTester2_ATagPutOnAndTakenOffOnThePageIsNobodysWord(t *testing.T) {
	e := newPageEnv(t)
	e.run("old", "new")
	id := e.table("old").ID
	e.save(id, map[string]any{"tags": []string{"raw", "x"}})
	e.save(id, map[string]any{"tags": []string{"raw"}})
	e.run("new")
	_, err := e.svc.Get(t.Context(), id)
	assert.ErrorIs(t, err, asset.ErrAssetNotFound, "only the source's own tag is left on it, and it stays for ever")
}

func TestTester2_AMergeKeepsTagsAddedOnBothPages(t *testing.T) {
	e := newPageEnv(t)
	e.run("old", "new")
	from, into := e.table("old").ID, e.table("new").ID
	e.save(from, map[string]any{"tags": []string{"raw", "from-old"}})
	e.save(into, map[string]any{"tags": []string{"raw", "from-new"}})
	merged, err := e.svc.Merge(t.Context(), from, into)
	require.NoError(t, err)
	assert.Contains(t, merged.Tags, "from-new")
	assert.Contains(t, merged.Tags, "from-old", "one person tagged both, and the merge drops a tag")
}
