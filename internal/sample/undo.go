package sample

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/team"
)

// stopWait is how long removal waits for a run of the sample's pipeline that is already writing, which takes a fraction of a second. After it the run counts as dead: a Marmot that was stopped while it wrote.
const stopWait = 10 * time.Second

// undo takes out all that r says was made, and what using it left behind. Each step leaves alone what is no longer there, so it can be run again after it stopped half way.
func (s *Sample) undo(ctx context.Context, r *record) error {
	if err := s.findLast(ctx, r); err != nil {
		return err
	}
	if err := s.gather(ctx, r); err != nil {
		return err
	}
	if err := s.dropPipeline(ctx, r); err != nil {
		return fmt.Errorf("removing the sample's pipeline: %w", err)
	}
	for _, id := range r.Assets {
		if err := s.Assets.Delete(ctx, id); err != nil && !errors.Is(err, asset.ErrAssetNotFound) {
			return fmt.Errorf("removing one of the sample's assets: %w", err)
		}
	}
	for _, id := range r.Terms {
		if err := s.Glossary.Delete(ctx, id); err != nil && !errors.Is(err, glossary.ErrTermNotFound) && !errors.Is(err, glossary.ErrNotFound) {
			return fmt.Errorf("removing one of the sample's terms: %w", err)
		}
	}
	for _, id := range r.Teams {
		if err := s.dropTeam(ctx, id); err != nil {
			return fmt.Errorf("removing one of the sample's teams: %w", err)
		}
	}
	if err := s.sweep(ctx, r); err != nil {
		return fmt.Errorf("clearing up after the sample: %w", err)
	}

	// The database goes last. A server that is gone for good must not keep the rest in the catalog.
	if err := s.Server.Drop(ctx); errors.Is(err, errTaken) {
		log.Warn().Err(err).Msg("Left the database of the sample's name alone")
	} else if err != nil {
		log.Warn().Err(err).Msg("The sample's Postgres server does not answer, so its database is still there")
	}
	return nil
}

