package sample

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/knowledge"
)

// Within six minutes of a removal, or of the next start, someone writes a refunds policy of their own. The last look must not take its text.
func TestTheLastLookKeepsWhatTheyWroteSince(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "someone"))
	require.NoError(t, s.Remove(ctx, "someone"))
	gone, err := s.read(ctx)
	require.NoError(t, err)
	me := named(t, s.DB, "users", "Admin User")

	kind, _ := knowledge.KindByID("policy")
	name, at, text := "Refunds", "mrn://asset/policy/marmot/refunds", "Our own rules, written today."
	_, err = s.Assets.Create(ctx, asset.CreateInput{Name: &name, MRN: &at, Type: kind.Type, Providers: []string{knowledge.Provider}, CreatedBy: "admin"})
	require.NoError(t, err)
	_, err = s.Docs.CreatePage(ctx, docs.EntityTypeAsset, at, docs.CreatePageInput{Title: name, Content: &text}, &me)
	require.NoError(t, err)
	s.sweepAgain(gone, true)
	require.Equal(t, 1, count(t, s.DB, "assets WHERE name = 'Refunds'"))
	require.Equal(t, 1, count(t, s.DB, "doc_pages"), "the text of their policy")
}

// The same for a pipeline of their own under a name the sample's had.
func TestTheLastLookKeepsRunsOfTheirPipeline(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "someone"))
	_, err := s.DB.Exec(ctx, "UPDATE ingestion_schedules SET name = 'Shop'")
	require.NoError(t, err)
	require.NoError(t, s.Remove(ctx, "someone"))
	gone, err := s.read(ctx)
	require.NoError(t, err)
	_, err = s.DB.Exec(ctx, "INSERT INTO runs (id, pipeline_name, source_name, run_id, status, started_at, created_by) VALUES (gen_random_uuid(), 'Shop', 'postgresql', 'theirs', 'completed', now(), 'admin')")
	require.NoError(t, err)
	s.sweepAgain(gone, true)
	require.Equal(t, 1, count(t, s.DB, "runs WHERE run_id = 'theirs'"))
}

// Loaded again and removed again before the last look: what is late from the first time is still looked for.
func TestASecondLoadDoesNotForgetTheFirst(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "someone"))
	old := named(t, s.DB, "assets", "bookings")
	require.NoError(t, s.Remove(ctx, "someone"))
	first, err := s.read(ctx)
	require.NoError(t, err)
	_, err = s.DB.Exec(ctx, "INSERT INTO metrics_timeseries (metric_name, metric_type, labels, hour, day) VALUES ('asset_views_total', 'counter', jsonb_build_object('asset_id', $1::text), now(), CURRENT_DATE)", old)
	require.NoError(t, err)
	require.NoError(t, s.Load(ctx, "someone"))
	require.NoError(t, s.Remove(ctx, "someone"))
	second, err := s.read(ctx)
	require.NoError(t, err)
	s.sweepAgain(first, true)
	s.sweepAgain(second, true)
	require.Empty(t, mentions(t, s.DB, []string{"%" + old + "%"}))
}

// Every way a removal can fail half way keeps the state and says failed, and the next one ends it.
func TestARemovalFailingAnywhere(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	empty := tables(t, s.DB)
	require.NoError(t, s.Load(ctx, "admin"))
	_, err := s.DB.Exec(ctx, "CREATE FUNCTION no() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RAISE EXCEPTION ''broken''; END'")
	require.NoError(t, err)
	for _, table := range []string{"ingestion_schedules", "lineage_edges", "assets", "teams", "runs", "glossary_terms"} {
		_, err := s.DB.Exec(ctx, "CREATE TRIGGER no BEFORE DELETE ON "+table+" FOR EACH ROW EXECUTE FUNCTION no()")
		require.NoError(t, err)
		if s.Remove(ctx, "someone") != nil {
			st, err := s.Status(ctx)
			require.NoError(t, err)
			require.Equal(t, Loaded, st.State, table)
			require.True(t, st.Failed, table)
			t.Log("failed at", table)
		} else {
			t.Log("did not fail at", table)
		}
		_, err = s.DB.Exec(ctx, "DROP TRIGGER no ON "+table)
		require.NoError(t, err)
	}
	if err := s.Remove(ctx, "someone"); err != nil {
		require.ErrorIs(t, err, ErrAbsent)
	}
	require.Equal(t, empty, tables(t, s.DB))
}

// A child term, an owner, a rule or a new run is not something written on the sample.
func TestNoFalseTies(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "admin"))
	run(t, s)
	run(t, s)
	sold := named(t, s.DB, "glossary_terms", "Ticket sold")
	_, err := s.Glossary.Create(ctx, glossary.CreateTermInput{Name: "Below", Definition: "x", ParentTermID: &sold, Owners: []glossary.OwnerInput{{ID: named(t, s.DB, "users", "Admin User"), Type: "user"}}})
	require.NoError(t, err)
	st, err := s.Status(ctx)
	require.NoError(t, err)
	require.Equal(t, []Tie{{Kind: "term", Name: "Below", Stays: true}}, st.Ties)
}

// Documentation someone put on a sample table goes with it, so it is named.
func TestDocumentationOnTheSampleIsNamed(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "someone"))
	_, err := s.DB.Exec(ctx, "INSERT INTO documentation (mrn, content, source) SELECT mrn, 'Our words', 'me' FROM assets WHERE name = 'bookings'")
	require.NoError(t, err)
	st, err := s.Status(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, st.Ties)
}

// Someone gives a pipeline of their own a name that the sample's once had. What it found is theirs.
func TestRemovalKeepsWhatAPipelineOfAFormerNameFound(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "someone"))
	_, err := s.DB.Exec(ctx, "UPDATE ingestion_schedules SET name = 'Shop'")
	require.NoError(t, err)
	run(t, s)
	_, err = s.DB.Exec(ctx, "UPDATE ingestion_schedules SET name = 'Cinemas'")
	require.NoError(t, err)
	name, at := "orders", "mrn://asset/table/mysql/shop.orders"
	theirs, err := s.Assets.Create(ctx, asset.CreateInput{Name: &name, MRN: &at, Type: "Table", Providers: []string{"MySQL"}, CreatedBy: "admin"})
	require.NoError(t, err)
	_, err = s.Assets.Contribute(ctx, theirs.ID, "run:Shop/mysql", asset.RoleNative, asset.ContributionFields{}, true)
	require.NoError(t, err)
	for _, q := range []string{
		"INSERT INTO ingestion_schedules (id, name, plugin_id, config, cron_expression) VALUES (gen_random_uuid(), 'Shop', 'mysql', '{}', '')",
		"INSERT INTO runs (id, pipeline_name, source_name, run_id, status, started_at, created_by) VALUES (gen_random_uuid(), 'Shop', 'mysql', 'theirs', 'completed', now(), 'admin')",
	} {
		_, err = s.DB.Exec(ctx, q)
		require.NoError(t, err)
	}
	require.NoError(t, s.Remove(ctx, "someone"))
	gone, err := s.read(ctx)
	require.NoError(t, err)
	s.sweepAgain(gone, true)
	require.Equal(t, 1, count(t, s.DB, "assets"))
	require.Equal(t, 1, count(t, s.DB, "runs"))
	require.Equal(t, 1, count(t, s.DB, "ingestion_schedules"))
}
