package lineage

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// A partition is a part of its table and no neighbour of anything. The catalog keeps each one as an asset with links of its own, but lineage is shown with the table in its place, and lists the partitions only for the table they are in.

// maxPartitionLevels is how many tables deep a partition is looked for, since a partition may be partitioned again.
const maxPartitionLevels = 10

// isPartitioned is the SQL for whether an asset, by its alias, is a table that contains its partitions, which a plugin says with the metadata field partition_key.
func isPartitioned(alias string) string {
	return fmt.Sprintf(`(%[1]s.type = 'Table' AND COALESCE(%[1]s.metadata ? 'partition_key', false))`, alias)
}

// querier is a pool or a transaction.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// member is an asset as the walk needs it: whether it is partitioned, and the table it is itself a partition of, if any.
type member struct {
	mrn         string
	partitioned bool
	table       string
}

// members reads the assets whose MRNs the given SQL lists as mrn.
func members(ctx context.Context, q querier, listed string, args ...any) ([]member, error) {
	rows, err := q.Query(ctx, `
		SELECT a.mrn, `+isPartitioned("a")+`, COALESCE((
			SELECT t.mrn FROM lineage_edges c JOIN assets t ON t.mrn = c.source_mrn
			WHERE c.target_mrn = a.mrn AND c.type = 'CONTAINS' AND a.type = 'Table' AND t.mrn <> a.mrn AND `+isPartitioned("t")+`
			ORDER BY t.mrn LIMIT 1), '')
		FROM (`+listed+`) listed JOIN assets a ON a.mrn = listed.mrn
		ORDER BY a.mrn`, args...)
	if err != nil {
		return nil, fmt.Errorf("reading partitions: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (m member, err error) {
		err = row.Scan(&m.mrn, &m.partitioned, &m.table)
		return m, err
	})
}

