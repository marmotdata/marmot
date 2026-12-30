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

// Written by a tester who did not write the change: what the REST handlers store for a person is put away with the asset and comes back with it, and a term a service account alone linked is not put away.
func TestTester_WhatTheHandlersStore(t *testing.T) {
	const ana, term = "00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-000000000002"
	words := map[string]func(h *Handler, id string) (http.HandlerFunc, string, any){
		"description": func(h *Handler, id string) (http.HandlerFunc, string, any) {
			return h.updateAsset, "/", map[string]any{"user_description": "Refunds are left out"}
		},
		"term": func(h *Handler, id string) (http.HandlerFunc, string, any) {
			return h.addTerms, "/", map[string]any{"term_ids": []string{term}}
		},
		"owner": func(h *Handler, id string) (http.HandlerFunc, string, any) {
			return h.addAssetOwner, "/?asset_id=" + id, map[string]any{"owner_type": "user", "owner_id": ana}
		},
		"column": func(h *Handler, id string) (http.HandlerFunc, string, any) {
			return h.setFieldAnnotation, "/", map[string]any{"path": "total", "description": "In pence"}
		},
	}
	for who, principal := range map[string]auth.Principal{
		"a person":          auth.NewUserPrincipal(&user.User{ID: ana, Username: "ana", Name: "Ana"}),
		"a service account": auth.NewServiceAccountPrincipal("00000000-0000-0000-0000-000000000009", "sync", nil, nil),
	} {
		for word, call := range words {
			t.Run(who+" "+word, func(t *testing.T) {
				db := pgtest.TempDB(t)
				_, err := db.Exec(t.Context(), `INSERT INTO users (id, username, name) VALUES ('`+ana+`', 'ana', 'Ana')`)
				require.NoError(t, err)
				_, err = db.Exec(t.Context(), `INSERT INTO glossary_terms (id, name, definition) VALUES ('`+term+`', 'Order', 'An order')`)
				require.NoError(t, err)
				svc := asset.NewService(asset.NewPostgresRepository(db, noRecorder{}))
				pipelines := runs.NewService(runs.NewPostgresRepository(db), svc, lineage.NewService(lineage.NewPostgresRepository(db), svc), nil, nil, noRecorder{})
				h := &Handler{assetService: svc, teamService: team.NewService(team.NewPostgresRepository(db)), details: assetdetail.NewStore(db)}
				run := func(names ...string) {
					r, err := pipelines.StartRun(t.Context(), "p", "postgresql", "tester", plugin.RawPluginConfig{})
					require.NoError(t, err)
					var in []runs.CreateAssetInput
					for _, n := range names {
						m := "mrn://asset/table/postgresql/wh.raw." + n
						in = append(in, runs.CreateAssetInput{Name: n, MRN: &m, Type: "Table", Providers: []string{"PostgreSQL"}})
					}
					_, err = pipelines.ProcessEntities(t.Context(), r.RunID, in, nil, nil, nil, nil, "p", "postgresql")
					require.NoError(t, err)
					require.NoError(t, pipelines.CompleteRun(t.Context(), r.RunID, plugin.StatusCompleted, nil, ""))
				}
				run("old", "new")
				old, err := svc.GetByMRN(t.Context(), "mrn://asset/table/postgresql/wh.raw.old")
				require.NoError(t, err)

				handler, url, body := call(h, old.ID)
				raw, _ := json.Marshal(body)
				r := httptest.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
				r = r.WithContext(context.WithValue(t.Context(), common.PrincipalContextKey, principal))
				r.SetPathValue("id", old.ID)
				rec := httptest.NewRecorder()
				handler(rec, r)
				require.Less(t, rec.Code, 300, rec.Body.String())

				written := func() (rows string) {
					require.NoError(t, db.QueryRow(t.Context(), `SELECT concat_ws('|', a.user_description,
							(SELECT string_agg(user_id::text, ',') FROM asset_owners WHERE asset_id = a.id),
							(SELECT string_agg(glossary_term_id::text || source, ',') FROM asset_terms WHERE asset_id = a.id),
							(SELECT string_agg(field_path || description, ',') FROM asset_field_annotations WHERE asset_id = a.id))
						FROM assets a WHERE a.id = $1`, old.ID).Scan(&rows))
					return rows
				}
				before := written()
				require.NotEmpty(t, before)
				run("new")
				_, err = svc.Get(t.Context(), old.ID)
				require.ErrorIs(t, err, asset.ErrAssetNotFound)
				var away int
				require.NoError(t, db.QueryRow(t.Context(), `SELECT count(*) FROM removed_rows WHERE asset_id = $1`, old.ID).Scan(&away))
				// Who wrote is stored for a term alone, so any other word counts as a person's.
				if who == "a person" || word != "term" {
					assert.Positive(t, away)
					run("old", "new")
					assert.Equal(t, before, written(), "a person's %s is gone", word)

					// By hand it still goes.
					r = httptest.NewRequest(http.MethodDelete, "/", nil).WithContext(r.Context())
					r.SetPathValue("id", old.ID)
					rec = httptest.NewRecorder()
					h.deleteAsset(rec, r)
					require.Less(t, rec.Code, 300, rec.Body.String())
					_, err = svc.Get(t.Context(), old.ID)
					assert.ErrorIs(t, err, asset.ErrAssetNotFound)
				} else {
					assert.Zero(t, away, "only a service account wrote the %s", word)
				}
			})
		}
	}
}
