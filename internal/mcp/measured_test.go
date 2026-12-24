package mcp

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

type clean struct{ sensitivity.Classifier }

func (clean) Classify(context.Context, sensitivity.Origin) sensitivity.Held {
	return sensitivity.Held{Class: sensitivity.Clean}
}

type noTerms struct{}

func (noTerms) GetTermsOf(context.Context, []string) (map[string][]asset.AssetTerm, error) {
	return nil, nil
}

func TestWhatWasCountedIsOnTheCardAndBesideAResult(t *testing.T) {
	db := pgtest.TempDB(t)
	a := orderLines()
	for _, statement := range []string{
		`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('` + a.ID + `', 'order_lines', '` + *a.MRN + `', 'Table', '{postgresql}', 't')`,
		`INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable, check_tables) VALUES ('shop', 'postgresql', '{}', '', true, true, true)`,
		`INSERT INTO asset_facts (asset_id, field_path, kind, fact, column_type, source) VALUES ('` + a.ID + `', 'qty', 'counts', '{"rows":100,"empty":40}', 'integer', 'shop')`,
	} {
		_, err := db.Exec(context.Background(), statement)
		require.NoError(t, err)
	}
	tc := readContext(&readAssets{assets: []*asset.Asset{a}})
	tc.principal = stubPrincipal{admin: true}
	tc.measured = tablefacts.NewReader(db, noTerms{}, assetdetail.NewStore(db), clean{})
	tc.queryService = answered{read: []dataquery.AssetContext{{MRN: *a.MRN, Name: "order_lines", Type: "Table"}}}

	card := must(t)(tc.discoverData(context.Background(), nil, DiscoverDataInput{ID: a1}))
	assert.Contains(t, card, "had no value (NULL) in 40% of rows (counted on ")
	res, _, err := tc.queryData(context.Background(), nil, QueryDataInput{Source: "shop", Statement: "SELECT avg(qty) FROM order_lines"})
	require.NoError(t, err)
	assert.Contains(t, resultString(res), "qty had no value (NULL) in 40% of rows (counted on ")
}
