package runs

import (
	"testing"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const warehouseOrders = "mrn://asset/table/postgresql/wh.marts.orders"

// warehouseTable is marts.orders as the PostgreSQL plugin sends it, with the comment it has in the database.
func warehouseTable(comment string) CreateAssetInput {
	mrn, madeUp := warehouseOrders, "PostgreSQL table marts.orders in database wh"
	in := CreateAssetInput{Name: "orders", MRN: &mrn, Type: "Table", Providers: []string{"PostgreSQL"}, Description: &madeUp, Metadata: map[string]any{"schema": "marts"}}
	if comment != "" {
		in.Metadata["comment"] = comment
	}
	return in
}

func TestWhatPeopleWroteShowsOnTheWarehousesTable(t *testing.T) {
	t.Parallel()
	env, _ := newWrittenEnv(t)
	shown := func() string { return *env.find(t, warehouseOrders).Description }
	env.run(t, "warehouse", []CreateAssetInput{warehouseTable("")}, nil)
	assert.Equal(t, "PostgreSQL table marts.orders in database wh", shown(), "nobody wrote anything, so the page shows what it did")
	env.run(t, "shop", []CreateAssetInput{ordersOf("shop", "2026-12-20")}, nil)
	assert.Equal(t, "shop: what an order is", shown())
	env.run(t, "warehouse", []CreateAssetInput{warehouseTable("")}, nil)
	assert.Equal(t, "shop: what an order is", shown())
}

func TestACommentInTheDatabaseShowsOnItsTable(t *testing.T) {
	t.Parallel()
	env, _ := newWrittenEnv(t)
	env.run(t, "warehouse", []CreateAssetInput{warehouseTable("Closed each night")}, nil)
	assert.Equal(t, "Closed each night", *env.find(t, warehouseOrders).Description)
}

// Catalogs from before made-up descriptions were told apart hold them, and nothing about the sources need change for years.
func TestAnUnchangedRunMendsADescriptionThatWasMadeUp(t *testing.T) {
	t.Parallel()
	env, _ := newWrittenEnv(t)
	table := []CreateAssetInput{warehouseTable("Closed each night")}
	env.run(t, "warehouse", table, nil)
	a := env.find(t, warehouseOrders)
	_, err := env.assets.Update(t.Context(), a.ID, asset.UpdateInput{Description: table[0].Description, SkipNotification: true})
	require.NoError(t, err)
	again, _ := env.run(t, "warehouse", table, nil)
	require.Equal(t, StatusUnchanged, again.Assets[0].Status)
	assert.Equal(t, "Closed each night", *env.find(t, warehouseOrders).Description)
}

func TestANewDayIsKeptAndIsNoChange(t *testing.T) {
	t.Parallel()
	env, _ := newWrittenEnv(t)
	env.run(t, "core", []CreateAssetInput{ordersOf("core", "2026-12-20")}, nil)
	before := env.find(t, warehouseOrders)
	again, _ := env.run(t, "core", []CreateAssetInput{ordersOf("core", "2026-12-21")}, nil)
	now := env.find(t, warehouseOrders)
	assert.Equal(t, StatusUnchanged, again.Assets[0].Status)
	assert.Contains(t, now.Metadata["unique_keys"].([]any)[0], "tested")
	assert.Equal(t, "2026-12-21", now.Metadata["unique_keys"].([]any)[0].(map[string]any)["tested"])
	assert.Equal(t, before.UpdatedAt, now.UpdatedAt)

	env.run(t, "bi", []CreateAssetInput{ordersOf("bi", "2026-12-21")}, nil)
	core := ordersOf("core", "2026-12-22")
	anew := "core: what an order is now"
	core.Description = &anew
	changed, _ := env.run(t, "core", []CreateAssetInput{core}, nil)
	assert.Equal(t, StatusUpdated, changed.Assets[0].Status)
	assert.Equal(t, anew, *env.find(t, warehouseOrders).Description, "its own new word shows")
}
