package lineage

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// MaxDeclared is how many edges a caller gives DeclareLineages at once. Whoever deletes or merges an asset at one of them waits until all are written.
const MaxDeclared = 500

// Declared is an edge to declare, with its MRNs resolved.
type Declared struct {
	Source, Target, Type, JobMRN string
	ColumnLineage                []ColumnEdge
}

// Declaration is what came of one edge. Written is false for one that the caller still has to declare by itself, with DeclareLineage.
type Declaration struct {
	DeclareOutcome
	Written bool
}

// DeclareLineages declares many edges in one transaction, each as DeclareLineage would, and leaves those that need more care to the caller. What alongside queues is written with the edges or not at all. An error means that nothing was written.
func (s *service) DeclareLineages(ctx context.Context, edges []Declared, declaredBy string, alongside func(*pgx.Batch, []Declaration)) ([]Declaration, error) {
	out, err := s.repo.DeclareLineages(ctx, edges, declaredBy, alongside)
	if err != nil {
		return nil, err
	}
	for i, d := range out {
		if !d.Written || d.Existed {
			continue
		}
		e := edges[i]
		if s.lineageObserver != nil {
			telling(func() { s.lineageObserver.OnEdgeCreated(ctx, e.Source, e.Target, e.Type) })
		}
		if s.edgeObserver != nil {
			telling(func() { s.edgeObserver.LineageChanged(ctx, e.Source, e.Target, true) })
		}
	}
	return out, nil
}

// declaredPair is all that a call says of two assets. Whatever its type, a second edge between them is the first one again.
type declaredPair struct {
	source, target string
	edges          []int
	columns        *string
}

func pairsOf(edges []Declared) ([]*declaredPair, error) {
	var pairs []*declaredPair
	at := map[[2]string]*declaredPair{}
	for i, e := range edges {
		p := at[[2]string{e.Source, e.Target}]
		if p == nil {
			p = &declaredPair{source: e.Source, target: e.Target}
			at[[2]string{e.Source, e.Target}] = p
			pairs = append(pairs, p)
		}
		p.edges = append(p.edges, i)
		if len(e.ColumnLineage) > 0 {
			raw, err := json.Marshal(e.ColumnLineage)
			if err != nil {
				return nil, fmt.Errorf("marshaling column lineage: %w", err)
			}
			columns := string(raw)
			p.columns = &columns
		}
	}
	return pairs, nil
}

// storedPair is what the catalog holds of a pair.
type storedPair struct {
	id *string
	// partitions is set for an edge that decides which tables a partition is in, because its trigger locks the records of those in no fixed order.
	partitions bool
	// taken are the edges another declarer has, and columns whether the mappings differ.
	taken   []string
	columns bool
}

