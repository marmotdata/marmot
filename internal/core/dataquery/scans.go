package dataquery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/fault"
)

// maxCounters is how many tables of a database, catalogued or not, may have counters for them to be read.
const maxCounters = 50_000

// These statements read how often each table was scanned, which PostgreSQL counts for itself, and no row of any table. They run as Marmot's login, in whose search path others may create things, so every function, operator, type and relation in them has its schema, and nothing is used that looks for an operator of its own, such as IN or NULLIF. TestEveryNameHasItsSchema holds them to it. Nothing that comes from outside goes into them.
const (
	scansOf = `SELECT n.nspname::pg_catalog.text, c.relname::pg_catalog.text, pg_catalog.sum(t.scans)::pg_catalog.int8,
	c.oid::pg_catalog.int8, pg_catalog.count(t.part), pg_catalog.sum(t.part::pg_catalog.int8)::pg_catalog.int8,
	coalesce(pg_catalog.date_part('epoch'::pg_catalog.text, pg_catalog.pg_stat_get_bgwriter_stat_reset_time()), 0::pg_catalog.float8),
	coalesce(pg_catalog.date_part('epoch'::pg_catalog.text, pg_catalog.pg_stat_get_db_stat_reset_time((SELECT d.oid FROM pg_catalog.pg_database d WHERE d.datname OPERATOR(pg_catalog.=) pg_catalog.current_database()))), 0::pg_catalog.float8),
	pg_catalog.current_setting('track_counts'::pg_catalog.text),
	pg_catalog.sum(t.byindex)::pg_catalog.int8, pg_catalog.sum(t.tuples)::pg_catalog.int8,
	pg_catalog.bool_and(m.oid IS NOT NULL OR k.relkind OPERATOR(pg_catalog.=) 'p'::pg_catalog."char") AND pg_catalog.count(e.rel) OPERATOR(pg_catalog.=) 0::pg_catalog.int8,
	(SELECT d.oid::pg_catalog.int8 FROM pg_catalog.pg_database d WHERE d.datname OPERATOR(pg_catalog.=) pg_catalog.current_database()),
	pg_catalog.sum(x.many)::pg_catalog.int8, pg_catalog.sum(x.oids)::pg_catalog.int8
	FROM (
	SELECT s.relid AS part, coalesce(s.idx_scan, 0::pg_catalog.int8) AS byindex, coalesce(s.seq_tup_read, 0::pg_catalog.int8) AS tuples, `
	scansFrom = ` AS rel, coalesce(s.seq_scan, 0::pg_catalog.int8) OPERATOR(pg_catalog.+) coalesce(s.idx_scan, 0::pg_catalog.int8) AS scans
	FROM pg_catalog.pg_stat_user_tables s`
	scansBy = `
) t JOIN pg_catalog.pg_class c ON c.oid OPERATOR(pg_catalog.=) t.rel JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) c.relnamespace
JOIN pg_catalog.pg_class k ON k.oid OPERATOR(pg_catalog.=) t.part LEFT JOIN pg_catalog.pg_am m ON m.oid OPERATOR(pg_catalog.=) k.relam AND m.amname OPERATOR(pg_catalog.=) 'heap'::pg_catalog.name
LEFT JOIN (
	SELECT coalesce(pg_catalog.pg_partition_root(i.inhrelid::pg_catalog.regclass)::pg_catalog.oid, i.inhparent) AS rel FROM pg_catalog.pg_inherits i
	JOIN pg_catalog.pg_class f ON f.oid OPERATOR(pg_catalog.=) i.inhrelid JOIN pg_catalog.pg_class p ON p.oid OPERATOR(pg_catalog.=) i.inhparent
	WHERE f.relkind OPERATOR(pg_catalog.=) 'f'::pg_catalog."char" OR p.relkind OPERATOR(pg_catalog.=) 'r'::pg_catalog."char" GROUP BY 1
) e ON e.rel OPERATOR(pg_catalog.=) t.rel
LEFT JOIN (SELECT v.indrelid AS rel, pg_catalog.count(v.indexrelid) AS many, pg_catalog.sum(v.indexrelid::pg_catalog.int8) AS oids FROM pg_catalog.pg_index v GROUP BY 1) x ON x.rel OPERATOR(pg_catalog.=) t.part
GROUP BY n.nspname, c.relname, c.oid LIMIT 50001`
)

