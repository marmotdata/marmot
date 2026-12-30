package runs

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"

	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
)

const stops, destroyed = "stops", "destroyed"

// did is one thing a sender does: send a link of a type, stop sending any or be destroyed, on this release or on v0.16.3 beside it.
type did struct {
	who, what string
	old       bool
}

func (d did) String() string {
	if d.old {
		return fmt.Sprintf("%s %q on v0.16.3", d.who, d.what)
	}
	return fmt.Sprintf("%s %q", d.who, d.what)
}

// pairOf is two senders and two assets of one order of things, in a database that many share.
type pairOf struct {
	e              *docsTestEnv
	n              string
	assets         []CreateAssetInput
	source, target string
}

var linkOwners = map[string]string{"one": "user:one", "two": "schedule:22222222-2222-2222-2222-222222222222"}

func (p *pairOf) do(ctx context.Context, d did) error {
	pipeline, owner := d.who+p.n, linkOwners[d.who]
	switch {
	case d.old:
		return p.asBefore(ctx, pipeline, owner, d.what)
	case d.what == destroyed:
		_, err := p.e.service.DestroyPipeline(ctx, pipeline)
		return err
	}
	var links []LineageInput
	if d.what != stops {
		links = []LineageInput{{Source: p.source, Target: p.target, Type: d.what}}
	}
	run, err := p.e.service.StartRunAs(ctx, pipeline, "postgresql", "tester", owner, plugin.RawPluginConfig{})
	if err != nil {
		return err
	}
	if _, err := p.e.service.ProcessEntities(ReadInFull(ctx), run.RunID, p.assets, links, nil, nil, nil, pipeline, "postgresql"); err != nil {
		return err
	}
	return p.e.service.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, "")
}

// asBefore does what v0.16.3 does with the tables: one link for two assets, of the type of who sent it first and with the name of who sent it last.
func (p *pairOf) asBefore(ctx context.Context, pipeline, owner, what string) error {
	return pgx.BeginFunc(ctx, p.e.pool, func(tx pgx.Tx) error {
		ends := " -> "
		ends = p.source + ends + p.target
		var last string
		err := tx.QueryRow(ctx, `SELECT c.entity_mrn FROM run_checkpoints c WHERE c.entity_type = 'lineage' AND c.operation <> 'deleted' AND c.run_id = (
			SELECT r.id FROM runs r WHERE r.pipeline_name = $1 AND r.status = 'completed' AND EXISTS (SELECT 1 FROM run_checkpoints k WHERE k.run_id = r.id) ORDER BY completed_at DESC LIMIT 1)`, pipeline).Scan(&last)
		if err != nil && err != pgx.ErrNoRows {
			return err
		}
		lastType := strings.TrimSuffix(strings.TrimPrefix(last, "lineage:"), ":"+ends)
		if what == destroyed {
			if last != "" {
				if _, err := tx.Exec(ctx, `DELETE FROM lineage_edges WHERE source_mrn = $1 AND target_mrn = $2 AND origin = 'declared' AND LOWER(type) = $3`, p.source, p.target, lastType); err != nil {
					return err
				}
			}
			_, err := tx.Exec(ctx, `DELETE FROM run_checkpoints WHERE run_id IN (SELECT id FROM runs WHERE pipeline_name = $1)`, pipeline)
			return err
		}
		run := uuid.NewString()
		if _, err := tx.Exec(ctx, `INSERT INTO runs (id, run_id, pipeline_name, source_name, owner, status, started_at, completed_at, created_by) VALUES ($1::uuid, $1::text, $2, 'postgresql', $3, 'completed', clock_timestamp(), clock_timestamp(), 'tester')`, run, pipeline, owner); err != nil {
			return err
		}
		note := func(kind, key, operation string) error {
			_, err := tx.Exec(ctx, `INSERT INTO run_checkpoints (id, run_id, entity_type, entity_mrn, operation, source_fields, created_at) VALUES (gen_random_uuid(), $1, $2, $3, $4, '{}', now())`, run, kind, key, operation)
			return err
		}
		if err := note("asset", p.source, "unchanged"); err != nil {
			return err
		}
		now := ""
		if what != stops {
			now = "lineage:" + strings.ToLower(what) + ":" + ends
			tag, err := tx.Exec(ctx, `UPDATE lineage_edges SET declared_by = $3 WHERE source_mrn = $1 AND target_mrn = $2 AND origin = 'declared'`, p.source, p.target, pipeline)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				if _, err := tx.Exec(ctx, `WITH ev AS (INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES (gen_random_uuid(), now(), 'DIRECT', '{}') RETURNING event_id)
					INSERT INTO lineage_edges (id, source_mrn, target_mrn, event_id, type, origin, declared_by) SELECT gen_random_uuid(), $1, $2, event_id, COALESCE(NULLIF($3, ''), 'DIRECT'), 'declared', $4 FROM ev`, p.source, p.target, what, pipeline); err != nil {
					return err
				}
			}
			if err := note("lineage", now, "created"); err != nil {
				return err
			}
		}
		if last == "" || last == now {
			return nil
		}
		// It looks for the same key only, and compares the type as it is written
		var elsewhere bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM run_checkpoints c JOIN runs r ON r.id = c.run_id WHERE c.entity_mrn = $1 AND c.operation <> 'deleted' AND r.pipeline_name <> $2
			AND r.id = (SELECT l.id FROM runs l WHERE l.pipeline_name = r.pipeline_name AND l.status = 'completed' AND EXISTS (SELECT 1 FROM run_checkpoints k WHERE k.run_id = l.id) ORDER BY completed_at DESC LIMIT 1))`, last, pipeline).Scan(&elsewhere); err != nil || elsewhere {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM lineage_edges WHERE source_mrn = $1 AND target_mrn = $2 AND origin = 'declared' AND declared_by = $3 AND LOWER(type) = $4`, p.source, p.target, pipeline, lastType); err != nil {
			return err
		}
		return note("lineage", last, "deleted")
	})
}

