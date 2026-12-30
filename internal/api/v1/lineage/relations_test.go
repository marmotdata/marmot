package lineage

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestABatchDeclaresTwoRelationsOfOnePair(t *testing.T) {
	t.Parallel()
	db := pgtest.TempDB(t)
	const a, b = "mrn://asset/table/postgresql/a", "mrn://asset/table/postgresql/b"
	_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT gen_random_uuid(), m, m, 'Table', '{PostgreSQL}', 't' FROM unnest($1::text[]) m`, []string{a, b})
	require.NoError(t, err)
	h := &Handler{lineageService: lineage.NewService(lineage.NewPostgresRepository(db), nil)}
	ada := auth.NewUserPrincipal(&user.User{ID: "u-1", Username: "ada"})
	handler := func(w http.ResponseWriter, r *http.Request) {
		h.batchCreateLineage(w, r.WithContext(context.WithValue(r.Context(), common.PrincipalContextKey, ada)))
	}
	statuses := func(types ...string) (out []string) {
		var edges []lineage.LineageEdge
		for _, kind := range types {
			edges = append(edges, lineage.LineageEdge{Source: a, Target: b, Type: kind})
		}
		rec := post(t, handler, marshal(t, edges), nil)
		require.Equal(t, http.StatusOK, rec.Code)
		var results []BatchLineageResult
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &results))
		for _, r := range results {
			out = append(out, r.Status)
		}
		return out
	}
	assert.Equal(t, []string{"created", "created", "duplicate", "created", "duplicate"}, statuses("REFERENCES", "FEEDS", "feeds", "", "DIRECT"))
	assert.Equal(t, []string{"existing", "existing"}, statuses("FEEDS", "REFERENCES"))
	assert.Equal(t, []string{"existing", "duplicate"}, statuses("FEEDS", " feeds "))

	rows, err := db.Query(t.Context(), `SELECT type || ' ' || declared_by || ' ' || sent_by FROM lineage_edges ORDER BY 1`)
	require.NoError(t, err)
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.Equal(t, []string{"DIRECT ada user:u-1", "FEEDS ada user:u-1", "REFERENCES ada user:u-1"}, stored)
}