// Scanned is how often a table was scanned since its source began to count.
type Scanned struct {
	Count int64
	// Mark changes when the counter began anew or counts something else: after a reset of one table or of all, a crash, a table made anew, a partition or an index that came or went, which takes its scans with it, and in another database. A lower count alone does not tell, as it may have risen again.
	Mark string
	// Index is how many of the scans were of an index, and Tuples how many rows the others read. A sample, or a read by the place of the rows, is counted there alone.
	Index, Tuples int64
	// Unseen means that the table may be read without its source counting that, or counting it only much later: on a standby, by an extension that keeps the rows elsewhere, in a part that is not PostgreSQL's own, by somebody whose reads are not counted, or in a session that keeps its counts back.
	Unseen bool
}

// tableScans are those statements by plugin. A partition counts for the table it is of, however many levels up, and a chunk of TimescaleDB for its hypertable.
var tableScans = map[string]string{
	"postgresql": scansOf + `coalesce(pg_catalog.pg_partition_root(s.relid)::pg_catalog.oid, s.relid)` + scansFrom + scansBy,
	"timescale": scansOf + `coalesce(i.inhparent, pg_catalog.pg_partition_root(s.relid)::pg_catalog.oid, s.relid)` + scansFrom + `
	LEFT JOIN pg_catalog.pg_inherits i ON i.inhrelid OPERATOR(pg_catalog.=) s.relid AND s.schemaname OPERATOR(pg_catalog.=) '_timescaledb_internal'::pg_catalog.name` + scansBy,
}

// readsElsewhere tells whether the tables of a server may be read without its counters rising: it is a standby or sends its log to one, or to anything else, it is of a kind whose replicas do not show, it has an extension that keeps rows in tables of its own, or a role or a database has counting switched off.
//
// So may a session that keeps its counts back for more than a day, which is as long as countedLate waits for them. In every version one does until its transaction ends, and before PostgreSQL 15 an idle one also keeps those of a statement that came right after another, until its next. Of the sessions of others a plain login only sees that they are there, which before 15 is enough.
const readsElsewhere = `SELECT pg_catalog.pg_is_in_recovery()
	OR EXISTS (SELECT 1 FROM pg_catalog.pg_stat_replication)
	OR EXISTS (SELECT 1 FROM pg_catalog.pg_replication_slots)
	OR EXISTS (SELECT 1 FROM pg_catalog.pg_proc p WHERE p.proname OPERATOR(pg_catalog.=) 'aurora_version'::pg_catalog.name)
	OR EXISTS (SELECT 1 FROM pg_catalog.pg_settings g WHERE pg_catalog.starts_with(g.name, 'neon.'::pg_catalog.text) OR pg_catalog.starts_with(g.name, 'alloydb.'::pg_catalog.text))
	OR EXISTS (SELECT 1 FROM pg_catalog.pg_extension x WHERE x.extname OPERATOR(pg_catalog.=) 'timescaledb'::pg_catalog.name OR x.extname OPERATOR(pg_catalog.=) 'citus'::pg_catalog.name)
	OR EXISTS (SELECT 1 FROM pg_catalog.pg_db_role_setting r, pg_catalog.unnest(r.setconfig) o WHERE pg_catalog.starts_with(o, 'track_counts='::pg_catalog.text))
	OR EXISTS (SELECT 1 FROM pg_catalog.pg_stat_activity a WHERE a.datname OPERATOR(pg_catalog.=) pg_catalog.current_database() AND a.pid OPERATOR(pg_catalog.<>) pg_catalog.pg_backend_pid() AND coalesce(
		pg_catalog.timestamptz_lt(a.xact_start, pg_catalog.now() OPERATOR(pg_catalog.-) '1 day'::pg_catalog.interval)
		OR pg_catalog.current_setting('server_version_num'::pg_catalog.text)::pg_catalog.int4 OPERATOR(pg_catalog.<) 150000 AND coalesce(pg_catalog.timestamptz_lt(a.state_change, pg_catalog.now() OPERATOR(pg_catalog.-) '1 day'::pg_catalog.interval), true), false))`

// ScanningPlugins are the plugins whose sources count scans.
func ScanningPlugins() []string { return slices.Sorted(maps.Keys(tableScans)) }

// CountsScans reports whether the sources of a plugin count how often each table is scanned, so that Marmot can read it.
func CountsScans(pluginID string) bool { return tableScans[pluginID] != "" }

// Scans is what tells how much the tables of a source are used.
type Scans interface {
	// TableScans gives how often each catalogued table of a source was scanned, by asset, since the source began to count, whoever did it. It gives ErrCheckOff for a source whose tables are not to be checked and ErrNotCounting for one that counts nothing now. A table the source does not name, or that two assets could be, is left out.
	TableScans(ctx context.Context, source string) (map[string]Scanned, error)
}

var _ Scans = (*service)(nil)