func (p *pairOf) stored(ctx context.Context) (links map[string][2]string, err error) {
	rows, err := p.e.pool.Query(ctx, `SELECT type, declared_by, COALESCE(sent_by, '') FROM lineage_edges WHERE source_mrn = $1 AND target_mrn = $2`, p.source, p.target)
	if err != nil {
		return nil, err
	}
	links = map[string][2]string{}
	var kind, by, sent string
	_, err = pgx.ForEachRow(rows, []any{&kind, &by, &sent}, func() error { links[kind] = [2]string{by, sent}; return nil })
	return links, err
}

// check has the links be those that somebody still sends, each with the name and key of one who does. v0.16.3 doesn't know the key, so a pipeline that stopped sending a link there stays noted on it while another sends it.
func (p *pairOf) check(ctx context.Context, says map[string]string, beside bool) error {
	links, err := p.stored(ctx)
	if err != nil {
		return err
	}
	said := map[string][]string{}
	for who, what := range says {
		said[lineage.Relation(what)] = append(said[lineage.Relation(what)], who)
	}
	for kind, whose := range links {
		who := said[kind]
		if len(who) == 0 {
			return fmt.Errorf("%s stays though nobody sends it: %v", kind, links)
		}
		if !slices.Contains(who, strings.TrimSuffix(whose[0], p.n)) || !beside && !slices.ContainsFunc(who, func(w string) bool { return linkOwners[w] == whose[1] }) {
			return fmt.Errorf("%s is sent by %v and has %v", kind, who, whose)
		}
		if slices.Contains(who, "two") && whose[1] != linkOwners["two"] {
			return fmt.Errorf("%s lost the schedule that sends it: %v", kind, whose)
		}
	}
	for kind := range said {
		if _, ok := links[kind]; !ok {
			return fmt.Errorf("%s is gone though %v send it: %v", kind, said[kind], links)
		}
	}
	return nil
}

