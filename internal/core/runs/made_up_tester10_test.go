package runs

import (
	"context"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests are by someone who did not build the change.

// shopTable is a table of database shop as the PostgreSQL plugin sends it: with the sentence as released versions do, or with the comment alone as the new one does.
func shopTable(schema, name, comment string, released bool) CreateAssetInput {
	mrn := "mrn://asset/table/postgresql/shop." + schema + "." + name
	in := CreateAssetInput{Name: name, MRN: &mrn, Type: "Table", Providers: []string{"PostgreSQL"}, Metadata: map[string]any{"host": "db", "port": 5432, "database": "shop", "schema": schema, "table_name": name, "object_type": "table"}}
	if comment != "" {
		in.Metadata["comment"] = comment
		in.Description = &comment
	}
	if released {
		sentence := "PostgreSQL table " + schema + "." + name + " in database shop"
		in.Description = &sentence
	}
	return in
}

type toldOfAnything struct{ changed, notified, searched []string }

func (o *toldOfAnything) AssetCreated(context.Context, *asset.Asset) {}
func (o *toldOfAnything) AssetDeleted(context.Context, *asset.Asset) {}
func (o *toldOfAnything) AssetUpdated(_ context.Context, _ *asset.Asset, fields []string) {
	o.changed = append(o.changed, fields...)
}
func (o *toldOfAnything) OnAssetUpdated(_ context.Context, _ *asset.Asset, _ string, fields []string) {
	o.notified = append(o.notified, fields...)
}
func (o *toldOfAnything) OnAssetDeleted(context.Context, *asset.Asset) {}
func (o *toldOfAnything) OnEntityChanged(_ context.Context, _, id string) {
	o.searched = append(o.searched, id)
}
func (o *toldOfAnything) OnEntityDeleted(context.Context, string, string) {}

func (e *attachEnv) shows(t *testing.T, mrn string) string {
	t.Helper()
	a := e.find(t, mrn)
	require.NotNil(t, a)
	if a.Description == nil {
		return ""
	}
	return *a.Description
}

const shopOrders = "mrn://asset/table/postgresql/shop.marts.orders"

func (e *attachEnv) shop(t *testing.T, pipeline string, in CreateAssetInput) *ProcessAssetsResponse {
	t.Helper()
	r, _ := e.run(t, pipeline, []CreateAssetInput{in}, nil)
	require.Empty(t, r.Assets[0].Error)
	return r
}

func TestTheSentenceGoesQuietlyAndTheSearchHears(t *testing.T) {
	e, _ := newWrittenEnv(t)
	e.shop(t, "wh", shopTable("marts", "orders", "", true))
	before := e.find(t, shopOrders)
	told := &toldOfAnything{}
	e.assets.AddChangeObserver(told)
	e.assets.SetNotificationObserver(told)
	e.assets.SetSearchObserver(told)

	e.shop(t, "wh", shopTable("marts", "orders", "", false))
	after := e.find(t, shopOrders)
	assert.Nil(t, after.Description)
	assert.Equal(t, before.UpdatedAt, after.UpdatedAt)
	assert.Empty(t, told.changed)
	assert.Empty(t, told.notified)
	assert.Contains(t, told.searched, after.ID)

	told.searched = nil
	again := e.shop(t, "wh", shopTable("marts", "orders", "", false))
	assert.Equal(t, StatusUnchanged, again.Assets[0].Status)
	assert.Empty(t, told.searched)
}

// Somebody drops the comment of a table: COMMENT ON TABLE marts.orders IS NULL. Released plugins put the sentence there again, so the old words went.
func TestACommentTakenOutOfTheDatabaseGoesFromTheCatalog(t *testing.T) {
	for name, released := range map[string]bool{"a released plugin": true, "the new plugin": false} {
		t.Run(name, func(t *testing.T) {
			e, _ := newWrittenEnv(t)
			e.shop(t, "wh", shopTable("marts", "orders", "Do not use, moved to marts.sales", released))
			require.Equal(t, "Do not use, moved to marts.sales", e.shows(t, shopOrders))
			e.shop(t, "wh", shopTable("marts", "orders", "", released))
			assert.NotContains(t, e.shows(t, shopOrders), "Do not use", "nobody says it any more")
		})
	}
}

// Plugins update without Marmot. The release before this one keeps the sentence when the new plugin sends none, and the next run after Marmot is upgraded finds nothing new.
func TestTheSentenceGoesWhenThePluginWasUpdatedBeforeMarmot(t *testing.T) {
	e, db := newWrittenEnv(t)
	e.shop(t, "wh", shopTable("marts", "orders", "", true))
	sentence := e.shows(t, shopOrders)
	e.shop(t, "wh", shopTable("marts", "orders", "", false))
	_, err := db.Exec(t.Context(), `UPDATE assets SET description = $2 WHERE mrn = $1`, shopOrders, sentence)
	require.NoError(t, err, "as the previous release leaves it")
	for range 2 {
		e.shop(t, "wh", shopTable("marts", "orders", "", false))
	}
	assert.Empty(t, e.shows(t, shopOrders))
}

func TestTheSentenceOfAnOldPluginBesideANewOne(t *testing.T) {
	e, _ := newWrittenEnv(t)
	sentence := "PostgreSQL table marts.orders in database shop"
	e.shop(t, "old", shopTable("marts", "orders", "", true))
	for range 2 {
		e.shop(t, "new", shopTable("marts", "orders", "", false))
		assert.Equal(t, sentence, e.shows(t, shopOrders))
		e.shop(t, "old", shopTable("marts", "orders", "", true))
		assert.Equal(t, sentence, e.shows(t, shopOrders))
	}
	e.shop(t, "new", shopTable("marts", "orders", "Paid orders", false))
	e.shop(t, "old", shopTable("marts", "orders", "", true))
	assert.Equal(t, "Paid orders", e.shows(t, shopOrders))
	e.shop(t, "new", shopTable("marts", "orders", "", false))
	assert.NotEqual(t, "Paid orders", e.shows(t, shopOrders))
	e.shop(t, "old", shopTable("marts", "orders", "", false))
	assert.Empty(t, e.shows(t, shopOrders))
}

func TestTheSentenceOfADeletedPipelineGoesWithTheNewPlugin(t *testing.T) {
	e, db := newScheduledEnv(t)
	e.runOf(t, gonePipeline, "gone", shopTable("marts", "orders", "", true))
	_, err := db.Exec(t.Context(), `DELETE FROM ingestion_schedules WHERE id = $1`, gonePipeline)
	require.NoError(t, err)
	for range 2 {
		e.runOf(t, keptPipeline, "kept", shopTable("marts", "orders", "", false))
	}
	assert.Empty(t, e.shows(t, shopOrders))
}

// The table marts.orders is renamed to marts.sales, which moves its asset. The first of two pipelines still names the old place in its words when the second is there with the new plugin.
func TestASentenceThatNamesAnOlderPlaceGoes(t *testing.T) {
	const sales = "mrn://asset/table/postgresql/shop.marts.sales"
	moved := func(released bool) CreateAssetInput {
		in := shopTable("marts", "sales", "", released)
		in.PreviousMRNs = []string{shopOrders}
		return in
	}
	t.Run("one pipeline", func(t *testing.T) {
		e, _ := newWrittenEnv(t)
		e.shop(t, "a", shopTable("marts", "orders", "", true))
		e.shop(t, "a", moved(false))
		assert.Empty(t, e.shows(t, sales))
	})
	t.Run("two pipelines", func(t *testing.T) {
		e, _ := newWrittenEnv(t)
		e.shop(t, "a", shopTable("marts", "orders", "", true))
		e.shop(t, "b", shopTable("marts", "orders", "", true))
		e.shop(t, "b", moved(false))
		t.Log("while a has not run:", e.shows(t, sales))
		e.shop(t, "a", moved(false))
		assert.Empty(t, e.shows(t, sales), "both send none by now")
	})
}

// A person may give an asset another name or write over a key of its metadata through the API. The words of the plugin are still its own.
func TestTheSentenceGoesWhereAPersonChangedWhatItNames(t *testing.T) {
	service := func(released bool) CreateAssetInput {
		mrn := "mrn://asset/bucket/couchbase/shop"
		in := CreateAssetInput{Name: "shop", MRN: &mrn, Type: "Bucket", Providers: []string{"Couchbase"}, Metadata: map[string]any{"bucket_type": "couchbase"}}
		if released {
			sentence := "Couchbase bucket shop"
			in.Description = &sentence
		}
		return in
	}
	person := "api:user:00000000-0000-0000-0000-0000000000cc"
	for name, tc := range map[string]struct {
		in    func(bool) CreateAssetInput
		words asset.ContributionFields
	}{
		"the name":     {service, asset.ContributionFields{Name: new("Shop bucket")}},
		"the metadata": {func(released bool) CreateAssetInput { return shopTable("marts", "orders", "", released) }, asset.ContributionFields{Metadata: map[string]any{"database": "Shop, production"}}},
	} {
		t.Run(name, func(t *testing.T) {
			e, _ := newWrittenEnv(t)
			old, now := tc.in(true), tc.in(false)
			e.shop(t, "p", old)
			_, err := e.assets.Contribute(t.Context(), e.find(t, *old.MRN).ID, person, asset.RoleManual, tc.words, true)
			require.NoError(t, err)
			e.shop(t, "p", now)
			assert.Empty(t, e.shows(t, *old.MRN))
		})
	}
}

func TestTheSentenceGoesFromAnAssetAnotherWasMergedInto(t *testing.T) {
	e, _ := newWrittenEnv(t)
	const refunds = "mrn://asset/table/postgresql/shop.marts.refunds"
	e.shop(t, "a", shopTable("marts", "orders", "", true))
	e.shop(t, "b", shopTable("marts", "refunds", "", true))
	_, err := e.assets.Merge(t.Context(), e.find(t, refunds).ID, e.find(t, shopOrders).ID)
	require.NoError(t, err)
	e.shop(t, "a", shopTable("marts", "orders", "", false))
	t.Log("after the first:", e.shows(t, shopOrders))
	e.shop(t, "b", shopTable("marts", "refunds", "", false))
	assert.Empty(t, e.shows(t, shopOrders))
}

func TestARealCommentThatReadsLikeTheSentenceStays(t *testing.T) {
	e, _ := newWrittenEnv(t)
	comment := "PostgreSQL table marts.orders in database shop"
	for range 2 {
		e.shop(t, "wh", shopTable("marts", "orders", comment, false))
		assert.Equal(t, comment, e.shows(t, shopOrders))
	}
}

func TestWordsOfPeopleAndOfOtherSourcesOutliveTheSentence(t *testing.T) {
	e, _ := newWrittenEnv(t)
	person := "api:user:00000000-0000-0000-0000-0000000000cc"
	e.shop(t, "wh", shopTable("marts", "orders", "", true))
	id := e.find(t, shopOrders).ID
	said := "PostgreSQL table marts.orders in database shop"
	_, err := e.assets.Contribute(t.Context(), id, person, asset.RoleManual, asset.ContributionFields{Description: &said}, true)
	require.NoError(t, err)
	e.shop(t, "wh", shopTable("marts", "orders", "", false))
	assert.Equal(t, said, e.shows(t, shopOrders), "a person wrote these very words")
}

// Migration 13 copied the description of every asset there was into the field for people's words, the sentences too. Such a copy is nobody's word, so a table that is dropped takes its asset with it.
func TestACopyOfTheSentenceIsNobodysWord(t *testing.T) {
	for name, released := range map[string]bool{"a released plugin": true, "the new plugin": false} {
		t.Run(name, func(t *testing.T) {
			e, db := newWrittenEnv(t)
			e.shop(t, "wh", shopTable("marts", "orders", "", true))
			_, err := db.Exec(t.Context(), `UPDATE assets SET user_description = description`)
			require.NoError(t, err, "as migration 13 does")
			e.shop(t, "wh", shopTable("marts", "orders", "", released))
			if kept := e.find(t, shopOrders).UserDescription; !released && kept != nil {
				t.Errorf("the page still shows %q", *kept)
			}
			e.shop(t, "wh", shopTable("marts", "sales", "", released))
			assert.Nil(t, e.find(t, shopOrders), "the table is gone and nobody wrote on it")
		})
	}
}

// Releases up to v0.6.1 made up a sentence for databases and datasets too, and later ones sent nothing in its place, so it is still stored where an asset is that old.
func TestTheSentencesOfReleasesUpTo061Go(t *testing.T) {
	for provider, sentence := range map[string]string{"PostgreSQL": "PostgreSQL database shop", "MongoDB": "MongoDB database shop", "BigQuery": "BigQuery dataset shop in project data"} {
		t.Run(provider, func(t *testing.T) {
			e, _ := newWrittenEnv(t)
			mrn := "mrn://asset/database/" + strings.ToLower(provider) + "/shop"
			in := CreateAssetInput{Name: "shop", MRN: &mrn, Type: "Database", Providers: []string{provider}, Description: &sentence, Metadata: map[string]any{"database": "shop", "project_id": "data", "dataset_id": "shop"}}
			e.shop(t, "p", in)
			in.Description = nil
			e.shop(t, "p", in)
			assert.Empty(t, e.shows(t, mrn))
		})
	}
}