func (s *service) TableScans(ctx context.Context, sourceName string) (map[string]Scanned, error) {
	source, _, err := s.checkedSource(ctx, sourceName)
	if err != nil {
		return nil, err
	}
	statement := tableScans[source.PluginID]
	if statement == "" {
		return nil, ErrCheckOff
	}
	tables, err := s.checkedTables(ctx, source)
	if err != nil {
		return nil, err
	}
	// Each database counts for itself
	of := map[string][]SourceTable{}
	for _, t := range tables {
		of[t.Database] = append(of[t.Database], t)
	}
	if len(of) > maxDatabases {
		return nil, fmt.Errorf("%w: it has tables in too many databases", ErrCheckFailed)
	}
	if len(of) == 0 {
		of[""] = nil
	}
	out := map[string]Scanned{}
	for _, database := range slices.Sorted(maps.Keys(of)) {
		scans, err := s.databaseScans(ctx, source, database, statement, of[database])
		if err != nil {
			return nil, err
		}
		maps.Copy(out, scans)
	}
	return out, nil
}

// databaseScans is TableScans for the tables in one database of a source, or in the one its settings lead to when it is empty.
func (s *service) databaseScans(ctx context.Context, source *Source, database, statement string, tables []SourceTable) (out map[string]Scanned, err error) {
	logged := ""
	defer fault.Caught(fault.About{"source": source.Name}, "Reading how much tables are used failed", func() {
		if out, err = nil, fault.Err; logged != "" {
			msg := fault.Err.Error()
			s.complete(ctx, logged, QueryOutcome{Status: StatusFailed, Error: &msg})
		}
	})
	runner, err := s.runnerFor(ctx, source)
	if err != nil {
		return nil, err
	}
	in(database, runner)
	req := pluginsdk.QueryRequest{Statement: statement, MaxRows: maxCounters + 1, Identity: PrincipalMarmot}
	res, err := s.runOwn(ctx, source, runner, req, maxCounters, ownRun{say: func(error) string { return "the source's counters could not be read" }}, &logged)
	if err != nil {
		return nil, err
	}
	if res.Truncated {
		return nil, fmt.Errorf("%w: it has too many tables", ErrCheckFailed)
	}
	if out, err = scansByAsset(tables, res.Rows); err != nil {
		return nil, err
	}
	// Whatever goes wrong here leaves the counters as they are, and only what they don't tell is unknown
	logged = ""
	req.Statement, req.MaxRows = readsElsewhere, 2
	res, err = s.runOwn(ctx, source, runner, req, 1, ownRun{say: func(error) string { return "whether the source has a standby could not be read" }}, &logged)
	if err != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || !saysNo(res.Rows) {
		for id, is := range out {
			is.Unseen = true
			out[id] = is
		}
	}
	return out, nil
}

// saysNo reports whether the one cell of a result is false, which a plugin may send as text.
func saysNo(rows [][]any) bool {
	return len(rows) == 1 && len(rows[0]) == 1 && (rows[0][0] == false || rows[0][0] == "f" || rows[0][0] == "false")
}

var errNoScans = errors.New("the source gave something else than its counters")

// scansByAsset finds the assets of the tables a source names by schema and name together.
func scansByAsset(tables []SourceTable, rows [][]any) (map[string]Scanned, error) {
	assets := map[[2]string][]string{}
	for _, t := range tables {
		assets[t.place] = append(assets[t.place], t.AssetID)
	}
	out := map[string]Scanned{}
	for _, row := range rows {
		if len(row) != 15 {
			return nil, errNoScans
		}
		if row[8] != "on" {
			// What it still says is of before
			return nil, ErrNotCounting
		}
		schema, isText := row[0].(string)
		name, isName := row[1].(string)
		if !isText || !isName {
			return nil, errNoScans
		}
		if n, ok := wholeNumber(row[2]); ok && n >= 0 && len(assets[[2]string{schema, name}]) == 1 {
			is := Scanned{Count: n, Mark: fmt.Sprintf("%v %v", row[3:8], row[12:])}
			index, isIndex := wholeNumber(row[9])
			tuples, isTuples := wholeNumber(row[10])
			whole := row[11] == true || row[11] == "t" || row[11] == "true"
			is.Index, is.Tuples, is.Unseen = index, tuples, !isIndex || !isTuples || !whole
			out[assets[[2]string{schema, name}][0]] = is
		}
	}
	return out, nil
}

// wholeNumber reads a whole number, which a plugin may send as any kind of number or as text.
func wholeNumber(cell any) (int64, bool) {
	if f, ok := cell.(float64); ok {
		return int64(f), f == math.Trunc(f) && math.Abs(f) < 1<<53
	}
	n, err := strconv.ParseInt(fmt.Sprint(cell), 10, 64)
	return n, err == nil
}
