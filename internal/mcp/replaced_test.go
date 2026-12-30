package mcp

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/assistant/caution"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestAModelIsToldWhichTableReplacesOne(t *testing.T) {
	db := pgtest.TempDB(t)
	old := orderLines()
	name, by := "order_lines_v2", "mrn://asset/table/postgresql/shop.order_lines_v2"
	next := &asset.Asset{ID: "next", Name: &name, MRN: &by, Type: "Table", Providers: []string{"PostgreSQL"}}
	exec := func(statement string, args ...any) {
		t.Helper()
		_, err := db.Exec(t.Context(), statement, args...)
		require.NoError(t, err)
	}
	for _, a := range []*asset.Asset{old, next} {
		exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1, $2, $3, 'Table', '{PostgreSQL}', 't')`, a.ID, *a.Name, *a.MRN)
	}
	tc := readContext(&readAssets{assets: []*asset.Asset{old, next}})
	tc.principal = stubPrincipal{admin: true}
	tc.measured = tablefacts.NewReader(db, noTerms{}, assetdetail.NewStore(db), clean{})
	tc.queryService = answered{read: []dataquery.AssetContext{{MRN: *old.MRN, Name: "order_lines", Type: "Table"}}}
	card := func() (string, []caution.Caution) {
		ctx := caution.Collect(t.Context())
		return must(t)(tc.discoverData(ctx, nil, DiscoverDataInput{ID: a1})), caution.Of(ctx)
	}
	_, err := tc.measured.SayReplaced(t.Context(), old, next, "u1", "Ana")
	require.NoError(t, err)
	text, cautions := card()
	assert.Contains(t, text, "\nReplaced by order_lines_v2 ("+by+"), as Ana said on ")
	assert.Contains(t, text, ", which nobody else has confirmed.")
	assert.NotContains(t, text, "Use the new one")
	assert.Empty(t, cautions, "one person's word is no fact yet")

	_, err = tc.measured.SayReplaced(t.Context(), old, next, "u2", "Bob")
	require.NoError(t, err)
	text, cautions = card()
	const advice = " and Bob confirmed. Use the new one and say why, unless this one was asked for."
	assert.Contains(t, text, "\nCaution: Replaced by order_lines_v2 (")
	assert.Contains(t, text, advice)
	assert.Equal(t, []caution.Caution{{Kind: caution.Superseded, ID: old.ID}}, cautions)
	res, _, err := tc.queryData(t.Context(), nil, QueryDataInput{Source: "shop", Statement: "SELECT avg(qty) FROM order_lines"})
	require.NoError(t, err)
	assert.Contains(t, resultString(res), advice)

	tc.principal = auth.NewUserPrincipal(common.GetAnonymousUser("admin"))
	text, cautions = card()
	assert.NotContains(t, text, "Replaced by", "somebody without an account")
	assert.Empty(t, cautions)

	tc.principal = stubPrincipal{admin: true}
	require.NoError(t, tc.measured.TakeBackReplaced(t.Context(), old.ID))
	text, _ = card()
	assert.NotContains(t, text, "Replaced by")
}
