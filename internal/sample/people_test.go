package sample

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/core/glossary"
)

// A Marmot (or its Postgres) that is stopped while the sample's pipeline writes leaves the plugin run "running" for ever: nothing but a hand-made POST /runs/cleanup ends it.
func cutShortWhileWriting(t *testing.T, s *Sample) {
	ctx := context.Background()
	_, err := s.DB.Exec(ctx, "UPDATE ingestion_job_runs SET status = 'running', finished_at = NULL, writing_at = now()")
	require.NoError(t, err)
	_, err = s.DB.Exec(ctx, "UPDATE runs SET status = 'running', completed_at = NULL")
	require.NoError(t, err)
	_, err = s.DB.Exec(ctx, `UPDATE instance_settings SET value = jsonb_set(value, '{state}', '"loading"') WHERE key = $1`, SettingKey)
	require.NoError(t, err)
}

func TestALoadCutShortWhileThePipelineWrites(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "someone"))
	cutShortWhileWriting(t, s)
	require.NoError(t, s.Load(ctx, "Marmot"), "the next start clears up and loads")
}

func TestAFailedRemovalOfAHalfLoadIsNotCalledLoaded(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "someone"))
	cutShortWhileWriting(t, s)
	if s.Remove(ctx, "someone") != nil {
		st, err := s.Status(ctx)
		require.NoError(t, err)
		require.NotEqual(t, Loaded, st.State, "it was still loading, so it is not there")
	}
}

// An asset is made in one statement and its writer noted in the next, so a stop between the two leaves an asset nobody is written down for.
func TestAnAssetWhoseWriterWasNotNotedGoesToo(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "someone"))
	_, err := s.DB.Exec(ctx, "DELETE FROM asset_contributions WHERE asset_id = (SELECT id FROM assets WHERE name = 'films')")
	require.NoError(t, err)
	_, err = s.DB.Exec(ctx, `UPDATE instance_settings SET value = jsonb_set(value - 'assets', '{state}', '"loading"') WHERE key = $1`, SettingKey)
	require.NoError(t, err)
	r, err := s.read(ctx)
	require.NoError(t, err)
	require.NoError(t, s.undo(ctx, r))
	require.Zero(t, count(t, s.DB, "assets WHERE name = 'films'"))
}

// A table someone wrote down by hand is theirs, also when its address looks like one of the sample's.
func TestATableOfTheirOwnAtTheSamplesAddressStays(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "someone"))
	name := s.Server.database() + ".public.theirs"
	at := mrn.Asset("Table", "PostgreSQL", name).String()
	_, err := s.Assets.Create(ctx, asset.CreateInput{Name: &name, MRN: &at, Type: "Table", Providers: []string{"PostgreSQL"}, CreatedBy: "admin"})
	require.NoError(t, err)
	require.NoError(t, s.Remove(ctx, "admin"))
	require.Equal(t, 1, count(t, s.DB, "assets"))
}

// A pipeline renamed twice ran under a name that is neither the first nor the last.
func TestANameInBetweenLeavesNothing(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "someone"))
	_, err := s.DB.Exec(ctx, "UPDATE ingestion_schedules SET name = 'Middling'")
	require.NoError(t, err)
	run(t, s)
	_, err = s.DB.Exec(ctx, "UPDATE ingestion_schedules SET name = 'Lastly'")
	require.NoError(t, err)
	require.NoError(t, s.Remove(ctx, "someone"))
	require.Empty(t, mentions(t, s.DB, []string{"%middling%"}))
}

// A pipeline they pointed at a server of their own stays, so what it ran and answered there does too.
func TestTheHistoryOfAPipelineThatStaysStays(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.Load(ctx, "someone"))
	_, err := s.DB.Exec(ctx, `UPDATE ingestion_schedules SET config = jsonb_set(config, '{host}', '"db.example.org"')`)
	require.NoError(t, err)
	_, err = s.DB.Exec(ctx, "INSERT INTO runs (id, pipeline_name, source_name, run_id, status, started_at, created_by) VALUES (gen_random_uuid(), $1, 'postgresql', 'theirs', 'completed', now(), 'admin')", Source)
	require.NoError(t, err)
	require.NoError(t, s.Remove(ctx, "someone"))
	require.Equal(t, 1, count(t, s.DB, "runs WHERE run_id = 'theirs'"))
}

// What a person wrote on the sample's own things goes with it, so the confirmation has to say so.
func TestWhatPeopleWroteOnTheSampleIsNamed(t *testing.T) {
	ctx := context.Background()
	for what, write := range map[string]func(t *testing.T, s *Sample, me, mrn, id string){
		"a note by a service account": func(t *testing.T, s *Sample, _, mrn, _ string) {
			_, err := s.Docs.CreatePage(ctx, docs.EntityTypeAsset, mrn, docs.CreatePageInput{Title: "By our agent"}, nil)
			require.NoError(t, err)
		},
		"a saved query": func(t *testing.T, s *Sample, me, _, _ string) {
			_, err := s.DB.Exec(ctx, "INSERT INTO saved_queries (user_id, name, statement, source_name) VALUES ($1, 'Our query', 'SELECT 1', $2)", me, Source)
			require.NoError(t, err)
		},
		"a tag": func(t *testing.T, s *Sample, _, _, id string) {
			_, err := s.Assets.AddTag(ctx, id, "ours")
			require.NoError(t, err)
		},
		"a definition": func(t *testing.T, s *Sample, _, _, _ string) {
			words := "Our own words"
			_, err := s.Glossary.Update(ctx, named(t, s.DB, "glossary_terms", "Takings"), glossary.UpdateTermInput{Definition: &words})
			require.NoError(t, err)
		},
		"a description": func(t *testing.T, s *Sample, _, _, id string) {
			words := "Our own words"
			_, err := s.Assets.Update(ctx, id, asset.UpdateInput{UserDescription: &words})
			require.NoError(t, err)
		},
	} {
		t.Run(what, func(t *testing.T) {
			s, _ := marmot(t)
			require.NoError(t, s.Load(ctx, "someone"))
			id := named(t, s.DB, "assets", "bookings")
			var at string
			require.NoError(t, s.DB.QueryRow(ctx, "SELECT mrn FROM assets WHERE id = $1", id).Scan(&at))
			untouched, err := s.Status(ctx)
			require.NoError(t, err)
			require.Empty(t, untouched.Ties, "nothing but the sample is there")
			write(t, s, named(t, s.DB, "users", "Admin User"), at, id)
			st, err := s.Status(ctx)
			require.NoError(t, err)
			require.NotEmpty(t, st.Ties)
		})
	}
}

// A load whose Marmot is gone has nobody at work on it, and says so instead of waiting for ever.
func TestALoadNobodyWorksOnShowsAsFailed(t *testing.T) {
	ctx := context.Background()
	s, _ := marmot(t)
	require.NoError(t, s.write(ctx, &record{State: Loading}))
	st, err := s.Status(ctx)
	require.NoError(t, err)
	require.True(t, st.Failed)
	require.NoError(t, s.alone(ctx, func(pgx.Tx) error {
		st, err = s.Status(ctx)
		return err
	}))
	require.False(t, st.Failed)
}
