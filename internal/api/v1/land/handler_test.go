package land

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/land"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

// users knows one key, whose owner may view assets or not.
type users struct {
	user.Service
	may bool
}

func (u users) ValidateAPIKey(_ context.Context, key string) (*user.User, error) {
	if key != "k" {
		return nil, user.ErrInvalidAPIKey
	}
	return &user.User{ID: "u", Username: "u", Active: true}, nil
}

func (u users) HasPermission(_ context.Context, _, resource, action string) (bool, error) {
	return u.may && resource == "assets" && action == "view", nil
}

// whole sees everything.
type whole struct{ but }

func (whole) SeesEverything(context.Context, auth.Principal) (bool, error) { return true, nil }

// but sees everything but some assets.
type but []string

func (but) SeesEverything(context.Context, auth.Principal) (bool, error) { return false, nil }
func (b but) Sees(_ context.Context, _ auth.Principal, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = !slices.Contains(b, id)
	}
	return out, nil
}

func ask(t *testing.T, h *Handler, key, target string, has ...string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	for _, r := range h.Routes() {
		handler := r.Handler
		for i := len(r.Middleware) - 1; i >= 0; i-- {
			handler = r.Middleware[i](handler)
		}
		mux.HandleFunc(r.Method+" "+r.Path, handler)
	}
	r := httptest.NewRequest(http.MethodGet, target, nil)
	if key != "" {
		r.Header.Set("X-API-Key", key)
	}
	for _, tag := range has {
		r.Header.Set("If-None-Match", tag)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func TestTheLandAsksForTheRightToViewAssets(t *testing.T) {
	h := NewHandler(land.NewStore(nil, whole{}), users{}, nil, &config.Config{})
	for _, target := range []string{path, path + "/" + uuid.NewString(), path + "/where?ids=a"} {
		assert.Equal(t, http.StatusForbidden, ask(t, h, "k", target).Code)
		assert.Equal(t, http.StatusUnauthorized, ask(t, h, "wrong", target).Code)
	}
}

func TestHiddenUnknownAndGoneAnswerAlike(t *testing.T) {
	db := pgtest.TempDB(t)
	exec := func(sql string) {
		t.Helper()
		_, err := db.Exec(t.Context(), sql)
		require.NoError(t, err)
	}
	exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT s || n, 't' || n, 'mrn://asset/table/postgresql/shop.' || s || '.t' || n, 'Table', '{PostgreSQL}', 'test' FROM unnest('{sales,hr,crm,web,old}'::text[]) s, generate_series(1, 14) n`)
	require.NoError(t, land.Refresh(t.Context(), db))
	id := func(name string) (id string) {
		t.Helper()
		require.NoError(t, db.QueryRow(t.Context(), `SELECT id::text FROM land_places WHERE name = $1`, name).Scan(&id))
		return id
	}
	gone := id("old")
	exec(`DELETE FROM assets WHERE id LIKE 'old%'`)
	require.NoError(t, land.Refresh(t.Context(), db))
	all := NewHandler(land.NewStore(db, whole{}), users{may: true}, nil, &config.Config{})
	seen := ask(t, all, "k", path+"/"+id("sales")+"?limit=3")
	require.Equal(t, http.StatusOK, seen.Code, seen.Body.String())
	assert.Equal(t, "no-store", seen.Header().Get("Cache-Control"))
	var in land.Inside
	require.NoError(t, json.Unmarshal(seen.Body.Bytes(), &in))
	assert.Equal(t, 14, in.Things)
	assert.Len(t, in.Members, 3)
	assert.NotEmpty(t, in.Next)

	part := NewHandler(land.NewStore(db, but{"sales1"}), users{may: true}, nil, &config.Config{})
	unknown := ask(t, all, "k", path+"/"+uuid.NewString())
	require.Equal(t, http.StatusNotFound, unknown.Code)
	for name, w := range map[string]*httptest.ResponseRecorder{
		"gone": ask(t, all, "k", path+"/"+gone), "no id": ask(t, all, "k", path+"/x"), "another's": ask(t, part, "k", path+"/"+id("sales")), "unknown to part": ask(t, part, "k", path+"/"+uuid.NewString()),
	} {
		assert.Equal(t, unknown.Code, w.Code, name)
		assert.Equal(t, unknown.Body.String(), w.Body.String(), name)
		assert.Equal(t, unknown.Header(), w.Header(), name)
	}
}

func TestWhereThingsLie(t *testing.T) {
	db := pgtest.TempDB(t)
	exec := func(sql string) {
		t.Helper()
		_, err := db.Exec(t.Context(), sql)
		require.NoError(t, err)
	}
	exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT s || n, 't' || n, 'mrn://asset/table/postgresql/shop.' || s || '.t' || n, 'Table', '{PostgreSQL}', 'test' FROM unnest('{sales,hr,crm,web,old}'::text[]) s, generate_series(1, 40) n`)
	exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT 'big' || w || n, w || '_' || n, 'mrn://asset/table/postgresql/shop.big.' || w || '_' || n, 'Table', '{PostgreSQL}', 'test' FROM unnest('{order,user,bill,cart}'::text[]) w, generate_series(1, 30) n`)
	exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('lone', 'lone', 'mrn://asset/bucket/s3/lone', 'Bucket', '{S3}', 'test')`)
	require.NoError(t, land.Refresh(t.Context(), db))
	exec(`DELETE FROM assets WHERE id = 'crm1'`)
	place := func(id string) string {
		t.Helper()
		var at string
		require.NoError(t, db.QueryRow(t.Context(), `SELECT place_id::text FROM land_members WHERE asset_id = $1`, id).Scan(&at))
		return at
	}
	where := func(h *Handler, ids string) []land.Whereabouts {
		t.Helper()
		w := ask(t, h, "k", path+"/where?ids="+ids)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		var got land.Where
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
		require.NotNil(t, got.Things)
		return got.Things
	}
	all := NewHandler(land.NewStore(db, whole{}), users{may: true}, nil, &config.Config{})
	got := where(all, "web2,crm1,nobody,lone,bigorder1,sales1,web2")
	require.Len(t, got, 3, "%v", got)
	assert.Equal(t, land.Whereabouts{ID: "web2", Place: place("web2")}, got[0])
	assert.Equal(t, "bigorder1", got[1].ID)
	assert.Equal(t, place("bigorder1"), got[1].Place)
	assert.NotEmpty(t, got[1].Inner)
	assert.Equal(t, "sales1", got[2].ID)
	assert.JSONEq(t, `{"things":[]}`, ask(t, all, "k", path+"/where?ids=crm1").Body.String())

	// Who sees a part gets the ids of their own land, which open, and learns nothing of the rest
	part := NewHandler(land.NewStore(db, but{"web2"}), users{may: true}, nil, &config.Config{})
	got = where(part, "web2,hr1,nobody")
	require.Len(t, got, 1)
	assert.Equal(t, "hr1", got[0].ID)
	assert.NotEqual(t, place("hr1"), got[0].Place)
	assert.Equal(t, http.StatusOK, ask(t, part, "k", path+"/"+got[0].Place).Code)

	assert.Equal(t, http.StatusBadRequest, ask(t, all, "k", path+"/where").Code)
	assert.Equal(t, http.StatusBadRequest, ask(t, all, "k", path+"/where?ids="+strings.Repeat("a,", land.MostWhere)+"a").Code)
}

