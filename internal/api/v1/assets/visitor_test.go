package assets

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/assetrule"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

type harmless struct{ sensitivity.Classifier }

func (harmless) Classify(context.Context, sensitivity.Origin) sensitivity.Held {
	return sensitivity.Held{Class: sensitivity.Clean}
}

type wordless struct{}

func (wordless) GetTermsOf(context.Context, []string) (map[string][]asset.AssetTerm, error) {
	return nil, nil
}

func (wordless) GetByIDs(context.Context, []string) ([]*asset.Asset, error) { return nil, nil }

type noRuns struct{ asset.Service }

func (noRuns) GetTerms(context.Context, string) ([]asset.AssetTerm, error) { return nil, nil }

func (noRuns) HasRunHistory(context.Context, string) (bool, error) { return false, nil }

type noLinks struct{ assetrule.Service }

func (noLinks) GetEnrichedLinks(context.Context, string) ([]assetrule.EnrichedExternalLink, error) {
	return nil, nil
}

// What comes from a table's rows is for people with an account, as whoever may see the table may be anybody at all.
func TestAVisitorIsNotShownWhatTheRowsHold(t *testing.T) {
	db := pgtest.TempDB(t)
	const id = "11111111-1111-1111-1111-111111111111"
	name, mrn := "orders", "mrn://asset/table/postgresql/shop.public.orders"
	a := &asset.Asset{ID: id, Name: &name, MRN: &mrn, Type: "Table", Providers: []string{"PostgreSQL"}, Schema: map[string]string{"columns": `[{"column_name":"status","data_type":"text"}]`}}
	for _, statement := range []string{
		`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('` + id + `', 'orders', '` + mrn + `', 'Table', '{PostgreSQL}', 't')`,
		`INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable, check_tables) VALUES ('shop', 'postgresql', '{}', '', true, true, true)`,
		`INSERT INTO asset_facts (asset_id, field_path, kind, fact, column_type, source) VALUES ('` + id + `', 'status', 'counts', '{"rows":100,"empty":40,"values":[{"value":"paid","count":60}]}', 'text', 'shop')`,
	} {
		_, err := db.Exec(t.Context(), statement)
		require.NoError(t, err)
	}
	h := (&Handler{assetService: noRuns{}, assetRuleService: noLinks{}}).WithMeasured(tablefacts.NewReader(db, wordless{}, assetdetail.NewStore(db), harmless{}))
	_, err := db.Exec(t.Context(), `INSERT INTO asset_facts (asset_id, field_path, kind, fact, source) VALUES ('`+id+`', 'status', 'refused', '{"types":[["text"]],"by":"Ana"}', 'a-line')`)
	require.NoError(t, err)
	known := func(u *user.User) *tablefacts.Known {
		r := httptest.NewRequest("GET", "/api/v1/assets/"+id, nil)
		return h.enrichAssetResponse(r.WithContext(context.WithValue(r.Context(), common.PrincipalContextKey, auth.NewUserPrincipal(u))), a).TableFacts
	}
	shown := func(u *user.User) []tablefacts.Measured {
		r := httptest.NewRequest("GET", "/api/v1/assets/"+id, nil)
		return h.enrichAssetResponse(r.WithContext(context.WithValue(r.Context(), common.PrincipalContextKey, auth.NewUserPrincipal(u))), a).ColumnFacts
	}
	assert.Len(t, shown(&user.User{ID: "u-1", Username: "ada"}), 1)
	assert.Empty(t, shown(common.GetAnonymousUser("user")))
	require.NotNil(t, known(&user.User{ID: "u-1", Username: "ada"}))
	assert.Len(t, known(&user.User{ID: "u-1", Username: "ada"}).TurnedOff, 1)
	assert.Nil(t, known(common.GetAnonymousUser("user")), "nor who turned a line off")
}

// A visitor sees which tables point to one by what their sources declare, and not what Marmot found in the rows.
func TestAVisitorIsShownOnlyWhatIsDeclaredToPointToATable(t *testing.T) {
	db := pgtest.TempDB(t)
	exec := func(statement string, args ...any) {
		_, err := db.Exec(t.Context(), statement, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable, check_tables) VALUES ('shop', 'postgresql', '{}', '', true, true, true)`)
	for name, keys := range map[string]string{"stock": `[]`, "lines": `[{"columns":["stock_id"],"referenced_table":"public.stock","referenced_columns":["id"]}]`, "moves": `[]`} {
		exec(`INSERT INTO assets (id, name, mrn, type, providers, schema, metadata, created_by, created_at, updated_at) VALUES ($1::text, $1::text, 'mrn://asset/table/postgresql/shop.public.' || $1::text, 'Table', '{PostgreSQL}', $2, $3, 't', now(), now())`,
			name, `{"columns":"[{\"column_name\":\"id\",\"data_type\":\"integer\"},{\"column_name\":\"stock_id\",\"data_type\":\"integer\"}]"}`, `{"schema":"public","foreign_keys":`+keys+`}`)
		exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT $1, id FROM ingestion_schedules`, name)
	}
	exec(`INSERT INTO asset_facts (asset_id, field_path, kind, fact, source) VALUES ('moves', '["stock_id"]', 'join', '[{"to":"stock","to_columns":["id"],"types":[["integer","integer"]],"counted":"fact","standing":"fact"}]', 'shop')`)
	service := asset.NewService(asset.NewPostgresRepository(db, noRecorder{}))
	h := (&Handler{assetService: service}).WithMeasured(tablefacts.NewReader(db, service, assetdetail.NewStore(db), harmless{}))
	shown := func(u *user.User, id string) (tables []string, joins int) {
		a, err := service.Get(t.Context(), id)
		require.NoError(t, err)
		r := httptest.NewRequest("GET", "/api/v1/assets/"+id, nil)
		got, err := h.tableFacts(r.WithContext(context.WithValue(r.Context(), common.PrincipalContextKey, auth.NewUserPrincipal(u))), a)
		require.NoError(t, err)
		for _, p := range got.PointedFrom {
			for _, table := range p.Tables {
				tables = append(tables, table.Table)
			}
		}
		return tables, len(got.Joins)
	}
	admin := []user.Role{{Name: "admin"}}
	for id, want := range map[string]int{"stock": 0, "moves": 1} {
		_, joins := shown(&user.User{ID: "u-1", Username: "ada", Roles: admin}, id)
		assert.Equal(t, want, joins)
		_, joins = shown(&user.User{ID: "u-2", Username: "anonymous", Roles: admin}, id)
		assert.Zero(t, joins)
	}
	tables, _ := shown(&user.User{ID: "u-1", Username: "ada", Roles: admin}, "stock")
	assert.Equal(t, []string{"public.lines", "public.moves"}, tables)
	tables, _ = shown(common.GetAnonymousUser("user"), "stock")
	assert.Equal(t, []string{"public.lines"}, tables)
}
