package sample

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
)

// late is when to look again after a removal: once the page views and queries that were on their way are written, and once the notices that things were deleted are sent, which Marmot saves up for five minutes.
var late = []time.Duration{15 * time.Second, 6 * time.Minute}

// maxTies bounds the list a person reads before they remove the sample.
const maxTies = 20

// Tie is something a person made that leans on the sample.
type Tie struct {
	Kind string `json:"kind" enums:"asset,term,pipeline,data_product,note,team,asset_rule,saved_query,agent"`
	Name string `json:"name"`
	// Stays is false for one of the sample's own things that people have written on, or a note there, which goes with the sample. What stays only loses its link to it.
	Stays bool `json:"stays"`
} // @name SampleTie

// Remove takes the sample out and keeps who loaded and who removed it. It is refused with ErrAbsent or ErrBusy.
func (s *Sample) Remove(ctx context.Context, by string) error {
	return s.alone(ctx, func(pgx.Tx) error {
		r, err := s.read(ctx)
		if err != nil {
			return err
		}
		if r.State == Absent {
			return ErrAbsent
		}
		was := r.State
		r.State, r.RemovedBy, r.Failed = Removing, by, false
		if err := s.write(ctx, r); err != nil {
			return err
		}
		if err := s.undo(ctx, r); err != nil {
			// It can be asked for again, and shows as what it still is.
			r.State, r.Failed = was, true
			keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			return errors.Join(err, s.write(keep, r))
		}
		now := time.Now().UTC()
		gone := &record{State: Absent, LoadedBy: r.LoadedBy, LoadedAt: r.LoadedAt, RemovedBy: by, RemovedAt: &now, Host: r.Host, Assets: r.Assets, Found: r.Found, Terms: r.Terms, Teams: r.Teams, Names: r.Names, MRNs: r.MRNs, Runs: r.Runs, Pipeline: r.Pipeline, Gone: r.Gone}
		if err := s.write(ctx, gone); err != nil {
			return err
		}
		log.Info().Msg("Removed the sample company")
		go s.sweepLate(gone)
		return nil
	})
}

// sweepLate sweeps again for what was still on its way when the sample went, and then forgets all but who loaded and who removed it. A Marmot that is stopped before that does it at its next start.
func (s *Sample) sweepLate(gone *record) {
	for i, wait := range late {
		time.Sleep(wait)
		s.sweepAgain(gone, i == len(late)-1)
	}
}

func (s *Sample) sweepAgain(gone *record, last bool) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err := s.alone(ctx, func(pgx.Tx) error {
		now, err := s.read(ctx)
		if err != nil || now.State != Absent || now.MRNs == nil || !now.RemovedAt.Equal(*gone.RemovedAt) {
			return err
		}
		if err := s.sweep(ctx, gone); err != nil || !last {
			return err
		}
		return s.write(ctx, &record{State: Absent, Failed: now.Failed, LoadedBy: now.LoadedBy, LoadedAt: now.LoadedAt, RemovedBy: now.RemovedBy, RemovedAt: now.RemovedAt})
	})
	if err != nil && !errors.Is(err, ErrBusy) {
		log.Warn().Err(err).Msg("Could not look for late traces of the sample")
	}
}

