package sample

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/runs"
)

func named(t *testing.T, db *pgxpool.Pool, table, name string) string {
	t.Helper()
	var id string
	require.NoError(t, db.QueryRow(context.Background(), "SELECT id::text FROM "+table+" WHERE name = $1", name).Scan(&id), name)
	return id
}

// ours is what a person makes of their own. With the sample there, everything they make is also tied to it.
func ours(t *testing.T, s *Sample, tied bool) {
	t.Helper()
	ctx := context.Background()
	me := named(t, s.DB, "users", "Admin User")
	mine, err := s.Teams.CreateTeam(ctx, "Our team", "", &me)
	require.NoError(t, err)
	term, err := s.Glossary.Create(ctx, glossary.CreateTermInput{Name: "Our term", Definition: "Ours.", Owners: []glossary.OwnerInput{{ID: mine.ID, Type: "team"}}})
	require.NoError(t, err)
	name := "our_table"
	at := mrn.Asset("Table", "MySQL", name).String()
	table, err := s.Assets.Create(ctx, asset.CreateInput{Name: &name, MRN: &at, Type: "Table", Providers: []string{"MySQL"}, Tags: []string{"core"}, CreatedBy: "admin"})
	require.NoError(t, err)
	require.NoError(t, s.Teams.AddAssetOwner(ctx, table.ID, "team", mine.ID))
	require.NoError(t, s.Assets.AddTerms(ctx, table.ID, []string{term.ID}, "manual", ""))
	text := "Compared with Tinderlight Cinemas."
	_, err = s.Docs.CreatePage(ctx, docs.EntityTypeAsset, at, docs.CreatePageInput{Title: "Our note", Content: &text}, &me)
	require.NoError(t, err)
	product := uuid.NewString()
	for _, q := range []string{
		"INSERT INTO data_products (id, name) VALUES ('" + product + "', 'Our product')",
		"INSERT INTO data_product_memberships (data_product_id, asset_id, source) VALUES ('" + product + "', '" + table.ID + "', 'manual')",
		"INSERT INTO saved_queries (user_id, name, statement, source_name) VALUES ('" + me + "', 'Our query', 'SELECT 1', '" + Source + "')",
		"INSERT INTO recent_views (user_id, kind, item_id) VALUES ('" + me + "', 'asset', '" + table.ID + "')",
	} {
		_, err := s.DB.Exec(ctx, q)
		require.NoError(t, err, q)
	}
	if !tied {
		return
	}

	bookings, films := named(t, s.DB, "assets", "bookings"), named(t, s.DB, "assets", "films")
	sold, takings, box := named(t, s.DB, "glossary_terms", "Ticket sold"), named(t, s.DB, "glossary_terms", "Takings"), named(t, s.DB, "teams", "Box Office")
	var from string
	require.NoError(t, s.DB.QueryRow(ctx, "SELECT mrn FROM assets WHERE id = $1", bookings).Scan(&from))
	_, err = s.Lineage.CreateDirectLineage(ctx, from, at, "DIRECT", "")
	require.NoError(t, err)
	require.NoError(t, s.Assets.AddTerms(ctx, table.ID, []string{sold}, "manual", ""))
	require.NoError(t, s.Assets.AddTerms(ctx, bookings, []string{term.ID}, "manual", ""))
	require.NoError(t, s.Teams.AddAssetOwner(ctx, table.ID, "team", box))
	_, err = s.Docs.CreatePage(ctx, docs.EntityTypeAsset, from, docs.CreatePageInput{Title: "On your table", Content: &text}, &me)
	require.NoError(t, err)
	// They also took one of the sample's terms out themselves.
	require.NoError(t, s.Glossary.Delete(ctx, takings))
	for _, q := range []string{
		"UPDATE glossary_terms SET parent_term_id = '" + sold + "' WHERE id = '" + term.ID + "'",
		"INSERT INTO data_product_memberships (data_product_id, asset_id, source) VALUES ('" + product + "', '" + films + "', 'manual')",
		"INSERT INTO recent_views (user_id, kind, item_id) VALUES ('" + me + "', 'asset', '" + bookings + "'), ('" + me + "', 'glossary_term', '" + sold + "')",
		"INSERT INTO metrics_timeseries (metric_name, metric_type, labels, hour, day) VALUES ('asset.row_count', 'gauge', '{\"asset_mrn\": \"" + from + "\"}', now(), CURRENT_DATE)",
		"INSERT INTO notifications (user_id, recipient_id, type, title, message, data) VALUES ('" + me + "', '" + me + "', 'asset_change', 'x', 'x', '{\"asset_mrn\": \"" + from + "\"}'), ('" + me + "', '" + me + "', 'pipeline_run', 'x', 'x', '{\"pipeline_name\": \"My cinemas\"}')",
		"INSERT INTO metrics_timeseries (metric_name, metric_type, labels, hour, day) VALUES ('asset_views_total', 'counter', '{\"asset_id\": \"" + bookings + "\"}', now(), CURRENT_DATE)",
		"INSERT INTO data_queries (principal_type, principal_id, audit_subject, client, source_name, statement, referenced_mrns, decision, status) VALUES ('user', '" + me + "', 'admin', 'ui', '" + Source + "', 'SELECT 1', ARRAY['" + from + "'], 'allowed', 'succeeded')",
		"INSERT INTO data_query_stats_hourly (bucket, principal_type, principal_id, audit_subject, source_name, decision, status) VALUES (now(), 'user', '" + me + "', 'admin', '" + Source + "', 'allowed', 'succeeded')",
		"INSERT INTO data_query_table_stats_hourly (bucket, mrn, principal_type, principal_id, audit_subject, decision) VALUES (now(), '" + from + "', 'user', '" + me + "', 'admin', 'allowed')",
	} {
		_, err := s.DB.Exec(ctx, q)
		require.NoError(t, err, q)
	}
}