// Whatever two senders of one pair do, and in whatever order, the links are those that one of them still sends. What v0.16.3 left wrong beside it is right once those who send something have run again.
func TestEveryOrderOfTwoSenders(t *testing.T) {
	t.Parallel()
	var orders [][]did
	for _, types := range [][2]string{{"FEEDS", "FEEDS"}, {"FEEDS", "DEPLOYS"}, {"", "DIRECT"}, {"DIRECT", ""}} {
		var next []did
		for _, who := range []string{"one", "two"} {
			for _, what := range []string{types[0], types[1], stops, destroyed} {
				if next = append(next, did{who, what, false}); types[0] == types[1] && what == types[1] {
					next = next[:len(next)-1]
				}
			}
		}
		for _, old := range [][2]bool{{false, false}, {true, true}, {false, true}, {true, false}} {
			begin := []did{{"one", types[0], old[0]}, {"two", types[1], old[1]}}
			for _, third := range next {
				for _, before := range []bool{false, true} {
					third.old = before
					for _, fourth := range next {
						if fourth.who != third.who || !before {
							orders = append(orders, append(slices.Clone(begin), third, fourth))
						}
					}
				}
			}
		}
	}

	if os.Getenv("MARMOT_TEST_EVERY_ORDER") == "" {
		// Every fifth takes a few seconds and still has each kind of step after each beginning
		some := orders[:0]
		for i := 0; i < len(orders); i += 5 {
			some = append(some, orders[i])
		}
		orders = some
	}

	e := newDocsTestEnv(t)
	_, err := e.pool.Exec(t.Context(), `INSERT INTO ingestion_schedules (id, name, plugin_id, cron_expression) VALUES ('22222222-2222-2222-2222-222222222222', 'two', 'postgresql', '')`)
	require.NoError(t, err)
	pairs := make([]*pairOf, len(orders))
	var all []CreateAssetInput
	for i := range orders {
		n := fmt.Sprintf("-%d", i)
		p := &pairOf{e: e, n: n, assets: []CreateAssetInput{tableInput("from" + n), tableInput("to" + n)}}
		pairs[i], all = p, append(all, p.assets...)
	}
	// Somebody else keeps the assets
	e.run(t, "tables", "", all, nil, nil)
	for _, p := range pairs {
		p.source, p.target = strings.Replace(ordersMRN, "orders", "from"+p.n, 1), strings.Replace(ordersMRN, "orders", "to"+p.n, 1)
	}
	var wrong atomic.Int32
	g, ctx := errgroup.WithContext(t.Context())
	g.SetLimit(8)
	for i, order := range orders {
		g.Go(func() error {
			p, says, old := pairs[i], map[string]string{}, false
			for at, d := range order {
				if err := p.do(ctx, d); err != nil {
					return fmt.Errorf("%v at %v: %w", order, d, err)
				}
				if delete(says, d.who); d.what != stops && d.what != destroyed {
					says[d.who] = d.what
				}
				if old = old || d.old; old {
					continue
				}
				if err := p.check(ctx, says, false); err != nil {
					wrong.Add(1)
					assert.NoError(t, err, "%v", order[:at+1])
					return nil
				}
			}
			if !old {
				return nil
			}
			if len(says) == 0 && order[len(order)-1].what != stops && order[len(order)-1].what != destroyed {
				return nil
			}
			for _, who := range []string{"one", "two"} {
				if what, ok := says[who]; ok {
					if err := p.do(ctx, did{who, what, false}); err != nil {
						return fmt.Errorf("%v again: %w", order, err)
					}
				}
			}
			if err := p.check(ctx, says, true); err != nil {
				wrong.Add(1)
				assert.NoError(t, err, "%v and then again", order)
			}
			return nil
		})
	}
	require.NoError(t, g.Wait())
	t.Logf("%d orders, %d wrong", len(orders), wrong.Load())
}