// ties lists what people made that leans on the sample.
func (s *Sample) ties(ctx context.Context, r *record) ([]Tie, error) {
	// A pipeline that was pointed at a server of one's own goes on working, and so does what asks it.
	var names []string
	if err := s.DB.QueryRow(ctx, "SELECT coalesce(array_agg(n), '{}') FROM (SELECT $1::text AS n WHERE NOT EXISTS (SELECT 1 FROM ingestion_schedules WHERE name = $1::text AND config ->> 'host' IS DISTINCT FROM $3) UNION SELECT name FROM ingestion_schedules WHERE id::text = $2 AND config ->> 'host' = $3) names", Source, r.Pipeline, r.Host).Scan(&names); err != nil {
		return nil, err
	}
	assets := r.Assets
	if len(names) > 0 {
		found, _, err := s.found(ctx, r)
		if err != nil {
			return nil, err
		}
		assets = slices.Concat(assets, found)
	}
	rows, err := s.DB.Query(ctx, `
		WITH ours AS (SELECT id, mrn, coalesce(name, mrn) AS name, user_description FROM assets WHERE id::text = ANY($1))
		SELECT kind, name, stays FROM (
			SELECT 'asset' AS kind, coalesce(a.name, a.mrn) AS name, true AS stays FROM assets a WHERE NOT a.is_stub AND a.id NOT IN (SELECT id FROM ours) AND (
				EXISTS (SELECT 1 FROM lineage_edges e WHERE (e.source_mrn = a.mrn AND e.target_mrn IN (SELECT mrn FROM ours)) OR (e.target_mrn = a.mrn AND e.source_mrn IN (SELECT mrn FROM ours)))
				OR EXISTS (SELECT 1 FROM asset_terms x WHERE x.asset_id = a.id AND x.glossary_term_id::text = ANY($2))
				OR EXISTS (SELECT 1 FROM asset_field_terms x WHERE x.asset_id = a.id AND x.glossary_term_id::text = ANY($2))
				OR EXISTS (SELECT 1 FROM asset_owners x WHERE x.asset_id = a.id AND x.team_id::text = ANY($3))
				OR EXISTS (SELECT 1 FROM knowledge_links x WHERE x.entry_id = a.id AND x.target_id IN (SELECT id FROM ours)))
			UNION SELECT 'asset', o.name, false FROM ours o WHERE o.user_description IS NOT NULL
				OR EXISTS (SELECT 1 FROM asset_contributions x WHERE x.asset_id = o.id AND right(x.writer, length($4::text) + 10) <> '#schedule:' || $4::text AND x.last_seen_at > $6)
				OR EXISTS (SELECT 1 FROM asset_field_annotations x WHERE x.asset_id = o.id AND x.updated_at > $6)
				OR EXISTS (SELECT 1 FROM knowledge_entries x WHERE x.asset_id = o.id AND x.updated_at > $6)
				OR EXISTS (SELECT 1 FROM documentation x WHERE x.mrn = o.mrn AND x.updated_at > $6)
				OR EXISTS (SELECT 1 FROM mrn_aliases x WHERE x.kind = 'asset' AND x.entity_id = o.id AND x.reason = 'merged')
			UNION SELECT 'term', g.name, true FROM glossary_terms g WHERE g.deleted_at IS NULL AND g.id::text <> ALL($2) AND (g.parent_term_id::text = ANY($2) OR EXISTS (SELECT 1 FROM glossary_term_owners x WHERE x.glossary_term_id = g.id AND x.team_id::text = ANY($3))
				OR EXISTS (SELECT 1 FROM glossary_term_relations x WHERE (x.term_id = g.id AND x.related_term_id::text = ANY($2)) OR (x.related_term_id = g.id AND x.term_id::text = ANY($2)))
				OR EXISTS (SELECT 1 FROM asset_terms x WHERE x.glossary_term_id = g.id AND x.asset_id IN (SELECT id FROM ours)) OR EXISTS (SELECT 1 FROM asset_field_terms x WHERE x.glossary_term_id = g.id AND x.asset_id IN (SELECT id FROM ours)))
			UNION SELECT 'term', g.name, false FROM glossary_terms g WHERE g.deleted_at IS NULL AND g.id::text = ANY($2) AND g.updated_at > $6
			UNION SELECT 'pipeline', p.name, true FROM ingestion_schedules p WHERE p.id::text <> $4 AND p.owner_team_id::text = ANY($3)
			UNION SELECT 'data_product', d.name, true FROM data_products d WHERE EXISTS (SELECT 1 FROM data_product_memberships x WHERE x.data_product_id = d.id AND x.asset_id IN (SELECT id FROM ours)) OR EXISTS (SELECT 1 FROM data_product_owners x WHERE x.data_product_id = d.id AND x.team_id::text = ANY($3))
			UNION SELECT 'asset_rule', a.name, true FROM asset_rules a WHERE EXISTS (SELECT 1 FROM asset_rule_terms x WHERE x.asset_rule_id = a.id AND x.glossary_term_id::text = ANY($2))
			UNION SELECT 'saved_query', q.name, true FROM saved_queries q WHERE q.source_name = ANY($7)
			UNION SELECT 'agent', t.name, true FROM tasks t WHERE t.sources && $7
			UNION SELECT 'note', n.title, false FROM doc_pages n WHERE n.updated_at > $6 AND n.entity_type = 'asset' AND n.entity_id IN (SELECT mrn FROM ours)
			UNION SELECT 'team', t.name, false FROM teams t WHERE t.id::text = ANY($3) AND t.updated_at > $6 AND NOT EXISTS (SELECT 1 FROM team_webhooks WHERE team_id = t.id) AND NOT EXISTS (SELECT 1 FROM chat_destinations WHERE team_id = t.id) AND NOT EXISTS (SELECT 1 FROM sso_team_mappings WHERE team_id = t.id)
			UNION SELECT 'team', t.name, true FROM teams t WHERE t.id::text = ANY($3) AND (EXISTS (SELECT 1 FROM team_webhooks WHERE team_id = t.id) OR EXISTS (SELECT 1 FROM chat_destinations WHERE team_id = t.id) OR EXISTS (SELECT 1 FROM sso_team_mappings WHERE team_id = t.id))
		) ties ORDER BY stays, kind, name LIMIT $5`, assets, r.Terms, r.Teams, r.Pipeline, maxTies, r.Finished, names)
	if err != nil {
		return nil, fmt.Errorf("listing what leans on the sample: %w", err)
	}
	ties, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Tie])
	if ties == nil {
		ties = []Tie{}
	}
	return ties, err
}
