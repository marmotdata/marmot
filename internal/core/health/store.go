package health

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/core/auth"
)

// Store keeps the statements and who reads which source when.
type Store struct {
	db     *pgxpool.Pool
	access Access
	// watching is whether anything here reads sources. Otherwise what an earlier server left says nothing.
	watching bool
	now      func() time.Time
}

// NewStore returns the store. watching is whether this server reads sources at all.
func NewStore(db *pgxpool.Pool, access Access, watching bool) *Store {
	return &Store{db: db, access: access, watching: watching, now: time.Now}
}

// WithClock has the store tell the time by now, for tests that move it.
func (s *Store) WithClock(now func() time.Time) *Store {
	s.now = now
	return s
}

// Watch notes that a source is read from now on, and says whether it is due and how many reads have failed in a row.
func (s *Store) Watch(ctx context.Context, source, provider string, now time.Time) (due bool, failures int, err error) {
	if _, err := s.db.Exec(ctx, `
		INSERT INTO health_reads (source, provider, next_read_at) VALUES ($1, $2, $3) ON CONFLICT (source) DO NOTHING`, source, provider, now); err != nil {
		return false, 0, fmt.Errorf("noting a source to read: %w", err)
	}
	var next time.Time
	if err := s.db.QueryRow(ctx, `SELECT next_read_at, failures FROM health_reads WHERE source = $1`, source).Scan(&next, &failures); err != nil {
		return false, 0, fmt.Errorf("reading when a source is due: %w", err)
	}
	return !next.After(now), failures, nil
}

