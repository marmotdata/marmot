package dataquery

import (
	"context"
	"errors"
	"fmt"
	"math"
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
	pg_catalog.current_setting('track_counts'::pg_catalog.text)
	FROM (
	SELECT s.relid AS part, `
	scansFrom = ` AS rel, coalesce(s.seq_scan, 0::pg_catalog.int8) OPERATOR(pg_catalog.+) coalesce(s.idx_scan, 0::pg_catalog.int8) AS scans
	FROM pg_catalog.pg_stat_user_tables s`
	scansBy = `
) t JOIN pg_catalog.pg_class c ON c.oid OPERATOR(pg_catalog.=) t.rel JOIN pg_catalog.pg_namespace n ON n.oid OPERATOR(pg_catalog.=) c.relnamespace
GROUP BY n.nspname, c.relname, c.oid LIMIT 50001`
)

// Scanned is how often a table was scanned since its source began to count.
type Scanned struct {
	Count int64
	// Mark changes when the counter began anew or counts something else: after a reset of one table or of all, a crash, a table made anew, and a partition that came or went. A lower count alone does not tell, as it may have risen again.
	Mark string
}

// tableScans are those statements by plugin. A partition counts for the table it is of, however many levels up, and a chunk of TimescaleDB for its hypertable.
var tableScans = map[string]string{
	"postgresql": scansOf + `coalesce(pg_catalog.pg_partition_root(s.relid)::pg_catalog.oid, s.relid)` + scansFrom + scansBy,
	"timescale": scansOf + `coalesce(i.inhparent, pg_catalog.pg_partition_root(s.relid)::pg_catalog.oid, s.relid)` + scansFrom + `
	LEFT JOIN pg_catalog.pg_inherits i ON i.inhrelid OPERATOR(pg_catalog.=) s.relid AND s.schemaname OPERATOR(pg_catalog.=) '_timescaledb_internal'::pg_catalog.name` + scansBy,
}

// CountsScans reports whether the sources of a plugin count how often each table is scanned, so that Marmot can read it.
func CountsScans(pluginID string) bool { return tableScans[pluginID] != "" }

// Scans is what tells how much the tables of a source are used.
type Scans interface {
	// TableScans gives how often each catalogued table of a source was scanned, by asset, since the source began to count, whoever did it. It gives ErrCheckOff for a source whose tables are not to be checked and ErrNotCounting for one that counts nothing now. A table the source does not name, or that two assets could be, is left out.
	TableScans(ctx context.Context, source string) (map[string]Scanned, error)
}

var _ Scans = (*service)(nil)

func (s *service) TableScans(ctx context.Context, sourceName string) (out map[string]Scanned, err error) {
	logged := ""
	defer fault.Caught(fault.About{"source": sourceName}, "Reading how much tables are used failed", func() {
		if out, err = nil, fault.Err; logged != "" {
			msg := fault.Err.Error()
			s.complete(ctx, logged, QueryOutcome{Status: StatusFailed, Error: &msg})
		}
	})
	source, _, err := s.checkedSource(ctx, sourceName)
	if err != nil {
		return nil, err
	}
	statement := tableScans[source.PluginID]
	if statement == "" {
		return nil, ErrCheckOff
	}
	tables, err := s.sourceTables(ctx, nil, source.Name, SourceTablesFilter{Limit: maxTablesRead, ByWorth: true})
	if err != nil {
		return nil, err
	}
	runner, err := s.runnerFor(ctx, source)
	if err != nil {
		return nil, err
	}
	req := pluginsdk.QueryRequest{Statement: statement, MaxRows: maxCounters + 1, Identity: PrincipalMarmot}
	res, err := s.runOwn(ctx, source, runner, req, maxCounters, ownRun{say: func(error) string { return "the source's counters could not be read" }}, &logged)
	if err != nil {
		return nil, err
	}
	if res.Truncated {
		return nil, fmt.Errorf("%w: it has too many tables", ErrCheckFailed)
	}
	return scansByAsset(tables, res.Rows)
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
		if len(row) != 9 {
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
			out[assets[[2]string{schema, name}][0]] = Scanned{Count: n, Mark: fmt.Sprintf("%v", row[3:8])}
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
