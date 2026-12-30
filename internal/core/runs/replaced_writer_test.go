package runs

import (
	"context"
	"testing"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agentsNews notes which fields of assets agents were told of.
type agentsNews struct{ fields []string }

func (n *agentsNews) AssetCreated(context.Context, *asset.Asset) {}
func (n *agentsNews) AssetUpdated(_ context.Context, _ *asset.Asset, fields []string) {
	n.fields = append(n.fields, fields...)
}
func (n *agentsNews) AssetDeleted(context.Context, *asset.Asset) {}

// Of two sources with equal say the one whose words changed last is believed. A pipeline that goes on under another name or owner has changed no words by that, while one that says something new then has.
func TestAPipelineUnderAnotherNameTakesTheLeadOnlyWithNewWords(t *testing.T) {
	const remade = "00000000-0000-0000-0000-0000000000cc"
	for how, w := range map[string]struct {
		owner, name, newOwner, newName string
		deleted                        bool
		zone                           string
	}{
		"renamed":                  {owner: "schedule:" + keptPipeline, name: "shop", newOwner: "schedule:" + keptPipeline, newName: "store"},
		"deleted and made anew":    {owner: "schedule:" + keptPipeline, name: "shop", newOwner: "schedule:" + remade, newName: "shop", deleted: true},
		"given an owner":           {owner: "", name: "shop", newOwner: "user:1", newName: "shop"},
		"given a zone":             {owner: "user:1", name: "shop", newOwner: "user:1/home", newName: "shop", zone: "home"},
		"given an owner in a zone": {owner: "", name: "shop", newOwner: "user:1/home", newName: "shop", zone: "home"},
	} {
		for what, words := range map[string]string{"the same words": "first", "new words": "third"} {
			t.Run(how+"/"+what, func(t *testing.T) {
				t.Parallel()
				env, db := newScheduledEnv(t)
				news := &agentsNews{}
				env.assets.AddChangeObserver(news)
				table := func(comment string) CreateAssetInput {
					in := tableWith(comment, "found")
					in.Metadata["contact"] = comment
					return in
				}
				env.sends(t, w.owner, w.name, table("first"))
				env.sends(t, "schedule:"+gonePipeline, "gone", table("second"))
				require.Equal(t, "second", *env.find(t, warehouseOrders).Description, "its words changed last")

				if w.deleted {
					_, err := db.Exec(t.Context(), `DELETE FROM ingestion_schedules WHERE id = $1`, keptPipeline)
					require.NoError(t, err)
					_, err = db.Exec(t.Context(), `INSERT INTO ingestion_schedules (id, name, plugin_id, cron_expression) VALUES ($1, 'shop', 'postgresql', '')`, remade)
					require.NoError(t, err)
				}
				news.fields = nil
				in := table(words)
				if w.zone != "" {
					zoned := inZone(warehouseOrders, w.zone)
					in.MRN = &zoned
				}
				for _, when := range []string{"at once", "at the next run"} {
					env.sends(t, w.newOwner, w.newName, in)
					now := env.find(t, warehouseOrders)
					want := map[string]string{"first": "second", "third": "third"}[words]
					assert.Equal(t, want, *now.Description, when)
					assert.Equal(t, want, now.Metadata["contact"], when)
					assert.Len(t, env.writers(t, now), 2, when)
				}
				if words == "first" {
					assert.Empty(t, news.fields, "nothing changed")
				} else {
					assert.Contains(t, news.fields, asset.FieldDescription)
				}
			})
		}
	}
}

// What people did to the asset and the SQL go on with the pipeline too.
func TestAPipelineUnderAnotherNameLeavesTheRestOfTheAssetAsItWas(t *testing.T) {
	for how, w := range map[string][4]string{
		"renamed":        {"schedule:" + keptPipeline, "shop", "schedule:" + keptPipeline, "store"},
		"given an owner": {"", "shop", "user:1", "shop"},
	} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			env, _ := newScheduledEnv(t)
			table := func(comment, sql string) CreateAssetInput {
				in, language := tableWith(comment, "found"), "sql"
				in.Tags, in.Query, in.QueryLanguage = []string{"daily", comment}, &sql, &language
				return in
			}
			env.sends(t, w[0], w[1], table("first", "select 1"))
			env.sends(t, "schedule:"+gonePipeline, "gone", table("second", "select 2"))
			id := env.find(t, warehouseOrders).ID
			_, err := env.assets.AddTag(t.Context(), id, "mine")
			require.NoError(t, err)
			_, err = env.assets.RemoveTag(t.Context(), id, "daily")
			require.NoError(t, err)
			wrote := "Refunds are left out"
			_, err = env.assets.Update(t.Context(), id, asset.UpdateInput{UserDescription: &wrote})
			require.NoError(t, err)
			before := env.find(t, warehouseOrders)
			require.ElementsMatch(t, []string{"first", "second", "mine"}, before.Tags)

			for range 2 {
				env.sends(t, w[2], w[3], table("first", "select 1"))
				now := env.find(t, warehouseOrders)
				assert.Equal(t, "second", *now.Description)
				assert.Equal(t, "select 2", *now.Query)
				assert.Equal(t, wrote, *now.UserDescription)
				assert.ElementsMatch(t, before.Tags, now.Tags)
			}
		})
	}
}

func TestIsSamePipeline(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"run:p/s#user:1", "run:p/s#user:1/home", true},
		{"run:p/s#user:1/home", "run:p/s#user:1/work", true},
		{"run:p/s#user:1", "run:p/s", true},
		{"run:p/s#schedule:7", "run:q/s#schedule:7", true},
		{"run:p/s#user:1", "run:p/s#user:2", false},
		{"run:p/s#user:1", "run:p/s#user:12", false},
		{"run:p/s#user:1", "run:p/s#schedule:7", false},
		{"run:p/s#schedule:7", "run:p/s#schedule:8", false},
		{"run:p/s#user:1", "run:p/s#x/s#user:1", false},
		{"run:p/s#user:1", "run:q/s#user:1", false},
		{"run:p/s#user:1", "ui", false},
	} {
		assert.Equal(t, c.same, isSamePipeline(c.a, c.b), "%s and %s", c.a, c.b)
	}
}
