package sample

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/plugin-sdk/mrn"
)

// theirPipeline is a pipeline of someone's own that ran once and found one table.
func theirPipeline(t *testing.T, s *Sample, name, table string) {
	t.Helper()
	ctx := context.Background()
	at := "mrn://asset/table/mysql/shop." + table
	a, err := s.Assets.Create(ctx, asset.CreateInput{Name: &table, MRN: &at, Type: "Table", Providers: []string{"MySQL"}, CreatedBy: "admin"})
	require.NoError(t, err)
	_, err = s.Assets.Contribute(ctx, a.ID, "run:"+name+"/mysql", asset.RoleNative, asset.ContributionFields{}, true)
	require.NoError(t, err)
	_, err = s.DB.Exec(ctx, "INSERT INTO ingestion_schedules (id, name, plugin_id, config, cron_expression) VALUES (gen_random_uuid(), $1, 'mysql', '{}', '')", name)
	require.NoError(t, err)
	_, err = s.DB.Exec(ctx, "INSERT INTO runs (id, pipeline_name, source_name, run_id, status, started_at, created_by) VALUES (gen_random_uuid(), $1, 'mysql', 'theirs', 'completed', now(), 'admin')", name)
	require.NoError(t, err)
}

// A pipeline's name may hold a slash, so one that goes on from the sample's starts as it does.
func TestAPipelineWhoseNameGoesOnPastASlashIsTheirs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "someone"))
	run(t, s)
	theirPipeline(t, s, Source+"/north", "orders")
	require.NoError(t, s.Remove(ctx, "someone"))
	require.Equal(t, 1, count(t, s.DB, "assets WHERE name = 'orders'"))
	require.Equal(t, 1, count(t, s.DB, "runs WHERE run_id = 'theirs'"))
}

// What the sample's pipeline found and a pipeline of theirs found too, such as the database "postgres" once the filter is taken off, is theirs as well.
func TestWhatBothFoundStays(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "someone"))
	theirPipeline(t, s, "Ours", "both")
	_, err := s.Assets.Contribute(ctx, named(t, s.DB, "assets", "both"), "run:"+Source+"/postgresql", asset.RoleNative, asset.ContributionFields{}, true)
	require.NoError(t, err)
	st, err := s.Status(ctx)
	require.NoError(t, err)
	t.Log("ties", st.Ties)
	require.NoError(t, s.Remove(ctx, "someone"))
	require.Equal(t, 1, count(t, s.DB, "assets WHERE name = 'both'"))
}

// The removal fails half way, someone takes the name, and it is asked for again.
func TestANameTakenBetweenTwoTries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, table := range []string{"assets", "teams", "runs", "glossary_terms"} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			s, _ := marmot(t)
			require.NoError(t, s.Load(ctx, "someone"))
			run(t, s)
			_, err := s.DB.Exec(ctx, "CREATE FUNCTION no() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RAISE EXCEPTION ''broken''; END'; CREATE TRIGGER no BEFORE DELETE ON "+table+" FOR EACH ROW EXECUTE FUNCTION no()")
			require.NoError(t, err)
			require.Error(t, s.Remove(ctx, "someone"))
			_, err = s.DB.Exec(ctx, "DROP FUNCTION no() CASCADE")
			require.NoError(t, err)
			theirPipeline(t, s, Source, "orders")
			require.NoError(t, s.Remove(ctx, "someone"))
			gone, err := s.read(ctx)
			require.NoError(t, err)
			s.sweepAgain(gone, true)
			require.Equal(t, 1, count(t, s.DB, "assets"))
			require.Equal(t, 1, count(t, s.DB, "runs WHERE run_id = 'theirs'"))
			require.Empty(t, mentions(t, s.DB, []string{"%" + s.Server.database() + "%", "%destroy%"}))
			require.Equal(t, 1, count(t, s.DB, "runs"))
		})
	}
}

// The same, found by the sample's real pipeline. A person's words on what only the sample's pipeline found are named before they go.
func TestWhatThePipelineFindsLater(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "someone"))
	r, err := s.read(ctx)
	require.NoError(t, err)
	writer := "run:" + Source + "/postgresql#schedule:" + r.Pipeline
	theirPipeline(t, s, "Ours", "both")
	make := func(name string) string {
		at := "mrn://asset/table/mysql/" + name
		a, err := s.Assets.Create(ctx, asset.CreateInput{Name: &name, MRN: &at, Type: "Table", Providers: []string{"MySQL"}, CreatedBy: "admin", Writer: writer, Role: asset.RoleNative})
		require.NoError(t, err)
		return a.ID
	}
	byHand, at := "by hand", "mrn://asset/table/mysql/hand"
	hand, err := s.Assets.Create(ctx, asset.CreateInput{Name: &byHand, MRN: &at, Type: "Table", Providers: []string{"MySQL"}, CreatedBy: "admin"})
	require.NoError(t, err)
	for _, id := range []string{hand.ID, named(t, s.DB, "assets", "both")} {
		_, err = s.Assets.Contribute(ctx, id, writer, asset.RoleNative, asset.ContributionFields{}, true)
		require.NoError(t, err)
	}
	_, err = s.Assets.AddTag(ctx, make("later"), "ours")
	require.NoError(t, err)
	st, err := s.Status(ctx)
	require.NoError(t, err)
	require.Equal(t, []Tie{{Kind: "asset", Name: "later"}}, st.Ties)
	require.NoError(t, s.Remove(ctx, "someone"))
	require.Equal(t, 2, count(t, s.DB, "assets"))
	require.Zero(t, count(t, s.DB, "assets WHERE name = 'later'"))
	require.Zero(t, count(t, s.DB, "asset_contributions WHERE writer LIKE '%"+r.Pipeline+"'"))
}

// Someone's run can pass itself off as the sample's pipeline. A table it says is on another server stays.
func TestATableOnAnotherServerStays(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "someone"))
	r, err := s.read(ctx)
	require.NoError(t, err)
	for name, where := range map[string]map[string]any{"elsewhere": {"host": "db.example.org", "port": s.Server.Port}, "next door": {"host": s.Server.Host, "port": s.Server.Port + 1}, "here": {"host": s.Server.Host, "port": s.Server.Port}} {
		at := mrn.Asset("Table", "PostgreSQL", name).String()
		_, err := s.Assets.Create(ctx, asset.CreateInput{Name: &name, MRN: &at, Type: "Table", Providers: []string{"PostgreSQL"}, CreatedBy: "admin", Metadata: where, Writer: "run:" + Source + "/postgresql#schedule:" + r.Pipeline, Role: asset.RoleNative})
		require.NoError(t, err)
	}
	require.NoError(t, s.Remove(ctx, "someone"))
	require.Equal(t, 2, count(t, s.DB, "assets"))
	require.Zero(t, count(t, s.DB, "assets WHERE name = 'here'"))
}