func TestAnUnchangedLandIsNotSentAgain(t *testing.T) {
	db := pgtest.TempDB(t)
	exec := func(sql string) {
		t.Helper()
		_, err := db.Exec(t.Context(), sql)
		require.NoError(t, err)
	}
	exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT s || n, 't' || n, 'mrn://asset/table/postgresql/shop.' || s || '.t' || n, 'Table', '{PostgreSQL}', 'test' FROM unnest('{sales,hr,crm,web,old}'::text[]) s, generate_series(1, 14) n`)
	require.NoError(t, land.Refresh(t.Context(), db))
	var id string
	require.NoError(t, db.QueryRow(t.Context(), `SELECT id::text FROM land_places WHERE name = 'sales'`).Scan(&id))
	all := NewHandler(land.NewStore(db, whole{}), users{may: true}, nil, &config.Config{})
	for _, target := range []string{path, path + "/" + id} {
		tag := ask(t, all, "k", target).Header().Get("ETag")
		require.NotEmpty(t, tag)
		again := ask(t, all, "k", target, tag)
		assert.Equal(t, http.StatusNotModified, again.Code)
		assert.Empty(t, again.Body.String())
		assert.Equal(t, http.StatusUnauthorized, ask(t, all, "wrong", target, tag).Code)
		assert.Equal(t, http.StatusForbidden, ask(t, NewHandler(land.NewStore(db, whole{}), users{}, nil, &config.Config{}), "k", target, tag).Code)

		// Who sees a part is not told whether the whole changed
		part := NewHandler(land.NewStore(db, but{"sales1"}), users{may: true}, nil, &config.Config{})
		seen := ask(t, part, "k", target, tag)
		assert.NotEqual(t, http.StatusNotModified, seen.Code)
		assert.Empty(t, seen.Header().Get("ETag"))

		// A new name that moves nothing is a change all the same
		exec(`UPDATE assets SET name = name || 'x' WHERE id = 'sales2'`)
		require.NoError(t, land.Refresh(t.Context(), db))
		after := ask(t, all, "k", target, tag)
		assert.Equal(t, http.StatusOK, after.Code)
		assert.NotEqual(t, tag, after.Header().Get("ETag"))
	}
}

// TestWhoSeesAPartIsAnsweredAsIfTheRestHadNeverBeen compares whole answers, with their headers, before and after what is hidden is taken away. What they send of an earlier answer changes nothing.
func TestWhoSeesAPartIsAnsweredAsIfTheRestHadNeverBeen(t *testing.T) {
	db := pgtest.TempDB(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := db.Exec(t.Context(), sql, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT s || n, 't' || n, 'mrn://asset/table/postgresql/shop.' || s || '.t' || n, 'Table', '{PostgreSQL}', 'test' FROM unnest('{sales,hr,crm,web,old}'::text[]) s, generate_series(1, 14) n`)
	exec(`INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES ('11111111-1111-4111-8111-111111111111', now(), 'COMPLETE', '{}')`)
	exec(`INSERT INTO lineage_edges (event_id, source_mrn, target_mrn, type) SELECT '11111111-1111-4111-8111-111111111111', 'mrn://asset/table/postgresql/shop.' || a, 'mrn://asset/table/postgresql/shop.' || b, 'FEEDS' FROM (VALUES ('sales.t1', 'hr.t1'), ('hr.t1', 'crm.t1'), ('web.t1', 'crm.t2'), ('old.t1', 'web.t1')) l(a, b)`)
	exec(`UPDATE assets SET description = 'x' WHERE id ~ '^(hr|old|crm)'`)
	pass := func() {
		t.Helper()
		require.NoError(t, land.Refresh(t.Context(), db))
		require.NoError(t, land.Mark(t.Context(), db))
	}
	pass()
	hidden := but{"hr1", "old1", "old2", "old3", "web9"}
	whole := ask(t, NewHandler(land.NewStore(db, whole{}), users{may: true}, nil, &config.Config{}), "k", path)
	tag := whole.Header().Get("ETag")
	require.NotEmpty(t, tag)
	part := NewHandler(land.NewStore(db, hidden), users{may: true}, nil, &config.Config{})
	var o land.Overview
	require.NoError(t, json.Unmarshal(ask(t, part, "k", path).Body.Bytes(), &o))
	require.Len(t, o.Places, 5)
	targets := []string{path, path + "/" + uuid.NewString(), path + "/where?ids=hr1,hr2,none"}
	for _, p := range o.Places {
		targets = append(targets, path+"/"+p.ID)
	}
	answers := func(h *Handler) (out []*httptest.ResponseRecorder) {
		for _, target := range targets {
			out = append(out, ask(t, h, "k", target), ask(t, h, "k", target, tag), ask(t, h, "k", target, "*"))
		}
		return out
	}
	with := answers(part)
	exec(`DELETE FROM lineage_edges WHERE EXISTS (SELECT 1 FROM assets WHERE id = ANY($1) AND mrn IN (source_mrn, target_mrn))`, []string(hidden))
	exec(`DELETE FROM assets WHERE id = ANY($1)`, []string(hidden))
	for _, again := range []bool{false, true} {
		if again {
			pass()
		}
		for i, w := range answers(NewHandler(land.NewStore(db, but{}), users{may: true}, nil, &config.Config{})) {
			assert.Equal(t, w.Code, with[i].Code, targets[i/3])
			assert.Equal(t, w.Body.String(), with[i].Body.String(), targets[i/3])
			assert.Equal(t, w.Header(), with[i].Header(), targets[i/3])
			assert.NotEqual(t, http.StatusNotModified, w.Code)
			assert.Empty(t, w.Header().Get("ETag"))
		}
	}
}