// Held are the fingerprints of what a source says that isn't over.
func (s *Store) Held(ctx context.Context, source string) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT fingerprint FROM health_statements WHERE source = $1 AND ended_at IS NULL`, source)
	if err != nil {
		return nil, fmt.Errorf("reading what a source said: %w", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("reading what a source said: %w", err)
	}
	return held, nil
}

// Failed notes a read that didn't work. What the source said before stays as it was read, and so grows too old to be told as now.
func (s *Store) Failed(ctx context.Context, source string, next time.Time) error {
	if _, err := s.db.Exec(ctx, `UPDATE health_reads SET failures = failures + 1, next_read_at = $2 WHERE source = $1`, source, next); err != nil {
		return fmt.Errorf("noting a failed read: %w", err)
	}
	return nil
}

// KeepOnly forgets every source that isn't read any more, with what it said, and what any source said too long ago.
func (s *Store) KeepOnly(ctx context.Context, sources []string) error {
	if _, err := s.db.Exec(ctx, `DELETE FROM health_reads WHERE NOT (source = ANY($1))`, sources); err != nil {
		return fmt.Errorf("forgetting sources that are not read: %w", err)
	}
	if _, err := s.db.Exec(ctx, `DELETE FROM health_statements WHERE read_at < $1`, s.now().Add(-keepFor)); err != nil {
		return fmt.Errorf("forgetting what was said long ago: %w", err)
	}
	return nil
}

// Record keeps what a read brought: what is new, what still holds and, unless the read was cut short or is unsure, what is over. A read that began before one that is recorded already changes nothing.
func (s *Store) Record(ctx context.Context, r Read) error {
	watched, err := s.watched(ctx, r.ScheduleID, r.Alerts)
	if err != nil {
		return fmt.Errorf("recording what a source says is wrong: %w", err)
	}
	notRead := []string{}
	if slices.Contains(r.NotRead, Nodes) {
		notRead = append(notRead, Nodes)
	}
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var changed bool
		err := tx.QueryRow(ctx, `
			UPDATE health_reads h SET read_at = $2, next_read_at = $3, complete = $4, not_read = $5, failures = 0, settings = $6
			FROM (SELECT source, settings FROM health_reads WHERE source = $1 FOR UPDATE) was
			WHERE h.source = was.source AND (h.read_at IS NULL OR h.read_at < $2) RETURNING was.settings IS DISTINCT FROM $6`,
			r.Source, r.At, r.Next, r.Complete, notRead, r.Settings).Scan(&changed)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		said := r.said()
		about, err := match(ctx, tx, r.ScheduleID, said, watched)
		if err != nil {
			return err
		}
		held := make([]string, 0, len(said))
		b := &pgx.Batch{}
		for i, w := range said {
			held = append(held, w.fingerprint)
			since, own := sinceOf(w.since, r.At)
			b.Queue(`
				INSERT INTO health_statements AS was (source, fingerprint, asset_id, way, code, name, quote, since, since_known, read_at)
				VALUES ($1, $2, NULLIF($3, ''), $4, $5, $6, $7, $8, $10, $9)
				ON CONFLICT (source, fingerprint) WHERE ended_at IS NULL DO UPDATE SET asset_id = EXCLUDED.asset_id, name = EXCLUDED.name, quote = EXCLUDED.quote,
					read_at = EXCLUDED.read_at, since = CASE WHEN $10 THEN EXCLUDED.since ELSE was.since END, since_known = was.since_known OR $10`,
				r.Source, w.fingerprint, about[i], WayWatched, w.code, words(w.name), words(w.quote), since, r.At, own)
		}
		if len(r.Still) > 0 {
			held = append(held, r.Still...)
			b.Queue(`UPDATE health_statements SET read_at = $2 WHERE source = $1 AND ended_at IS NULL AND fingerprint = ANY($3)`, r.Source, r.At, r.Still)
		}
		switch {
		case changed:
			// Other namespaces, or another cluster, may be read now, so what is missing isn't over: nobody reads it any more, as when a source is switched off
			b.Queue(`DELETE FROM health_statements WHERE source = $1 AND ended_at IS NULL AND NOT (fingerprint = ANY($2))`, r.Source, held)
		case r.Complete && !r.Unsure:
			// What is said of nodes stays as it was read where they can't be read any more, and so grows too old to be told as now
			b.Queue(`UPDATE health_statements SET ended_at = $2, read_at = $2 WHERE source = $1 AND ended_at IS NULL AND NOT (fingerprint = ANY($3)) AND NOT ($4 AND code = $5)`,
				r.Source, r.At, held, len(notRead) > 0, CodeNodeUnhealthy)
		}
		// Those that a read cut short didn't have count too, as a source that is never read in full ends none
		b.Queue(`DELETE FROM health_statements WHERE id IN (
			SELECT id FROM health_statements WHERE source = $1 AND (ended_at IS NOT NULL OR read_at < $2) ORDER BY read_at DESC, id OFFSET $3)`, r.Source, r.At, keepPerSource)
		return tx.SendBatch(ctx, b).Close()
	})
	if err != nil {
		return fmt.Errorf("recording what a source says is wrong: %w", err)
	}
	return nil
}

// Report tells a viewer what is known to be wrong, of one asset or of all they see.
func (s *Store) Report(ctx context.Context, viewer auth.Principal, ask Ask) (*Report, error) {
	all, err := s.access.Sight.SeesEverything(ctx, viewer)
	if err != nil {
		return nil, err
	}
	if ask.AssetID != "" {
		if err := s.mayAsk(ctx, viewer, ask.AssetID); err != nil {
			return nil, err
		}
	}
	out := &Report{State: StateNotRead, Statements: []Statement{}, Limit: ask.Limit, Offset: ask.Offset}
	names, err := s.access.mayViewPipelines(ctx, viewer)
	if err != nil {
		return nil, err
	}
	sources, err := s.sources(ctx)
	if err != nil {
		return nil, err
	}
	usable, never := []string{}, false
	for _, src := range sources {
		if src.State != StateNotRead {
			never = never || src.ReadAt == nil
			if out.ReadAt == nil || src.ReadAt != nil && src.ReadAt.Before(*out.ReadAt) {
				out.ReadAt = src.ReadAt
			}
		}
		switch {
		case src.State == StateNotRead:
		case src.State == StateNotKnown:
			out.State = StateNotKnown
		case out.State == StateNotRead:
			out.State = StateNothingReported
		}
		if ok, err := s.access.mayUse(ctx, viewer, src.Source); err != nil {
			return nil, err
		} else if ok {
			usable = append(usable, src.Source)
		}
	}
	if never {
		out.ReadAt = nil
	}
	if names {
		out.Sources = sources
	}
	if !s.watching {
		return out, nil
	}
	seen, err := s.seen(ctx, viewer, ask)
	if err != nil {
		return nil, err
	}
	// What is about nothing in the catalog may be about something the viewer can't see, so it is only for those who see everything
	unmatched := []string{}
	if all && ask.AssetID == "" {
		unmatched = usable
	}
	const (
		// What Grafana names an alert of a rule that had no data or failed: nobody knows then what the rule would say
		fresh = `h.read_at >= $4 AND NOT (r.provider = 'grafana' AND h.name IN ('DatasourceNoData', 'DatasourceError'))`
		told  = `FROM health_statements h JOIN health_reads r ON r.source = h.source
		WHERE (h.asset_id = ANY($1) OR h.asset_id IS NULL AND h.source = ANY($2)) AND (h.ended_at IS NULL OR $3)`
	)
	var wrong, unsure int
	oldest := s.now().Add(-freshFor)
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*), COUNT(*) FILTER (WHERE h.ended_at IS NULL AND `+fresh+`), COUNT(*) FILTER (WHERE h.ended_at IS NULL AND NOT (`+fresh+`)) `+told,
		seen, unmatched, ask.Ended, oldest).Scan(&out.Total, &wrong, &unsure); err != nil {
		return nil, fmt.Errorf("counting what is wrong: %w", err)
	}
	switch {
	case wrong > 0:
		out.State = StateWrong
	case unsure > 0:
		out.State = StateNotKnown
	}
	rows, err := s.db.Query(ctx, `
		SELECT h.id::text, COALESCE(h.asset_id, ''), CASE WHEN h.ended_at IS NOT NULL THEN '`+StateEnded+`' WHEN `+fresh+` THEN '`+StateWrong+`' ELSE '`+StateNotKnown+`' END,
			h.code, h.way, r.provider, CASE WHEN $5 THEN h.source ELSE '' END,
			CASE WHEN h.source = ANY($6) THEN h.name ELSE '' END, CASE WHEN h.source = ANY($6) THEN h.quote ELSE '' END, h.since, h.since_known, h.read_at, h.ended_at `+told+`
		ORDER BY h.ended_at IS NOT NULL, NOT (`+fresh+`), h.since DESC, h.id LIMIT $7 OFFSET $8`, seen, unmatched, ask.Ended, oldest, names, usable, ask.Limit, ask.Offset)
	if err != nil {
		return nil, fmt.Errorf("reading what is wrong: %w", err)
	}
	statements, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (st Statement, err error) {
		return st, row.Scan(&st.ID, &st.AssetID, &st.State, &st.Code, &st.Way, &st.Provider, &st.Source, &st.Name, &st.Quote, &st.Since, &st.SinceKnown, &st.ReadAt, &st.EndedAt)
	})
	if err != nil {
		return nil, fmt.Errorf("reading what is wrong: %w", err)
	}
	out.Statements = append(out.Statements, statements...)
	return out, nil
}