// DeclareLineages waits for other writers of the same edges first. Once it holds a lock on anything else it does not queue for what somebody else holds but leaves that out, so that it is no part of a deadlock, whose victim could be what a person saves.
func (r *PostgresRepository) DeclareLineages(ctx context.Context, edges []Declared, declaredBy string, alongside func(*pgx.Batch, []Declaration)) ([]Declaration, error) {
	pairs, err := pairsOf(edges)
	if err != nil {
		return nil, err
	}
	out := make([]Declaration, len(edges))
	err = pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		stored, err := lockPairs(ctx, tx, pairs, edges, declaredBy)
		if err != nil {
			return err
		}
		var ends, change []string
		for i, p := range pairs {
			if s := stored[i]; s.id == nil {
				ends = append(ends, p.source, p.target)
			} else if change = append(change, s.taken...); s.columns {
				change = append(change, *s.id)
			}
		}
		// The foreign keys take the same lock again, which holds back whoever deletes or merges the asset and nobody who saves something on it.
		held, err := locked(ctx, tx, `SELECT mrn FROM assets WHERE mrn = ANY($1) ORDER BY id FOR KEY SHARE SKIP LOCKED`, ends)
		if err != nil {
			return fmt.Errorf("holding assets: %w", err)
		}
		mine, err := locked(ctx, tx, `SELECT id::text FROM lineage_edges WHERE id = ANY($1::uuid[]) ORDER BY id FOR UPDATE SKIP LOCKED`, change)
		if err != nil {
			return fmt.Errorf("holding edges: %w", err)
		}

		var changed changedEdges
		var added newEdges
		for i, p := range pairs {
			s, first := stored[i], edges[p.edges[0]]
			outcome := DeclareOutcome{Existed: s.id != nil}
			switch {
			case s.partitions:
				continue
			case s.id == nil:
				if !held[p.source] || !held[p.target] || p.source == p.target {
					continue
				}
				if outcome.EdgeID, err = added.add(first, p.columns); err != nil {
					return err
				}
			default:
				if !all(mine, s.taken) || s.columns && !mine[*s.id] {
					continue
				}
				outcome.EdgeID, outcome.TookOver = *s.id, len(s.taken) > 0
				changed.add(s, p.columns)
			}
			for n, edge := range p.edges {
				if n > 0 {
					outcome.Existed, outcome.TookOver = true, false
				}
				out[edge] = Declaration{DeclareOutcome: outcome, Written: true}
			}
		}

		b := &pgx.Batch{}
		changed.queue(b, declaredBy)
		added.queue(b, declaredBy)
		if alongside != nil {
			alongside(b, out)
		}
		if err := tx.SendBatch(ctx, b).Close(); err != nil {
			return fmt.Errorf("writing edges: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// lockPairs makes other writers of the same edges wait, with the locks CreateDeclaredLineage takes, and reads what is stored.
func lockPairs(ctx context.Context, tx pgx.Tx, pairs []*declaredPair, edges []Declared, declaredBy string) ([]storedPair, error) {
	sources, targets, types, columns := make([]string, len(pairs)), make([]string, len(pairs)), make([]string, len(pairs)), make([]*string, len(pairs))
	for i, p := range pairs {
		sources[i], targets[i], types[i], columns[i] = p.source, p.target, edges[p.edges[0]].Type, p.columns
	}
	// In one order for everybody who takes several.
	if _, err := tx.Exec(ctx, `
		SELECT pg_advisory_xact_lock(k) FROM (
			SELECT DISTINCT hashtextextended(s || chr(10) || t, 0) AS k FROM unnest($1::text[], $2::text[]) AS u(s, t) ORDER BY k
		) AS keys`, sources, targets); err != nil {
		return nil, fmt.Errorf("locking edges: %w", err)
	}
	rows, err := tx.Query(ctx, `
		SELECT e.id::text,
			(u.type = 'CONTAINS' OR EXISTS (SELECT 1 FROM lineage_edges c WHERE c.source_mrn = u.s AND c.target_mrn = u.t AND c.type = 'CONTAINS'))
				AND (EXISTS (SELECT 1 FROM assets a WHERE a.mrn = u.s AND a.type = 'Table')
					OR EXISTS (SELECT 1 FROM assets a JOIN asset_partitions p ON p.asset_id = a.id WHERE a.mrn = u.t)),
			ARRAY(SELECT o.id::text FROM lineage_edges o
				WHERE $5 <> '' AND o.source_mrn = u.s AND o.target_mrn = u.t AND o.origin = 'declared' AND o.declared_by IS DISTINCT FROM $5),
			u.c IS NOT NULL AND e.id IS NOT NULL AND e.column_lineage IS DISTINCT FROM u.c::jsonb
		FROM unnest($1::text[], $2::text[], $3::text[], $4::text[]) WITH ORDINALITY AS u(s, t, type, c, n)
		LEFT JOIN LATERAL (SELECT id, column_lineage FROM lineage_edges WHERE source_mrn = u.s AND target_mrn = u.t LIMIT 1) e ON true
		ORDER BY u.n`, sources, targets, types, columns, declaredBy)
	if err != nil {
		return nil, fmt.Errorf("reading edges: %w", err)
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (s storedPair, err error) {
		err = row.Scan(&s.id, &s.partitions, &s.taken, &s.columns)
		return s, err
	})
	if err != nil {
		return nil, fmt.Errorf("reading edges: %w", err)
	}
	return stored, nil
}

func locked(ctx context.Context, tx pgx.Tx, query string, keys []string) (map[string]bool, error) {
	got := map[string]bool{}
	if len(keys) == 0 {
		return got, nil
	}
	rows, err := tx.Query(ctx, query, keys)
	if err != nil {
		return nil, err
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, key := range found {
		got[key] = true
	}
	return got, err
}

func all(held map[string]bool, keys []string) bool {
	for _, key := range keys {
		if !held[key] {
			return false
		}
	}
	return true
}

// changedEdges are the edges that exist and get another declarer, other mappings or both.
type changedEdges struct {
	ids     []string
	taken   []bool
	columns []*string
}

func (c *changedEdges) add(s storedPair, columns *string) {
	for _, id := range s.taken {
		var its *string
		if s.columns && id == *s.id {
			its = columns
		}
		c.ids, c.taken, c.columns = append(c.ids, id), append(c.taken, true), append(c.columns, its)
	}
	if s.columns && !slices.Contains(s.taken, *s.id) {
		c.ids, c.taken, c.columns = append(c.ids, *s.id), append(c.taken, false), append(c.columns, columns)
	}
}

// queue changes each edge once. A second change in the same transaction checks the foreign keys again, and so waits for whoever merges an asset at the edge while that one waits for the edge.
func (c *changedEdges) queue(b *pgx.Batch, declaredBy string) {
	if len(c.ids) == 0 {
		return
	}
	b.Queue(`UPDATE lineage_edges e SET declared_by = CASE WHEN u.taken THEN $4 ELSE e.declared_by END, column_lineage = COALESCE(u.c::jsonb, e.column_lineage)
		FROM unnest($1::uuid[], $2::boolean[], $3::text[]) AS u(id, taken, c) WHERE e.id = u.id`, c.ids, c.taken, c.columns, declaredBy)
}

// newEdges are the columns of the edges to insert, each with an event of its own.
type newEdges struct {
	ids, events, data, sources, targets, types []string
	jobs, columns                              []*string
}

func (n *newEdges) add(e Declared, columns *string) (string, error) {
	kind := e.Type
	if kind == "" {
		kind = "DIRECT"
	}
	data, err := json.Marshal(map[string]any{"source": e.Source, "target": e.Target, "type": kind})
	if err != nil {
		return "", fmt.Errorf("marshaling event data: %w", err)
	}
	var job *string
	if e.JobMRN != "" {
		job = &e.JobMRN
	}
	id := uuid.NewString()
	n.ids, n.events, n.data = append(n.ids, id), append(n.events, uuid.NewString()), append(n.data, string(data))
	n.sources, n.targets, n.types = append(n.sources, e.Source), append(n.targets, e.Target), append(n.types, kind)
	n.jobs, n.columns = append(n.jobs, job), append(n.columns, columns)
	return id, nil
}

func (n *newEdges) queue(b *pgx.Batch, declaredBy string) {
	if len(n.ids) == 0 {
		return
	}
	b.Queue(`INSERT INTO lineage_events (event_id, event_time, event_type, event_data)
		SELECT id, $3, 'DIRECT', data::jsonb FROM unnest($1::uuid[], $2::text[]) AS u(id, data)`, n.events, n.data, time.Now())
	b.Queue(`INSERT INTO lineage_edges (id, source_mrn, target_mrn, event_id, type, origin, job_mrn, declared_by, column_lineage)
		SELECT id, s, t, event, type, 'declared', job, NULLIF($8, ''), c::jsonb
		FROM unnest($1::uuid[], $2::text[], $3::text[], $4::uuid[], $5::text[], $6::text[], $7::text[]) AS u(id, s, t, event, type, job, c)`,
		n.ids, n.sources, n.targets, n.events, n.types, n.jobs, n.columns, declaredBy)
}