// run runs the sample's pipeline once more, as a person would.
func run(t *testing.T, s *Sample) {
	t.Helper()
	ctx := context.Background()
	r, err := s.read(ctx)
	require.NoError(t, err)
	job, err := s.Pipelines.CreateJobRun(ctx, &r.Pipeline, "admin")
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		j, err := s.Pipelines.GetJobRun(ctx, job.ID)
		return err == nil && j.Status == runs.JobStatusSucceeded
	}, 30*time.Second, 50*time.Millisecond)
}

// mentions is every row of any table that says one of words, by table.
func mentions(t *testing.T, db *pgxpool.Pool, words []string) []string {
	t.Helper()
	var out []string
	for table := range tables(t, db) {
		rows, err := db.Query(context.Background(), fmt.Sprintf("SELECT t::text FROM %s t WHERE lower(t::text) LIKE ANY($1)", table), words)
		require.NoError(t, err)
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		for _, f := range found {
			out = append(out, table+": "+f)
		}
	}
	return out
}

func TestRemoveLeavesOnlyWhatPeopleMade(t *testing.T) {
	ctx := context.Background()
	without, _ := marmot(t)
	ours(t, without, false)

	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "admin"))
	before, err := s.read(ctx)
	require.NoError(t, err)
	run(t, s)
	// It may be renamed, and run under the new name.
	_, err = s.DB.Exec(ctx, "UPDATE ingestion_schedules SET name = 'My cinemas' WHERE id = $1", before.Pipeline)
	require.NoError(t, err)
	run(t, s)
	ours(t, s, true)

	st, err := s.Status(ctx)
	require.NoError(t, err)
	require.Equal(t, []Tie{
		{Kind: "note", Name: "On your table"},
		{Kind: "asset", Name: "our_table", Stays: true}, {Kind: "data_product", Name: "Our product", Stays: true}, {Kind: "saved_query", Name: "Our query", Stays: true}, {Kind: "term", Name: "Our term", Stays: true},
	}, st.Ties)

	words := []string{"%my cinemas%", "%ticket sold%", "%monday takings%", "%ambercombe%", "%" + s.Server.database() + "%"}
	for _, id := range append(append(append([]string{before.Pipeline}, before.Assets...), before.Terms...), before.Teams...) {
		words = append(words, "%"+strings.ToLower(id)+"%")
	}
	require.NotEmpty(t, mentions(t, s.DB, words))

	require.NoError(t, s.Remove(ctx, "someone else"))
	require.Empty(t, mentions(t, s.DB, words))
	expected, left := tables(t, without.DB), tables(t, s.DB)
	// Their term keeps answering to the addresses it had, below one of the sample's and before that.
	expected["public.mrn_aliases"] = 2
	require.Equal(t, 2, count(t, s.DB, "mrn_aliases l JOIN glossary_terms g ON g.id::text = l.entity_id WHERE g.name = 'Our term'"))
	require.Equal(t, expected, left)
	require.Equal(t, 1, count(t, s.DB, "assets WHERE name = 'our_table' AND 'core' = ANY(tags)"))
	require.Equal(t, 1, count(t, s.DB, "summary_counts WHERE dimension = 'entity_type' AND key = 'glossary' AND count = 1"))
	database, role := exists(t, s.Server)
	require.False(t, database || role)

	r, err := s.read(ctx)
	require.NoError(t, err)
	s.sweepAgain(r, true)
	// All that is left says who loaded it and who removed it.
	r, err = s.read(ctx)
	require.NoError(t, err)
	require.NotNil(t, r.RemovedAt)
	require.Equal(t, &record{State: Absent, LoadedBy: "admin", LoadedAt: r.LoadedAt, RemovedBy: "someone else", RemovedAt: r.RemovedAt}, r)

	require.ErrorIs(t, s.Remove(ctx, "someone"), ErrAbsent)
	s.Start(ctx)
	require.Equal(t, 1, count(t, s.DB, "assets"), "a start does not bring a removed sample back")
	require.ErrorIs(t, s.Load(ctx, "someone"), ErrNotEmpty)
}

