package sample

import (
	"context"
	"errors"
	"fmt"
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
	Kind string `json:"kind" enums:"asset,term,pipeline,data_product,note,team"`
	Name string `json:"name"`
	// Stays is false for a note written on one of the sample's own things, which goes with it. What stays only loses its link to the sample.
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
		r.State, r.RemovedBy = Removing, by
		if err := s.write(ctx, r); err != nil {
			return err
		}
		if err := s.undo(ctx, r); err != nil {
			// It can be asked for again, and shows as what it still is.
			r.State = Loaded
			keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			return errors.Join(err, s.write(keep, r))
		}
		now := time.Now().UTC()
		if err := s.write(ctx, &record{State: Absent, LoadedBy: r.LoadedBy, LoadedAt: r.LoadedAt, RemovedBy: by, RemovedAt: &now}); err != nil {
			return err
		}
		log.Info().Msg("Removed the sample company")
		go s.sweepLate(r)
		return nil
	})
}

// sweepLate sweeps again for what was still on its way when the sample went.
func (s *Sample) sweepLate(gone *record) {
	for _, wait := range late {
		time.Sleep(wait)
		s.sweepAgain(gone)
	}
}

func (s *Sample) sweepAgain(gone *record) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err := s.alone(ctx, func(pgx.Tx) error {
		now, err := s.read(ctx)
		if err != nil || now.State != Absent {
			return err
		}
		return s.sweep(ctx, gone)
	})
	if err != nil && !errors.Is(err, ErrBusy) {
		log.Warn().Err(err).Msg("Could not look for late traces of the sample")
	}
}

// ties lists what people made that leans on the sample.
func (s *Sample) ties(ctx context.Context, r *record) ([]Tie, error) {
	rows, err := s.DB.Query(ctx, `
		WITH ours AS (SELECT id, mrn FROM assets WHERE id::text = ANY($1))
		SELECT kind, name, stays FROM (
			SELECT 'asset' AS kind, coalesce(a.name, a.mrn) AS name, true AS stays FROM assets a WHERE NOT a.is_stub AND a.id NOT IN (SELECT id FROM ours) AND (
				EXISTS (SELECT 1 FROM lineage_edges e WHERE (e.source_mrn = a.mrn AND e.target_mrn IN (SELECT mrn FROM ours)) OR (e.target_mrn = a.mrn AND e.source_mrn IN (SELECT mrn FROM ours)))
				OR EXISTS (SELECT 1 FROM asset_terms x WHERE x.asset_id = a.id AND x.glossary_term_id::text = ANY($2))
				OR EXISTS (SELECT 1 FROM asset_owners x WHERE x.asset_id = a.id AND x.team_id::text = ANY($3))
				OR EXISTS (SELECT 1 FROM knowledge_links x WHERE x.entry_id = a.id AND x.target_id IN (SELECT id FROM ours)))
			UNION SELECT 'term', g.name, true FROM glossary_terms g WHERE g.deleted_at IS NULL AND g.id::text <> ALL($2) AND (g.parent_term_id::text = ANY($2) OR EXISTS (SELECT 1 FROM glossary_term_owners x WHERE x.glossary_term_id = g.id AND x.team_id::text = ANY($3)))
			UNION SELECT 'pipeline', p.name, true FROM ingestion_schedules p WHERE p.id::text <> $4 AND p.owner_team_id::text = ANY($3)
			UNION SELECT 'data_product', d.name, true FROM data_products d WHERE EXISTS (SELECT 1 FROM data_product_memberships x WHERE x.data_product_id = d.id AND x.asset_id IN (SELECT id FROM ours)) OR EXISTS (SELECT 1 FROM data_product_owners x WHERE x.data_product_id = d.id AND x.team_id::text = ANY($3))
			UNION SELECT 'note', n.title, false FROM doc_pages n WHERE n.created_by IS NOT NULL AND n.entity_type = 'asset' AND n.entity_id IN (SELECT mrn FROM ours)
			UNION SELECT 'team', t.name, true FROM teams t WHERE t.id::text = ANY($3) AND (EXISTS (SELECT 1 FROM team_webhooks WHERE team_id = t.id) OR EXISTS (SELECT 1 FROM chat_destinations WHERE team_id = t.id) OR EXISTS (SELECT 1 FROM sso_team_mappings WHERE team_id = t.id))
		) ties ORDER BY stays, kind, name LIMIT $5`, r.Assets, r.Terms, r.Teams, r.Pipeline, maxTies)
	if err != nil {
		return nil, fmt.Errorf("listing what leans on the sample: %w", err)
	}
	ties, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Tie])
	if ties == nil {
		ties = []Tie{}
	}
	return ties, err
}