// mayAsk is ErrNotFound for an asset the viewer may not see as for one that isn't there.
func (s *Store) mayAsk(ctx context.Context, viewer auth.Principal, id string) error {
	seen, err := s.access.Sight.Sees(ctx, viewer, []string{id})
	if err != nil {
		return err
	}
	var there bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM assets WHERE id = $1)`, id).Scan(&there); err != nil {
		return fmt.Errorf("looking for an asset: %w", err)
	}
	if !there || !seen[id] {
		return ErrNotFound
	}
	return nil
}

// seen are the assets with a statement that the viewer may be told of.
func (s *Store) seen(ctx context.Context, viewer auth.Principal, ask Ask) ([]string, error) {
	if ask.AssetID != "" {
		return []string{ask.AssetID}, nil
	}
	rows, err := s.db.Query(ctx, `SELECT DISTINCT asset_id FROM health_statements WHERE asset_id IS NOT NULL AND (ended_at IS NULL OR $1)`, ask.Ended)
	if err != nil {
		return nil, fmt.Errorf("reading what statements are about: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("reading what statements are about: %w", err)
	}
	may, err := s.access.Sight.Sees(ctx, viewer, ids)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if may[id] {
			out = append(out, id)
		}
	}
	return out, nil
}

// sources are the connected sources that could say what is wrong, read or not.
func (s *Store) sources(ctx context.Context) ([]Source, error) {
	rows, err := s.db.Query(ctx, `
		SELECT i.name, i.plugin_id, r.source IS NOT NULL, COALESCE(r.complete, FALSE), r.read_at, COALESCE(r.not_read, '{}')
		FROM ingestion_schedules i LEFT JOIN health_reads r ON r.source = i.name WHERE i.plugin_id IN ('grafana', 'kubernetes') ORDER BY i.name`)
	if err != nil {
		return nil, fmt.Errorf("reading which sources are read: %w", err)
	}
	now := s.now()
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Source, error) {
		var (
			src            Source
			read, complete bool
		)
		if err := row.Scan(&src.Source, &src.Provider, &read, &complete, &src.ReadAt, &src.NotRead); err != nil {
			return src, err
		}
		switch {
		case !read || !s.watching:
			src.State, src.ReadAt, src.NotRead = StateNotRead, nil, nil
		case src.ReadAt == nil || !complete || now.Sub(*src.ReadAt) > freshFor:
			src.State = StateNotKnown
		default:
			src.State = StateRead
		}
		return src, nil
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("reading which sources are read: %w", err)
	}
	return out, nil
}
