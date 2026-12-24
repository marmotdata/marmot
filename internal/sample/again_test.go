package sample

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
)

func d2block(t *testing.T, s *Sample, table string) func() {
	t.Helper()
	ctx := context.Background()
	_, err := s.DB.Exec(ctx, "CREATE FUNCTION no() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RAISE EXCEPTION ''broken''; END'; CREATE TRIGGER no BEFORE DELETE ON "+table+" FOR EACH ROW EXECUTE FUNCTION no()")
	require.NoError(t, err)
	return func() { _, err := s.DB.Exec(ctx, "DROP FUNCTION no() CASCADE"); require.NoError(t, err) }
}

func d2later(t *testing.T, s *Sample, name, writer string) string {
	t.Helper()
	at := "mrn://asset/database/postgresql/" + name
	a, err := s.Assets.Create(context.Background(), asset.CreateInput{Name: &name, MRN: &at, Type: "Database", Providers: []string{"PostgreSQL"}, CreatedBy: "admin", Writer: writer, Role: asset.RoleNative})
	require.NoError(t, err)
	return a.ID
}

func d2end(t *testing.T, s *Sample) {
	t.Helper()
	gone, err := s.read(context.Background())
	require.NoError(t, err)
	s.sweepAgain(gone, true)
}

// They delete the sample's pipeline themselves first, then remove the sample. Its runs, queries and notices are the sample's still.
func TestTheyDeleteThePipelineFirst(t *testing.T) {
	ctx := context.Background()
	for _, renamed := range []bool{false, true} {
		s, _ := marmot(t)
		require.NoError(t, s.Load(ctx, "someone"))
		r, err := s.read(ctx)
		require.NoError(t, err)
		if renamed {
			rename(t, s, "Shop")
		}
		run(t, s)
		name := Source
		if renamed {
			name = "Shop"
		}
		_, err = s.DB.Exec(ctx, "INSERT INTO data_queries (principal_type, principal_id, audit_subject, client, source_name, source_id, statement, decision, status) VALUES ('user', 'x', 'admin', 'ui', $2, $1, 'SELECT oops', 'denied', 'denied')", r.Pipeline, name)
		require.NoError(t, err)
		d2later(t, s, "postgres", "run:"+name+"/postgresql#schedule:"+r.Pipeline)
		require.NoError(t, s.Pipelines.DeleteSchedule(ctx, r.Pipeline))
		st, err := s.Status(ctx)
		require.NoError(t, err)
		t.Log("ties", st.Ties)
		require.NoError(t, s.Remove(ctx, "someone"))
		d2end(t, s)
		for _, m := range mentions(t, s.DB, []string{"%tinderlight%", "%cinema%"}) {
			t.Errorf("renamed %v: %s", renamed, m)
		}
		for _, q := range []string{"runs", "assets", "data_queries", "run_entities", "run_checkpoints", "lineage_events", "lineage_edges"} {
			if n := count(t, s.DB, q); n != 0 {
				t.Errorf("renamed %v: %s left %d", renamed, q, n)
			}
		}
	}
}

// The removal fails after it noted "postgres", their pipeline finds it too and they write on it, and it is asked for again.
func TestSharedBetweenTwoTries(t *testing.T) {
	ctx := context.Background()
	for _, table := range []string{"assets", "teams", "runs"} {
		t.Run(table, func(t *testing.T) {
			s, _ := marmot(t)
			require.NoError(t, s.Load(ctx, "someone"))
			r, err := s.read(ctx)
			require.NoError(t, err)
			d2later(t, s, "postgres", "run:"+Source+"/postgresql#schedule:"+r.Pipeline)
			free := d2block(t, s, table)
			require.Error(t, s.Remove(ctx, "someone"))
			free()
			var id string
			if s.DB.QueryRow(ctx, "SELECT id FROM assets WHERE name = 'postgres'").Scan(&id) != nil {
				id = d2later(t, s, "postgres", "run:Ours/postgresql#schedule:theirs")
			} else {
				_, err = s.Assets.Contribute(ctx, id, "run:Ours/postgresql#schedule:theirs", asset.RoleNative, asset.ContributionFields{}, true)
				require.NoError(t, err)
			}
			_, err = s.Assets.AddTag(ctx, id, "mine")
			require.NoError(t, err)
			st, err := s.Status(ctx)
			require.NoError(t, err)
			t.Log("ties", st.Ties)
			require.NoError(t, s.Remove(ctx, "someone"))
			d2end(t, s)
			require.Equal(t, 1, count(t, s.DB, "assets"), "their postgres")
		})
	}
}

