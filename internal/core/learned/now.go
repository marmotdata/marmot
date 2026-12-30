package learned

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/assetlinks"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/land"
	"github.com/marmotdata/marmot/internal/core/sight"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/safetext"
)

// underWay is what goes on at a moment, whoever may be told of it.
type underWay struct {
	// runs are the pipelines that read their source or are written down.
	runs []Doing
	// counted are the sources whose tables any server counts.
	counted          []string
	linking, placing bool
}

// latest keeps what was last seen under way for a second, however many ask.
type latest struct {
	mu   sync.Mutex
	at   time.Time
	seen *underWay
}

const seenFor = time.Second

// going are the runs whose server gave a sign of them lately. Each does once a minute, so one that was cut off is told for a little longer at most.
const going = `
	SELECT COALESCE(s.name, r.pipeline_name, ''), r.writing_at IS NOT NULL FROM ingestion_job_runs r LEFT JOIN ingestion_schedules s ON s.id = r.schedule_id
	WHERE r.status = 'running' AND r.extracting_at IS NOT NULL AND r.updated_at > NOW() - interval '150 seconds' ORDER BY r.started_at, r.id LIMIT 50`

func (s *Service) underWay(ctx context.Context) (*underWay, error) {
	s.now.mu.Lock()
	defer s.now.mu.Unlock()
	if s.now.seen != nil && time.Since(s.now.at) < seenFor {
		return s.now.seen, nil
	}
	u := &underWay{}
	rows, err := s.db.Query(ctx, going)
	if err != nil {
		return nil, fmt.Errorf("reading which pipelines run: %w", err)
	}
	var name string
	var writing bool
	if _, err := pgx.ForEachRow(rows, []any{&name, &writing}, func() error {
		d := Doing{Doing: Reading, Of: safetext.Truncate(safetext.Line(name), maxName)}
		if writing {
			d.Doing = Writing
		}
		if d.Of != "" {
			u.runs = append(u.runs, d)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading which pipelines run: %w", err)
	}
	var sources []string
	var held []int64
	if err := s.db.QueryRow(ctx, `SELECT `+assetlinks.Linking+`, `+land.Placing+`,
		(SELECT COALESCE(array_agg(name ORDER BY name), '{}') FROM ingestion_schedules WHERE plugin_id = ANY($1) AND queryable),
		(SELECT COALESCE(array_agg((classid::bigint << 32) | objid::bigint), '{}') FROM pg_locks WHERE locktype = 'advisory' AND granted AND objsubid = 1 AND database = (SELECT oid FROM pg_database WHERE datname = current_database()))`,
		dataquery.CheckedPlugins()).Scan(&u.linking, &u.placing, &sources, &held); err != nil {
		return nil, fmt.Errorf("reading what is under way: %w", err)
	}
	if len(held) > 0 {
		for _, source := range sources {
			if slices.Contains(held, tablefacts.CountingLock(source)) {
				u.counted = append(u.counted, source)
			}
		}
	}
	s.now.seen, s.now.at = u, time.Now()
	return u, nil
}

// doing is what viewer may be told goes on. A pipeline is named to who may view pipelines, and a table to who may view it.
func (s *Service) doing(ctx context.Context, viewer auth.Principal) ([]Doing, error) {
	u, err := s.underWay(ctx)
	if err != nil {
		return nil, err
	}
	out := []Doing{}
	pipelines, err := sight.May(ctx, s.roles, viewer, "ingestion", "view")
	if err != nil {
		return nil, err
	}
	if pipelines {
		out = append(out, u.runs...)
	}
	var here *tablefacts.Doing
	if s.counter != nil {
		here = s.counter.Doing()
	}
	named := false
	if here != nil && len(here.Tables) > 0 && !sight.IsVisitor(viewer) {
		d, err := s.tables(ctx, viewer, here)
		if err != nil {
			return nil, err
		}
		if named = d != nil; named {
			out = append(out, *d)
		}
	}
	if pipelines {
		for _, source := range u.counted {
			if !named || here.Source != source {
				out = append(out, Doing{Doing: Counting, Of: safetext.Truncate(safetext.Line(source), maxName)})
			}
		}
	}
	if len(out) > maxNow {
		out = out[:maxNow]
	}
	all, err := s.sight.SeesEverything(ctx, viewer)
	if err != nil {
		return nil, fmt.Errorf("asking what may be seen: %w", err)
	}
	// Somebody who sees a part isn't told that something they don't see came
	if all && u.linking {
		out = append(out, Doing{Doing: Linking})
	}
	if all && u.placing {
		out = append(out, Doing{Doing: Placing})
	}
	return out, nil
}

// tables names the tables that are being counted, or nothing where viewer may not view all of them.
func (s *Service) tables(ctx context.Context, viewer auth.Principal, here *tablefacts.Doing) (*Doing, error) {
	seen, err := s.sight.Sees(ctx, viewer, here.Tables)
	if err != nil {
		return nil, fmt.Errorf("asking which tables may be seen: %w", err)
	}
	if slices.ContainsFunc(here.Tables, func(id string) bool { return !seen[id] }) {
		return nil, nil
	}
	names, err := s.names(ctx, here.Tables)
	if err != nil || len(names) == 0 {
		return nil, err
	}
	id := here.Tables[0]
	d := &Doing{Doing: Counting, ID: id, Of: names[id].name, MRN: names[id].mrn}
	if here.Joining && len(here.Tables) == 2 {
		with := here.Tables[1]
		d.Doing, d.WithID, d.With, d.WithMRN = Joining, with, names[with].name, names[with].mrn
	}
	return d, nil
}
