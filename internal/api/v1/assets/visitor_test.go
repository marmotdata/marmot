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
