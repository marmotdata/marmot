package runs

import (
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pointsTo is "column -> table", with the day a dbt test of it passed when there is one.
func pointsTo(s, day string) map[string]any {
	column, table, _ := strings.Cut(s, " -> ")
	k := map[string]any{"columns": []any{column}, "referenced_table": table, "referenced_columns": []any{"id"}}
	if day != "" {
		k["source"], k["tested"] = "dbt", day
	}
	return k
}

func (e *attachEnv) keys(t *testing.T) []string {
	t.Helper()
	read, all := asset.ForeignKeys(e.find(t, warehouseOrders).Metadata)
	require.True(t, all)
	var out []string
	for _, k := range read {
		out = append(out, strings.TrimSpace(k.Columns[0]+" -> "+k.ReferencedTable+" "+k.DeclaredIn+k.TestedBy+" "+k.Tested))
	}
	return out
}

func TestForeignKeysOfTheWarehouseAndDbtStandTogether(t *testing.T) {
	t.Parallel()
	env, _ := newWrittenEnv(t)
	warehouse := func(keys ...any) []CreateAssetInput {
		in := warehouseTable("Closed each night")
		in.Metadata["foreign_keys"] = keys
		return []CreateAssetInput{in}
	}
	dbt := func(day string, keys ...string) []CreateAssetInput {
		in := ordersOf("shop", day)
		var list []any
		for _, k := range keys {
			list = append(list, pointsTo(k, day))
		}
		in.Metadata["foreign_keys"] = list
		return []CreateAssetInput{in}
	}
	const declared, tested = "customer -> marts.customers PostgreSQL", "country -> marts.countries dbt 2026-12-20"
	env.run(t, "shop", dbt("2026-12-20", "customer -> marts.customers", "country -> marts.countries"), nil)
	env.run(t, "warehouse", warehouse(pointsTo("customer -> marts.customers", "")), nil)
	assert.Equal(t, []string{declared, tested}, env.keys(t))
	before := env.find(t, warehouseOrders)

	for _, again := range []struct {
		pipeline string
		assets   []CreateAssetInput
	}{
		{"shop", dbt("2026-12-20", "customer -> marts.customers", "country -> marts.countries")},
		{"warehouse", warehouse(pointsTo("customer -> marts.customers", ""))},
		{"shop", dbt("2026-12-20", "customer -> marts.customers", "country -> marts.countries")},
	} {
		done, _ := env.run(t, again.pipeline, again.assets, nil)
		assert.Equal(t, StatusUnchanged, done.Assets[0].Status)
	}
	now := env.find(t, warehouseOrders)
	assert.Equal(t, before.Metadata, now.Metadata)
	assert.Equal(t, before.UpdatedAt, now.UpdatedAt)

	done, _ := env.run(t, "shop", dbt("2026-12-21", "customer -> marts.customers", "country -> marts.countries"), nil)
	assert.Equal(t, StatusUnchanged, done.Assets[0].Status, "only the day is new")
	assert.Equal(t, []string{declared, "country -> marts.countries dbt 2026-12-21"}, env.keys(t))
	assert.Equal(t, before.UpdatedAt, env.find(t, warehouseOrders).UpdatedAt)

	_, err := env.assets.Contribute(t.Context(), now.ID, anaWrites, asset.RoleManual, asset.ContributionFields{Metadata: map[string]any{"foreign_keys": []any{pointsTo("country -> marts.places", "")}}}, true)
	require.NoError(t, err)
	assert.Equal(t, []string{"country -> marts.places"}, env.keys(t), "a person's list is the only one")

	// Neither source lists the table any more
	other := []CreateAssetInput{tableAt(oldTable)}
	env.run(t, "shop", other, nil)
	env.run(t, "warehouse", other, nil)
	require.Equal(t, []string{anaWrites}, env.writers(t, env.find(t, warehouseOrders)))
	assert.Equal(t, []string{"country -> marts.places"}, env.keys(t))
	_, err = env.assets.Contribute(t.Context(), now.ID, anaWrites, asset.RoleManual, asset.ContributionFields{Metadata: map[string]any{"foreign_keys": []any{pointsTo("country_id -> marts.places", "")}}}, true)
	require.NoError(t, err)
	assert.Equal(t, []string{"country_id -> marts.places"}, env.keys(t), "mended")

	env.run(t, "shop", dbt("2026-12-22", "customer -> marts.customers", "country -> marts.countries"), nil)
	assert.Equal(t, []string{"country_id -> marts.places"}, env.keys(t))
	_, err = env.assets.Contribute(t.Context(), now.ID, anaWrites, asset.RoleManual, asset.ContributionFields{Metadata: map[string]any{"foreign_keys": []any{}}}, true)
	require.NoError(t, err)
	assert.Empty(t, env.keys(t), "a person says it has none")
}
