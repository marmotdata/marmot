package runs

import (
	"context"
	"fmt"
	"testing"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests are by someone who did not build the dbt facts. Each held a fault at de4f6c2b9 and says what a person sees, not how to mend it.

type toldOfChanges struct{ fields []string }

func (o *toldOfChanges) AssetCreated(context.Context, *asset.Asset) {}
func (o *toldOfChanges) AssetDeleted(context.Context, *asset.Asset) {}
func (o *toldOfChanges) AssetUpdated(_ context.Context, a *asset.Asset, changed []string) {
	o.fields = append(o.fields, fmt.Sprint(*a.Name, changed))
}

// ordersOf is marts.orders as the dbt plugin sends it for one project: core builds it and bi reads it as a source. Its unique test last passed on day.
func ordersOf(project, day string) CreateAssetInput {
	mrn, about := "mrn://asset/table/postgresql/wh.marts.orders", project+": what an order is"
	return CreateAssetInput{Name: "orders", MRN: &mrn, Type: "Table", Providers: []string{"PostgreSQL"}, Description: &about,
		Schema: map[string]any{"dbt": `[{"name":"id","description":"` + project + `: the order's number"}]`},
		Metadata: map[string]any{
			"owners": []any{project + "-team"}, "owners_from": "dbt meta",
			"unique_keys": []any{map[string]any{"columns": []any{project + "_id"}, "source": "dbt", "tested": day}},
		}}
}

// Two dbt projects of one warehouse are ordinary: one builds a table, the other reads it as a source. Before facts a daily run changed nothing. Now the day of the last test is in what each says, so each run writes the asset anew and the last project to run takes the description, the columns, the owner and the keys from the other.
func TestTwoDbtProjectsOfOneTableDoNotTakeItsWordsFromEachOtherEveryDay(t *testing.T) {
	t.Parallel()
	env, _ := newWrittenEnv(t)
	env.run(t, "core", []CreateAssetInput{ordersOf("core", "2026-12-20")}, nil)
	env.run(t, "bi", []CreateAssetInput{ordersOf("bi", "2026-12-20")}, nil)
	const orders = "mrn://asset/table/postgresql/wh.marts.orders"
	start := env.find(t, orders)
	told := &toldOfChanges{}
	env.assets.AddChangeObserver(told)

	for day := 21; day <= 23; day++ {
		for _, project := range []string{"core", "bi"} {
			env.run(t, project, []CreateAssetInput{ordersOf(project, fmt.Sprintf("2026-12-%d", day))}, nil)
			now, when := env.find(t, orders), fmt.Sprintf("after %s on day %d", project, day)
			assert.Equal(t, *start.Description, *now.Description, when)
			assert.Equal(t, start.Schema, now.Schema, when)
			assert.Equal(t, start.Metadata["owners"], now.Metadata["owners"], when)
		}
	}
	assert.Empty(t, told.fields, "nobody changed a word, so no agent is started and no fact about the table is looked at again")
}

// The dbt plugin of main filed a source that is a view, and a materialised view, under a type of its own beside the asset of the PostgreSQL plugin. The plugin of this branch files both under the warehouse's type and names the old MRN as a previous one.
func movedView(kind string) (old, now CreateAssetInput) {
	was, is := "mrn://asset/"+kind+"/postgresql/wh.raw.v", "mrn://asset/view/postgresql/wh.raw.v"
	typed := map[string]string{"table": "Table", "materialized-view": "Materialized View"}[kind]
	old = CreateAssetInput{Name: "v", MRN: &was, Type: typed, Providers: []string{"PostgreSQL"}, Metadata: map[string]any{"schema": "raw"}}
	now = CreateAssetInput{Name: "v", MRN: &is, PreviousMRNs: []string{was}, Type: "View", Providers: []string{"PostgreSQL"}, Metadata: map[string]any{"schema": "raw"}}
	return old, now
}

func TestADuplicateOfTheWarehousesViewGoesWhenDbtFindsTheViewItself(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"table", "materialized-view"} {
		t.Run(kind, func(t *testing.T) {
			env, _ := newWrittenEnv(t)
			old, now := movedView(kind)
			native := now
			native.PreviousMRNs = nil
			env.run(t, "warehouse", []CreateAssetInput{native}, nil)
			env.run(t, "shop", []CreateAssetInput{old}, nil)

			env.run(t, "shop", []CreateAssetInput{now}, nil)
			again, _ := env.run(t, "shop", []CreateAssetInput{now}, nil)
			require.NotNil(t, env.find(t, *now.MRN))
			assert.Nil(t, env.find(t, *old.MRN), "nobody wrote on it and no source sends it, so it is a second asset for one view")
			assert.Empty(t, again.Warnings, "every run warns that it could be any of one asset, and that this one was created")
		})
	}
}

func TestAnAssetMovedToAnotherTypeIsOfThatType(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"table", "materialized-view"} {
		t.Run(kind, func(t *testing.T) {
			env, _ := newWrittenEnv(t)
			old, now := movedView(kind)
			env.run(t, "shop", []CreateAssetInput{old}, nil)
			env.run(t, "shop", []CreateAssetInput{now}, nil)
			native := now
			native.PreviousMRNs = nil
			env.run(t, "warehouse", []CreateAssetInput{native}, nil)
			moved := env.find(t, *now.MRN)
			require.NotNil(t, moved)
			assert.Equal(t, "View", moved.Type, "its MRN, dbt and PostgreSQL all say it is a view")
		})
	}
}
