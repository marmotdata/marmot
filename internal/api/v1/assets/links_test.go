package assets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetlinks"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

func identifierOf(t *testing.T, address string) pluginsdk.Identifier {
	t.Helper()
	i, ok := pluginsdk.HostIdentifier(address)
	require.True(t, ok)
	return i
}

func TestLinksOfAnAsset(t *testing.T) {
	db := pgtest.TempDB(t)
	const cluster = "kubernetes:1"
	inside := identifierOf(t, "loki.monitoring.svc:3100")
	links := assetlinks.New(db, nil)
	record := func(pipeline string, said assetlinks.Said) {
		writer := "run:" + pipeline + "/test"
		_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1::text, $1::text, 'mrn://asset/thing/test/' || $1::text, 'Thing', '{Test}', 't')`, said.AssetID)
		require.NoError(t, err)
		_, err = db.Exec(t.Context(), `INSERT INTO asset_contributions (asset_id, writer, role) VALUES ($1, $2, 'native')`, said.AssetID, writer)
		require.NoError(t, err)
		_, err = links.Record(t.Context(), assetlinks.Run{Writer: writer, Standing: assetlinks.RanHere, Here: true, Assets: []assetlinks.Said{said}})
		require.NoError(t, err)
		require.NoError(t, links.Join(t.Context()))
	}
	record("home", assetlinks.Said{AssetID: "loki", AnswersTo: []pluginsdk.Identifier{inside.In(cluster)}})
	record("grafana", assetlinks.Said{AssetID: "ds", PointsAt: []pluginsdk.Pointer{inside.As(pluginsdk.RelationServedBy, pluginsdk.EvidenceAddress)}})

	h := (&Handler{}).WithLinks(links)
	call := func(p auth.Principal, method, path, body string) (int, string) {
		mux := http.NewServeMux()
		mux.HandleFunc("GET /links/{id}", h.getLinks)
		mux.HandleFunc("PUT /links/{id}/place", h.putPlace)
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), common.PrincipalContextKey, p)))
		return w.Code, w.Body.String()
	}
	reader := auth.NewServiceAccountPrincipal("reader", "reader", nil, []string{"assets:view"})
	manager := auth.NewServiceAccountPrincipal("manager", "manager", nil, []string{"assets:view", "ingestion:manage"})
	stranger := auth.NewServiceAccountPrincipal("stranger", "stranger", nil, nil)

	code, body := call(reader, http.MethodGet, "/links/ds", "")
	assert.Equal(t, http.StatusOK, code)
	assert.JSONEq(t, `{"links":[],"total":0}`, body, "whoever can do nothing about it hears nothing of it")
	code, _ = call(stranger, http.MethodGet, "/links/ds", "")
	assert.Equal(t, http.StatusNotFound, code)
	code, _ = call(reader, http.MethodGet, "/links/none", "")
	assert.Equal(t, http.StatusNotFound, code)
	_, body = call(manager, http.MethodGet, "/links/ds", "")
	assert.Contains(t, body, `"places":[{"scope":"kubernetes:1","pipelines":["home"],"identifier":"loki.monitoring.svc:3100"}]`)

	for _, p := range []auth.Principal{reader, stranger} {
		code, _ = call(p, http.MethodPut, "/links/ds/place", `{"scope":"kubernetes:1"}`)
		assert.Equal(t, http.StatusForbidden, code)
	}
	code, _ = call(manager, http.MethodPut, "/links/ds/place", `{"scope":"kubernetes:2"}`)
	assert.Equal(t, http.StatusBadRequest, code)
	code, body = call(manager, http.MethodPut, "/links/ds/place", `{"scope":"kubernetes:1"}`)
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, body, `"relation":"served_by"`)
	assert.Contains(t, body, `"name":"loki"`)
	_, body = call(reader, http.MethodGet, "/links/ds", "")
	assert.Contains(t, body, `"total":1`)
}

// The routes ask for the rights themselves, before the handler does.
func TestLinkRoutesAskForTheirRights(t *testing.T) {
	var asks []int
	for _, r := range (&Handler{config: &config.Config{}}).WithLinks(assetlinks.New(nil, nil)).Routes() {
		if strings.HasPrefix(r.Path, "/api/v1/assets/links/") {
			asks = append(asks, len(r.Middleware))
		}
	}
	assert.Equal(t, []int{2, 3}, asks)
}

// Creating or changing an asset through the API can't give it anything to answer to.
func TestAnAssetMadeByHandAnswersToNothing(t *testing.T) {
	db := pgtest.TempDB(t)
	svc := asset.NewService(asset.NewPostgresRepository(db, noRecorder{}))
	h := &Handler{assetService: svc, assetRuleService: noLinks{}}
	manager := auth.NewServiceAccountPrincipal("m", "m", nil, []string{"assets:view", "assets:manage"})
	fields := `"answers_to":[{"kind":"host","value":"loki.example.com:443"}],"points_at":[{"kind":"host","value":"x.example.com:443","relation":"served_by","evidence":"address"}],"metadata":{"answers_to":"loki.example.com:443","points_at":["x.example.com:443"]}`
	send := func(handler http.HandlerFunc, id, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(body))
		r.SetPathValue("id", id)
		w := httptest.NewRecorder()
		handler(w, r.WithContext(context.WithValue(r.Context(), common.PrincipalContextKey, manager)))
		return w
	}
	w := send(h.createAsset, "", `{"name":"fake","type":"Service","providers":["Kubernetes"],`+fields+`}`)
	require.Less(t, w.Code, 300, w.Body.String())
	var id string
	require.NoError(t, db.QueryRow(t.Context(), `SELECT id FROM assets`).Scan(&id))
	w = send(h.updateAsset, id, `{`+fields+`}`)
	require.Less(t, w.Code, 300, w.Body.String())
	var n int
	require.NoError(t, db.QueryRow(t.Context(), `SELECT count(*) FROM asset_identifiers`).Scan(&n))
	assert.Zero(t, n)
}