// climb replaces each partition by the table it is a partition of, however many levels up, and leaves out what is then named twice. It stops at root, which stands for itself even when it is a partition.
func climb(ctx context.Context, q querier, found []member, root string) ([]member, error) {
	var out []member
	seen := map[string]bool{}
	for level := 0; len(found) > 0; level++ {
		var up []string
		for _, m := range found {
			if m.table != "" && m.mrn != root && level < maxPartitionLevels {
				up = append(up, m.table)
			} else if !seen[m.mrn] {
				seen[m.mrn] = true
				out = append(out, m)
			}
		}
		if len(up) == 0 {
			break
		}
		var err error
		if found, err = members(ctx, q, `SELECT DISTINCT unnest($1::text[]) AS mrn`, up); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// partition is a table inside a partitioned one, directly in it at level 1.
type partition struct {
	table, mrn string
	level      int
	// split is whether it is partitioned again, so that its rows are in partitions of its own.
	split bool
}

// partitionsIn reads the partitions of the given tables, those of a partition that is partitioned again among them.
func partitionsIn(ctx context.Context, q querier, tables []string) ([]partition, error) {
	if len(tables) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		WITH RECURSIVE inside(top, mrn, level) AS (
			SELECT t, t, 0 FROM unnest($1::text[]) AS t
			UNION
			SELECT i.top, c.mrn, i.level + 1
			FROM inside i
			JOIN assets t ON t.mrn = i.mrn AND `+isPartitioned("t")+`
			JOIN lineage_edges e ON e.source_mrn = i.mrn AND e.type = 'CONTAINS'
			JOIN assets c ON c.mrn = e.target_mrn AND c.type = 'Table'
			WHERE i.level < $2
		)
		SELECT i.top, i.mrn, min(i.level), bool_or(`+isPartitioned("a")+`) FROM inside i JOIN assets a ON a.mrn = i.mrn WHERE i.mrn <> i.top GROUP BY i.top, i.mrn ORDER BY i.top, i.mrn`, tables, maxPartitionLevels)
	if err != nil {
		return nil, fmt.Errorf("reading the partitions of a table: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (p partition, err error) {
		err = row.Scan(&p.table, &p.mrn, &p.level, &p.split)
		return p, err
	})
}

// walk finds the assets around root with every partition taken as its table: a link of a partition is a link of the table.
type walk struct {
	tx   pgx.Tx
	root string
	// table is the table shown in place of each partition met.
	table map[string]string
	// direct are the partitions directly in each partitioned table met.
	direct map[string][]string
	// lowest is how many partitions hold the rows of each, at whatever level.
	lowest map[string]int
	// split are the partitions met that are partitioned again.
	split map[string]bool
}

func newWalk(ctx context.Context, tx pgx.Tx, root string) (*walk, error) {
	w := &walk{tx: tx, root: root, table: map[string]string{}, direct: map[string][]string{}, lowest: map[string]int{}, split: map[string]bool{}}
	at, err := members(ctx, tx, `SELECT $1::text AS mrn`, root)
	if err != nil {
		return nil, err
	}
	_, err = w.open(ctx, at)
	return w, err
}

// open returns the MRNs whose links are those of the given assets: their own and their partitions'.
func (w *walk) open(ctx context.Context, assets []member) ([]string, error) {
	mrns := make([]string, 0, len(assets))
	var partitioned []string
	for _, a := range assets {
		mrns = append(mrns, a.mrn)
		if a.partitioned {
			partitioned = append(partitioned, a.mrn)
		}
	}
	parts, err := partitionsIn(ctx, w.tx, partitioned)
	if err != nil {
		return nil, err
	}
	// Both sides of the root can meet the same table.
	opened := map[string]bool{}
	for table := range w.direct {
		opened[table] = true
	}
	for _, p := range parts {
		if p.level == 1 && !opened[p.table] {
			w.direct[p.table] = append(w.direct[p.table], p.mrn)
		}
		if p.split {
			w.split[p.mrn] = true
		} else if !opened[p.table] {
			w.lowest[p.table]++
		}
		// The root is read first, so what is in it stays its own when a table around it is opened.
		if p.mrn != w.root && w.table[p.mrn] == "" {
			w.table[p.mrn] = p.table
		}
		mrns = append(mrns, p.mrn)
	}
	return mrns, nil
}

// follow returns how many links away each asset is on one side of the root, up to limit.
func (w *walk) follow(ctx context.Context, limit int, upstream bool) (map[string]int, error) {
	near, far := "source_mrn", "target_mrn"
	if upstream {
		near, far = far, near
	}
	depth := map[string]int{}
	at := []string{w.root}
	for mrn, table := range w.table {
		if table == w.root {
			at = append(at, mrn)
		}
	}
	for hops := 1; hops <= limit && len(at) > 0; hops++ {
		found, err := members(ctx, w.tx, `SELECT DISTINCT `+far+` AS mrn FROM lineage_edges WHERE `+near+` = ANY($1)`, at)
		if err != nil {
			return nil, err
		}
		if found, err = climb(ctx, w.tx, found, w.root); err != nil {
			return nil, err
		}
		found = slices.DeleteFunc(found, func(m member) bool {
			_, seen := depth[m.mrn]
			return seen || m.mrn == w.root
		})
		for _, m := range found {
			depth[m.mrn] = hops
		}
		if at, err = w.open(ctx, found); err != nil {
			return nil, err
		}
	}
	return depth, nil
}

// fold moves the links of partitions onto their tables. Links of the same kind and job are then one, the table's own where it has one, with the columns of all; those between a table and its own partitions go, but for the partitions shown.
func (w *walk) fold(ctx context.Context, edges []LineageEdge, shown map[string]bool) ([]LineageEdge, error) {
	linked, err := w.linkedPartitions(ctx, edges)
	if err != nil {
		return nil, err
	}
	type link struct{ source, target, kind, job string }
	at := map[link]int{}
	columns := map[int]map[string]bool{}
	out := make([]LineageEdge, 0, len(edges))
	var moved []LineageEdge
	for _, e := range edges {
		source, target := w.table[e.Source], w.table[e.Target]
		if source == "" && target == "" || e.Source == w.root && e.Type == "CONTAINS" && shown[e.Target] {
			at[link{e.Source, e.Target, e.Type, e.JobMRN}] = len(out)
			out = append(out, e)
			continue
		}
		e.PartitionLinks = 1
		if target != "" {
			e.Partition, e.Target = e.Target, target
		}
		if source != "" {
			e.Partition, e.Source = e.Source, source
		}
		if e.Source != e.Target {
			moved = append(moved, e)
		}
	}
	for _, e := range moved {
		k := link{e.Source, e.Target, e.Type, e.JobMRN}
		i, ok := at[k]
		if !ok {
			at[k] = len(out)
			out = append(out, e)
			continue
		}
		// One query reads several partitions at once, so the most seen says more than the sum.
		out[i].ObservationCount = max(out[i].ObservationCount, e.ObservationCount)
		out[i].LastSeenAt = later(out[i].LastSeenAt, e.LastSeenAt)
		out[i].PartitionLinks++
		if out[i].Partition != e.Partition {
			out[i].Partition = ""
		}
		for _, c := range e.ColumnLineage {
			if columns[i] == nil {
				columns[i] = map[string]bool{}
				for _, has := range out[i].ColumnLineage {
					columns[i][columnKey(has)] = true
				}
				out[i].ColumnLineage = slices.Clone(out[i].ColumnLineage)
			}
			if k := columnKey(c); !columns[i][k] {
				columns[i][k] = true
				out[i].ColumnLineage = append(out[i].ColumnLineage, c)
			}
		}
	}
	for i, e := range out {
		if e.PartitionLinks > 0 {
			l := linked[ends{e.Source, e.Target, e.Type}]
			out[i].LinkedPartitions, out[i].LinkedPartitionMRNs = l.count, l.named
		}
	}
	return out, nil
}

// ends is what links of the same kind go between, whichever job made them.
type ends struct{ source, target, kind string }

// maxPartitionsNamed is how many partitions a link names; of more only the count is told.
const maxPartitionsNamed = 6

type linkedPartitions struct {
	count int
	named []string
}

// linkedPartitions counts the partitions holding rows that are linked between two assets, where the table itself is not. Between two partitioned tables they are those of the one with the most.
func (w *walk) linkedPartitions(ctx context.Context, edges []LineageEdge) (map[ends]linkedPartitions, error) {
	again := map[string]bool{}
	for _, e := range edges {
		for _, mrn := range []string{e.Source, e.Target} {
			if w.split[mrn] && w.table[mrn] != "" {
				again[mrn] = true
			}
		}
	}
	inside, err := partitionsIn(ctx, w.tx, slices.Collect(maps.Keys(again)))
	if err != nil {
		return nil, err
	}
	holds := map[string][]string{}
	for _, p := range inside {
		if !p.split {
			holds[p.table] = append(holds[p.table], p.mrn)
		}
	}
	linked, given, whole, most := map[ends]map[string]bool{}, map[ends]map[string]bool{}, map[ends]bool{}, map[ends]int{}
	for _, e := range edges {
		source, target := cmp.Or(w.table[e.Source], e.Source), cmp.Or(w.table[e.Target], e.Target)
		k := ends{source, target, e.Type}
		end, table := e.Source, source
		if w.lowest[target] > w.lowest[source] {
			end, table = e.Target, target
		}
		if end == table {
			whole[k] = true
			continue
		}
		if linked[k] == nil {
			linked[k], given[k] = map[string]bool{}, map[string]bool{}
		}
		given[k][end], most[k] = true, w.lowest[table]
		if !w.split[end] {
			linked[k][end] = true
		}
		for _, p := range holds[end] {
			linked[k][p] = true
		}
	}
	out := map[ends]linkedPartitions{}
	for k, partitions := range linked {
		if whole[k] {
			continue
		}
		l := linkedPartitions{count: len(partitions)}
		if l.count < most[k] {
			// A partition is named by the one it is in where that is linked too
			for mrn := range given[k] {
				for _, p := range holds[mrn] {
					delete(given[k], p)
				}
			}
			if len(given[k]) <= maxPartitionsNamed {
				l.named = slices.Sorted(maps.Keys(given[k]))
			}
		}
		out[k] = l
	}
	return out, nil
}

func columnKey(c ColumnEdge) string {
	return fmt.Sprintf("%q %q %q", c.ToColumn, c.FromColumns, c.Transform)
}

func later(a, b *time.Time) *time.Time {
	if a == nil || b != nil && b.After(*a) {
		return b
	}
	return a
}

// PartitionedTable is a partitioned table and those of its partitions that were asked about.
type PartitionedTable struct {
	MRN        string
	Partitions []string
	// Total is how many partitions it has in all.
	Total int
}

// TablesOfPartitions finds which of the given assets are partitions, by the table each is in.
func TablesOfPartitions(ctx context.Context, q querier, mrns []string) ([]PartitionedTable, error) {
	const listed = `SELECT DISTINCT unnest($1::text[]) AS mrn`
	found, err := members(ctx, q, listed, mrns)
	if err != nil {
		return nil, err
	}
	asked := map[string][]string{}
	for _, m := range found {
		if m.table != "" {
			asked[m.table] = append(asked[m.table], m.mrn)
		}
	}
	for level := 1; len(asked) > 0 && level < maxPartitionLevels; level++ {
		tables, err := members(ctx, q, listed, slices.Collect(maps.Keys(asked)))
		if err != nil {
			return nil, err
		}
		climbed := false
		for _, t := range tables {
			if t.table != "" {
				asked[t.table] = append(asked[t.table], asked[t.mrn]...)
				delete(asked, t.mrn)
				climbed = true
			}
		}
		if !climbed {
			break
		}
	}
	all, err := partitionsIn(ctx, q, slices.Collect(maps.Keys(asked)))
	if err != nil {
		return nil, err
	}
	total := map[string]int{}
	for _, p := range all {
		total[p.table]++
	}
	out := make([]PartitionedTable, 0, len(asked))
	for _, table := range slices.Sorted(maps.Keys(asked)) {
		slices.Sort(asked[table])
		out = append(out, PartitionedTable{MRN: table, Partitions: asked[table], Total: total[table]})
	}
	return out, nil
}

// WithPartitions returns an asset's MRN and those of its partitions at every level, which is where a source reads a partitioned table.
func WithPartitions(ctx context.Context, q querier, mrn string) ([]string, error) {
	parts, err := partitionsIn(ctx, q, []string{mrn})
	if err != nil {
		return nil, err
	}
	out := []string{mrn}
	for _, p := range parts {
		out = append(out, p.mrn)
	}
	return out, nil
}

// manyRead is how many MRNs an index on the assets a query read can still look up at once: measured on a million queries, 500 took 60 ms and 1,000 took seconds.
const manyRead = 500

// ReadAny is the SQL for whether a query's list of the assets it read, by its column, has any of the n MRNs in a parameter. The index compares every pair, so past manyRead each query is read instead and its assets looked up in a hash. Both need a plan made for the values at hand, so run it with pgx.QueryExecModeCacheDescribe.
func ReadAny(column, param string, n int) string {
	if n <= manyRead {
		return column + ` && ` + param + `::text[]`
	}
	return `EXISTS (SELECT 1 FROM unnest(` + column + `) AS read_mrn WHERE read_mrn = ANY(` + param + `::text[]))`
}