// findLast adds the thing a load was making when it was cut short, if it came to be. Only something of that name made since then can be it.
func (s *Sample) findLast(ctx context.Context, r *record) error {
	if r.Making == nil {
		return nil
	}
	query := map[string]string{
		kindTeam:     "SELECT id::text FROM teams WHERE name = $1 AND created_at >= $2 AND created_by IS NULL",
		kindTerm:     "SELECT id::text FROM glossary_terms WHERE name = $1 AND created_at >= $2 AND created_by IS NULL",
		kindAsset:    "SELECT id::text FROM assets WHERE mrn = $1 AND created_at >= $2 AND created_by = '" + madeBy + "'",
		kindPipeline: "SELECT id::text FROM ingestion_schedules WHERE name = $1 AND created_at >= $2 AND created_by IS NULL",
	}[r.Making.Kind]
	// Some of these times are this process's own, which may be a little behind the database's.
	var id string
	err := s.DB.QueryRow(ctx, query, r.Making.Name, r.Making.Since.Add(-time.Minute)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	r.keep(r.Making.Kind, id)
	return nil
}

// gather notes what the pipeline has run under and what it has written since the load, before any of it goes. Of a pipeline that someone has since pointed at a server of their own it only takes the run that loaded the sample: the rest is theirs, and stays with what it found there.
func (s *Sample) gather(ctx context.Context, r *record) error {
	theirs := false
	if r.Pipeline != "" {
		p, err := s.Pipelines.GetSchedule(ctx, r.Pipeline)
		switch {
		case errors.Is(err, runs.ErrScheduleNotFound):
			r.Pipeline = ""
		case err != nil:
			return err
		default:
			host, _ := p.Config["host"].(string)
			theirs = host != r.Host
			if theirs {
				r.Pipeline = ""
				if err := s.dropFirstRun(ctx, r.Job); err != nil {
					return err
				}
				break
			}
			if err := s.stopRuns(ctx, p.ID); err != nil {
				return err
			}
			r.Names = append(r.Names, p.Name)
		}
	}
	if !theirs {
		r.Names = append(r.Names, Source)
		var names, ids []string
		var ran []string
		if err := s.DB.QueryRow(ctx, "SELECT coalesce(array_agg(plugin_run_id::text), '{}') FROM ingestion_job_runs WHERE schedule_id::text = $1 AND plugin_run_id IS NOT NULL", r.Pipeline).Scan(&ran); err != nil {
			return err
		}
		r.Runs = append(r.Runs, ran...)
		// A run that was named otherwise, and a query, still know which pipeline they were of.
		if err := s.DB.QueryRow(ctx, `SELECT coalesce(array_agg(n), '{}') FROM (SELECT u.pipeline_name AS n FROM runs u JOIN ingestion_job_runs j ON j.plugin_run_id = u.id WHERE j.schedule_id::text = $1
			UNION SELECT source_name FROM data_queries WHERE source_id::text = $1) names WHERE n <> ''`, r.Pipeline).Scan(&names); err != nil {
			return err
		}
		r.Names = append(r.Names, names...)
		slices.Sort(r.Names)
		var err error
		if r.Names, err = s.onlyOurs(ctx, s.DB, r, slices.Compact(r.Names)); err != nil {
			return err
		}
		for _, name := range r.Names {
			ids, err := s.Assets.AssetIDsByWriter(ctx, "run:"+name+"/*")
			if err != nil {
				return err
			}
			r.Assets = append(r.Assets, ids...)
		}
		// An asset is made just before its writer is noted, so one that was made last may have none.
		if err := s.DB.QueryRow(ctx, "SELECT coalesce(array_agg(id::text), '{}') FROM assets a WHERE created_at >= $1 AND NOT EXISTS (SELECT 1 FROM asset_contributions WHERE asset_id = a.id) AND (starts_with(mrn, 'mrn://asset/table/postgresql/' || $2 || '.') OR starts_with(mrn, 'mrn://asset/view/postgresql/' || $2 || '.') OR mrn = 'mrn://asset/database/postgresql/' || $2)", r.LoadedAt.Add(-time.Minute), s.Server.database()).Scan(&ids); err != nil {
			return err
		}
		r.Assets = append(r.Assets, ids...)
		slices.Sort(r.Assets)
		r.Assets = slices.Compact(r.Assets)
	}
	var mrns []string
	if err := s.DB.QueryRow(ctx, "SELECT coalesce(array_agg(mrn), '{}') FROM assets WHERE id::text = ANY($1)", r.Assets).Scan(&mrns); err != nil {
		return err
	}
	r.MRNs = append(r.MRNs, mrns...)
	return s.write(ctx, r)
}

// onlyOurs leaves out of names what a pipeline of someone else's has or ran under. They may well take a name that the sample's pipeline once had.
func (s *Sample) onlyOurs(ctx context.Context, db rower, r *record, names []string) ([]string, error) {
	var ours []string
	err := db.QueryRow(ctx, `SELECT coalesce(array_agg(n), '{}') FROM unnest($1::text[]) n WHERE NOT EXISTS (SELECT 1 FROM ingestion_schedules p WHERE p.name = n AND p.id::text <> $3)
		AND (n = $2 OR NOT EXISTS (SELECT 1 FROM runs u WHERE u.pipeline_name = n AND u.source_name <> 'destroy' AND u.id::text <> ALL($4)))`, names, Source, r.Pipeline, append([]string{}, r.Runs...)).Scan(&ours)
	return ours, err
}

// stopRuns stops the pipeline's runs, and ends those whose Marmot was stopped while they wrote.
func (s *Sample) stopRuns(ctx context.Context, pipeline string) error {
	err := s.Pipelines.StopScheduleRuns(ctx, pipeline, stopWait)
	if !errors.Is(err, runs.ErrJobRunsStillWriting) {
		return err
	}
	_, err = s.DB.Exec(ctx, "UPDATE runs SET status = 'failed', completed_at = now() WHERE status = 'running' AND id IN (SELECT plugin_run_id FROM ingestion_job_runs WHERE schedule_id::text = $1)", pipeline)
	return err
}

func (s *Sample) dropFirstRun(ctx context.Context, job string) error {
	if _, err := s.DB.Exec(ctx, "DELETE FROM runs WHERE id = (SELECT plugin_run_id FROM ingestion_job_runs WHERE id::text = $1)", job); err != nil {
		return err
	}
	_, err := s.DB.Exec(ctx, "DELETE FROM ingestion_job_runs WHERE id::text = $1", job)
	return err
}

func (s *Sample) dropPipeline(ctx context.Context, r *record) error {
	if r.Pipeline == "" {
		return nil
	}
	for _, name := range r.Names {
		if _, err := s.Runs.DestroyPipeline(ctx, name); err != nil {
			return err
		}
	}
	return s.Pipelines.DeleteSchedule(ctx, r.Pipeline)
}

// dropTeam removes one of the sample's teams, unless someone has set it up as their own: its webhooks, chat channels and sign-in groups would go with it.
func (s *Sample) dropTeam(ctx context.Context, id string) error {
	var theirs bool
	if err := s.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM team_webhooks WHERE team_id = $1) OR EXISTS (SELECT 1 FROM chat_destinations WHERE team_id = $1) OR EXISTS (SELECT 1 FROM sso_team_mappings WHERE team_id = $1)`, id).Scan(&theirs); err != nil {
		return err
	}
	if theirs {
		return nil
	}
	if err := s.Teams.DeleteTeam(ctx, id); err != nil && !errors.Is(err, team.ErrTeamNotFound) {
		return err
	}
	return nil
}

// sweep deletes what is only kept by name, which removing the things themselves leaves behind: run and query history, what people last looked at, and terms, which are otherwise only hidden. Once the sample is gone it is called again for what was written late, and by then people may have made something of the same name or address, which it leaves alone.
func (s *Sample) sweep(ctx context.Context, r *record) error {
	things := r.things()
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		names, err := s.onlyOurs(ctx, tx, r, r.Names)
		if err != nil {
			return err
		}
		var mrns []string
		if err := tx.QueryRow(ctx, "SELECT coalesce(array_agg(m), '{}') FROM unnest($1::text[]) m WHERE NOT EXISTS (SELECT 1 FROM assets WHERE mrn = m AND NOT is_stub)", r.MRNs).Scan(&mrns); err != nil {
			return err
		}
		if r.RemovedAt == nil {
			for _, q := range []struct {
				sql string
				arg any
			}{
				{"DELETE FROM runs WHERE id::text = ANY($1)", r.Runs},
				{"DELETE FROM runs WHERE pipeline_name = ANY($1)", names},
				{"DELETE FROM documentation WHERE mrn = ANY($1)", mrns},
				{"DELETE FROM doc_pages WHERE entity_type = 'asset' AND entity_id = ANY($1)", mrns},
				{"DELETE FROM lineage_events WHERE event_data ->> 'source' = ANY($1) OR event_data ->> 'target' = ANY($1)", mrns},
			} {
				if _, err := tx.Exec(ctx, q.sql, q.arg); err != nil {
					return err
				}
			}
		}
		if _, err := tx.Exec(ctx, "DELETE FROM data_queries WHERE (source_name = ANY($1) OR referenced_mrns && $2) AND ($3::timestamptz IS NULL OR started_at <= $3)", names, mrns, r.RemovedAt); err != nil {
			return err
		}
		for _, q := range []struct {
			sql string
			arg any
		}{
			{"DELETE FROM data_query_stats_hourly WHERE source_name = ANY($1)", names},
			{"DELETE FROM data_query_access_requests WHERE source_name = ANY($1)", names},
			{"DELETE FROM data_query_table_stats_hourly WHERE mrn = ANY($1)", mrns},
			{"DELETE FROM metrics_timeseries WHERE labels ->> 'asset_id' = ANY($1)", things},
			{"DELETE FROM metrics_timeseries WHERE labels ->> 'asset_mrn' = ANY($1)", mrns},
			{"DELETE FROM notifications WHERE data ->> 'asset_mrn' = ANY($1)", mrns},
			{"DELETE FROM notifications WHERE data ->> 'pipeline_name' = ANY($1)", names},
			{"DELETE FROM notifications WHERE data ->> 'team_id' = ANY($1) AND NOT EXISTS (SELECT 1 FROM teams WHERE id::text = data ->> 'team_id')", things},
			{"DELETE FROM recent_views WHERE item_id = ANY($1)", things},
			// Marmot counts a term out both when it is hidden and when its row goes, so it is counted in again first.
			{"UPDATE summary_counts SET count = count + (SELECT count(*) FROM glossary_terms WHERE id::text = ANY($1) AND deleted_at IS NOT NULL) WHERE dimension = 'entity_type' AND key = 'glossary'", r.Terms},
			{"DELETE FROM mrn_aliases WHERE kind = 'glossary-term' AND entity_id = ANY($1)", r.Terms},
			{"DELETE FROM glossary_terms WHERE id::text = ANY($1)", r.Terms},
			// A count of nothing still says the name of what was counted, such as a tag.
			{"DELETE FROM summary_counts WHERE count = 0 AND dimension <> $1", "entity_type"},
			{"DELETE FROM zone_bindings WHERE lower(host) = ANY($1)", []string{s.Server.address()}},
		} {
			if _, err := tx.Exec(ctx, q.sql, q.arg); err != nil {
				return err
			}
		}
		return nil
	})
}