// What Marmot writes a little after the removal is found as well, unless the sample has been loaded again.
func TestLateTracesAreSwept(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	empty := tables(t, s.DB)
	require.NoError(t, s.Load(ctx, "admin"))
	require.NoError(t, s.Remove(ctx, "admin"))
	gone, err := s.read(ctx)
	require.NoError(t, err)
	_, err = s.DB.Exec(ctx, "INSERT INTO data_query_stats_hourly (bucket, principal_type, principal_id, audit_subject, source_name, decision, status) VALUES (now(), 'user', 'x', 'x', $1, 'allowed', 'failed')", Source)
	require.NoError(t, err)
	s.sweepAgain(gone, false)
	require.Equal(t, empty, tables(t, s.DB))
	still, err := s.read(ctx)
	require.NoError(t, err)
	require.Equal(t, gone, still, "so that a Marmot stopped before its last look can do it at the next start")

	require.NoError(t, s.Load(ctx, "admin"))
	runs := count(t, s.DB, "runs")
	s.sweepAgain(gone, true)
	require.Equal(t, runs, count(t, s.DB, "runs"))
}

func TestTheSampleCanBeLoadedAgainOnceRemoved(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	empty := tables(t, s.DB)
	for range 2 {
		require.NoError(t, s.Load(ctx, "admin"))
		require.NoError(t, s.Remove(ctx, "admin"))
		require.Equal(t, empty, tables(t, s.DB))
	}
}

func TestAPipelinePointedAtTheirOwnServerStays(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "admin"))
	_, err := s.DB.Exec(ctx, `UPDATE ingestion_schedules SET config = jsonb_set(config, '{host}', '"db.example.org"')`)
	require.NoError(t, err)
	require.NoError(t, s.Remove(ctx, "admin"))
	require.Equal(t, 1, count(t, s.DB, "ingestion_schedules"))
	require.Zero(t, count(t, s.DB, "assets"))
}

func TestARemovalThatWasCutShortIsFinished(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	empty := tables(t, s.DB)
	require.NoError(t, s.Load(ctx, "admin"))
	ours := []string{"assets", "glossary_terms", "teams"}
	_, err := s.DB.Exec(ctx, "CREATE FUNCTION no() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RAISE EXCEPTION ''broken''; END'")
	require.NoError(t, err)
	for _, table := range ours {
		_, err := s.DB.Exec(ctx, "CREATE TRIGGER no BEFORE DELETE ON "+table+" EXECUTE FUNCTION no()")
		require.NoError(t, err)
		require.Error(t, s.Remove(ctx, "someone"))
		st, err := s.Status(ctx)
		require.NoError(t, err)
		require.Equal(t, Loaded, st.State, "it can be asked for again")
		_, err = s.DB.Exec(ctx, "DROP TRIGGER no ON "+table)
		require.NoError(t, err)
	}
	// What a Marmot that was stopped leaves is the record as it was while removing.
	_, err = s.DB.Exec(ctx, `UPDATE instance_settings SET value = jsonb_set(value, '{state}', '"removing"') WHERE key = $1`, SettingKey)
	require.NoError(t, err)
	s.Start(ctx)
	require.Equal(t, empty, tables(t, s.DB))
	r, err := s.read(ctx)
	require.NoError(t, err)
	require.Equal(t, "someone", r.RemovedBy)
}