// A table the load made that a pipeline of theirs finds too: it goes, so it should be named.
func TestALoadedTableTheirsFindsIsNamed(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "someone"))
	_, err := s.Assets.Contribute(ctx, named(t, s.DB, "assets", "cinemas"), "run:Ours/postgresql#schedule:theirs", asset.RoleNative, asset.ContributionFields{}, true)
	require.NoError(t, err)
	st, err := s.Status(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, st.Ties)
}

// Withdrawing from a shared asset fails half way; nothing of theirs goes and the next try is clean.
func TestFailingWithASharedAsset(t *testing.T) {
	ctx := context.Background()
	for _, table := range []string{"asset_contributions", "ingestion_schedules", "assets", "teams", "glossary_terms", "runs", "data_queries", "lineage_events", "recent_views"} {
		t.Run(table, func(t *testing.T) {
			s, _ := marmot(t)
			require.NoError(t, s.Load(ctx, "someone"))
			r, err := s.read(ctx)
			require.NoError(t, err)
			run(t, s)
			writer := "run:" + Source + "/postgresql#schedule:" + r.Pipeline
			id := d2later(t, s, "postgres", writer)
			_, err = s.Assets.Contribute(ctx, id, "run:Ours/postgresql#schedule:theirs", asset.RoleNative, asset.ContributionFields{}, true)
			require.NoError(t, err)
			d2later(t, s, "template", writer)
			_, err = s.DB.Exec(ctx, "INSERT INTO data_queries (principal_type, principal_id, audit_subject, client, source_name, source_id, statement, decision, status) VALUES ('user', 'x', 'admin', 'ui', $2, $1, 'SELECT oops', 'denied', 'denied')", r.Pipeline, Source)
			require.NoError(t, err)
			free := d2block(t, s, table)
			failed := s.Remove(ctx, "someone")
			t.Log("first try:", failed)
			free()
			if failed != nil {
				// Marmot is started again, and it is asked for again.
				require.NoError(t, s.Remove(ctx, "someone"))
			}
			d2end(t, s)
			require.Equal(t, 1, count(t, s.DB, "assets"))
			require.Equal(t, 1, count(t, s.DB, "assets WHERE name = 'postgres'"))
			require.Zero(t, count(t, s.DB, "asset_contributions WHERE writer LIKE '%"+r.Pipeline+"'"))
			require.Zero(t, count(t, s.DB, "runs"))
			require.Zero(t, count(t, s.DB, "data_queries"))
			require.Empty(t, mentions(t, s.DB, []string{"%tinderlight%", "%cinema%"}))
		})
	}
}

// Someone takes the sample apart by hand before they remove it: the pipeline together with what it found, and a policy. What names them still goes.
func TestTheyTakeItApartFirst(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	empty := tables(t, s.DB)
	require.NoError(t, s.Load(ctx, "admin"))
	r, err := s.read(ctx)
	require.NoError(t, err)
	table := named(t, s.DB, "assets", "bookings")
	for _, q := range []string{
		"INSERT INTO runs (id, pipeline_name, source_name, run_id, status, started_at, created_by) VALUES (gen_random_uuid(), '" + Source + "', 'destroy', 'd', 'completed', now(), 'system')",
		"INSERT INTO data_query_table_stats_hourly (bucket, mrn, principal_type, principal_id, audit_subject, decision, queries) SELECT now(), mrn, 'user', 'x', 'admin', 'allowed', 1 FROM assets WHERE id = '" + table + "'",
		"INSERT INTO metrics_timeseries (metric_name, metric_type, labels, hour, day) SELECT 'views', 'counter', jsonb_build_object('asset_mrn', mrn), now(), CURRENT_DATE FROM assets WHERE name = 'Refunds'",
	} {
		_, err := s.DB.Exec(ctx, q)
		require.NoError(t, err, q)
	}
	require.NoError(t, s.Assets.Delete(ctx, table))
	require.NoError(t, s.Assets.Delete(ctx, named(t, s.DB, "assets", "Refunds")))
	require.NoError(t, s.Pipelines.DeleteSchedule(ctx, r.Pipeline))
	require.NoError(t, s.Remove(ctx, "admin"))
	require.Equal(t, empty, tables(t, s.DB))
}

// They had a pipeline under a name the sample's once had, asked it something, and deleted it before it ever ran. What they asked is theirs.
func TestAskedButNeverRan(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "someone"))
	rename(t, s, "Shop")
	run(t, s)
	rename(t, s, "Cinemas")
	_, err := s.DB.Exec(ctx, "INSERT INTO data_queries (principal_type, principal_id, audit_subject, client, source_name, source_id, statement, decision, status) VALUES ('user', 'x', 'admin', 'ui', 'Shop', gen_random_uuid(), 'SELECT 1 FROM orders', 'allowed', 'completed')")
	require.NoError(t, err)
	require.NoError(t, s.Remove(ctx, "someone"))
	require.Equal(t, 1, count(t, s.DB, "data_queries"))
}
