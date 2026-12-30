package lineage

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Said is a declared link between two assets as it is stored: what it says and who says it.
type Said struct {
	ID, Type, DeclaredBy, SentBy string
	// Gone is for whoever settles the links to set, on one that nobody says any more.
	Gone bool
}

// SettleLinks has decide say of each declared link between two assets whose it is now, or that it is gone, and stores that. Nobody else declares a link between the two meanwhile. decide reads with the transaction it is given and changes the links in place. It returns those that went.
func (s *service) SettleLinks(ctx context.Context, source, target string, decide func(pgx.Tx, []Said) error) ([]Said, error) {
	resolved, err := s.resolve(ctx, source, target)
	if err != nil {
		return nil, err
	}
	gone, err := s.repo.SettleLinks(ctx, resolved[0], resolved[1], decide)
	if err != nil {
		return nil, err
	}
	for range gone {
		s.tellDeleted(ctx, resolved[0], resolved[1])
	}
	return gone, nil
}

func (r *PostgresRepository) SettleLinks(ctx context.Context, source, target string, decide func(pgx.Tx, []Said) error) ([]Said, error) {
	var gone []Said
	err := pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		gone = nil
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1 || chr(10) || $2, 0))`, source, target); err != nil {
			return fmt.Errorf("locking edges: %w", err)
		}
		rows, err := tx.Query(ctx, `SELECT id::text, COALESCE(type, ''), COALESCE(declared_by, ''), COALESCE(sent_by, ''), false FROM lineage_edges WHERE source_mrn = $1 AND target_mrn = $2 AND origin = 'declared' ORDER BY id FOR UPDATE`, source, target)
		if err != nil {
			return fmt.Errorf("reading edges: %w", err)
		}
		links, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Said])
		if err != nil {
			return fmt.Errorf("reading edges: %w", err)
		}
		if len(links) == 0 {
			return nil
		}
		was := append([]Said(nil), links...)
		if err := decide(tx, links); err != nil {
			return err
		}
		b, ids := &pgx.Batch{}, []string(nil)
		for i, l := range links {
			switch {
			case l.Gone:
				gone = append(gone, was[i])
				ids = append(ids, l.ID)
			case l != was[i]:
				b.Queue(`UPDATE lineage_edges SET declared_by = NULLIF($2, ''), sent_by = NULLIF($3, '') WHERE id = $1`, l.ID, l.DeclaredBy, l.SentBy)
			}
		}
		if len(ids) > 0 {
			rows, err := tx.Query(ctx, `DELETE FROM lineage_edges WHERE id = ANY($1::uuid[]) RETURNING event_id::text`, ids)
			if err != nil {
				return fmt.Errorf("deleting edges: %w", err)
			}
			events, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return fmt.Errorf("deleting edges: %w", err)
			}
			b.Queue(`DELETE FROM lineage_events v WHERE event_id = ANY($1::uuid[]) AND NOT EXISTS (SELECT 1 FROM lineage_edges e WHERE e.event_id = v.event_id)`, events)
		}
		if err := tx.SendBatch(ctx, b).Close(); err != nil {
			return fmt.Errorf("settling edges: %w", err)
		}
		return nil
	})
	return gone, err
}

// LinksLeft finds the links between assets that somebody just sent links between, which bear the same name as the sent ones and say something else. An earlier release put the last sender's name on whatever link there was.
func (r *PostgresRepository) LinksLeft(ctx context.Context, sent []Declared, declaredBy string) ([]Declared, error) {
	sources, targets, types := make([]string, len(sent)), make([]string, len(sent)), make([]string, len(sent))
	for i, l := range sent {
		sources[i], targets[i], types[i] = l.Source, l.Target, Relation(l.Type)
	}
	rows, err := r.db.Query(ctx, `
		WITH sent AS (SELECT s, t, `+relationSQL("type")+` AS relation FROM unnest($1::text[], $2::text[], $3::text[]) AS u(s, t, type))
		SELECT e.source_mrn, e.target_mrn, e.type FROM (SELECT DISTINCT s, t FROM sent) p JOIN lineage_edges e ON e.source_mrn = p.s AND e.target_mrn = p.t
		WHERE e.origin = 'declared' AND e.declared_by = $4 AND NOT EXISTS (SELECT 1 FROM sent x WHERE x.s = p.s AND x.t = p.t AND x.relation = `+relationSQL("e.type")+`)`,
		sources, targets, types, declaredBy)
	if err != nil {
		return nil, fmt.Errorf("looking for links left behind: %w", err)
	}
	left, err := pgx.CollectRows(rows, asDeclared)
	if err != nil {
		return nil, fmt.Errorf("looking for links left behind: %w", err)
	}
	return left, nil
}

func (s *service) LinksLeft(ctx context.Context, sent []Declared, declaredBy string) ([]Declared, error) {
	return s.repo.LinksLeft(ctx, sent, declaredBy)
}

// LinksSentBy reads the whole table, as only the first run of a pipeline under a name asks.
func (r *PostgresRepository) LinksSentBy(ctx context.Context, sender string) ([]Declared, error) {
	rows, err := r.db.Query(ctx, `SELECT source_mrn, target_mrn, type FROM lineage_edges WHERE origin = 'declared' AND sent_by = $1`, sender)
	if err != nil {
		return nil, fmt.Errorf("looking for the links of a sender: %w", err)
	}
	links, err := pgx.CollectRows(rows, asDeclared)
	if err != nil {
		return nil, fmt.Errorf("looking for the links of a sender: %w", err)
	}
	return links, nil
}

func (s *service) LinksSentBy(ctx context.Context, sender string) ([]Declared, error) {
	return s.repo.LinksSentBy(ctx, sender)
}

func asDeclared(row pgx.CollectableRow) (d Declared, err error) {
	var kind *string
	if err = row.Scan(&d.Source, &d.Target, &kind); kind != nil {
		d.Type = *kind
	}
	return d, err
}
