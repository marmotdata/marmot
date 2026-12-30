package dataquery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/core/sqlguard"
	"github.com/marmotdata/marmot/internal/fault"
)

// PrincipalMarmot is who the query log names for a statement Marmot wrote and ran by itself. It is nobody's use of a table, so the statistics leave it out.
const PrincipalMarmot = "marmot"

// OriginTableCheck is the origin the query log has for the statements that measure a table.
const OriginTableCheck = "table_check"

// Bounds on the statements Marmot runs by itself on somebody's database.
const (
	// checkTimeout ends a statement, and the planning of one.
	checkTimeout = 10 * time.Second
	// CheckBudget is how much of a source that bills by use may be read in one day (UTC), however many pipeline runs it has.
	CheckBudget = 1 << 30
	// minBilled is the least BigQuery bills for a table a statement reads.
	minBilled = 10 << 20
	// maxTablesRead is how many of a source's tables are looked through for some that can be measured and are due.
	maxTablesRead = 5000
	// maxDatabases is how many databases of one source are asked in a run how much their tables are used.
	maxDatabases = 10
)

// checkDialect is what a statement of Marmot's own needs to know of an engine.
type checkDialect struct {
	// quote writes a column's name exactly as catalogued, so that an unknown one is an error and never text.
	quote func(string) string
	// bills is set for an engine that bills by what is read, whose plan says beforehand how much that is.
	bills bool
	// limit is the setting of its plugin that has the engine itself refuse a statement that would read more, for one that bills.
	limit string
	// note goes before a statement, for whoever watches an engine where neither a name nor a label of the connection says that it is Marmot's own.
	note string
	// schema is what a table written without one is in, for an engine that looks such a table up where the login's settings say.
	schema string
	// file is set for an engine whose source is one file, which another program may hold as a whole.
	file bool
}

const checkNote = "/* Marmot: counting for the catalog */ "

// checkDialects are the plugins whose tables Marmot can check: their plans name the tables a statement reads and none of them starts something that is paid for by the hour. Trino is not among them, since its plugin's estimate is of what a statement gives and not of what it reads.
var checkDialects = map[string]checkDialect{
	"postgresql":  {quote: alwaysQuoteIdent, schema: "public"},
	"timescale":   {quote: alwaysQuoteIdent, schema: "public"},
	"cockroachdb": {quote: alwaysQuoteIdent, schema: "public"},
	"mysql":       {quote: backtickIdent, note: checkNote},
	"mariadb":     {quote: backtickIdent, note: checkNote},
	"clickhouse":  {quote: alwaysQuoteIdent, note: checkNote},
	"duckdb":      {quote: alwaysQuoteIdent, file: true},
	// SQLite reads an unknown name in double quotes as text
	"sqlite":   {quote: backtickIdent, file: true},
	"bigquery": {quote: func(id string) string { return "`" + bigqueryIdent(id) + "`" }, bills: true, limit: "max_bytes_billed"},
}

// singleName is a table written without a schema.
var singleName = regexp.MustCompile(`^("([^"]|"")*"|[^".]+)$`)

// ChecksTables reports whether Marmot can check the tables of a plugin's sources.
func ChecksTables(pluginID string) bool { return checkDialects[pluginID].quote != nil }

// CheckedPlugins are the plugins whose sources' tables Marmot can check.
func CheckedPlugins() []string { return slices.Sorted(maps.Keys(checkDialects)) }

// Why a statement of Marmot's own did not give a result. An error that is none of these is Marmot's and says nothing of the table.
var (
	// ErrCheckOff means the source is gone, answers no queries any more or was switched off.
	ErrCheckOff = errors.New("the source's tables are not to be checked")
	// ErrCheckRefused means the statement was not run, since it might read more than its table.
	ErrCheckRefused = errors.New("the statement was not run")
	// ErrCheckBudget means it would read more than is left of what may be read in a day of a source that bills by use, ErrCheckTooLarge more than all of it and ErrCheckCost that the source does not say how much.
	ErrCheckBudget   = errors.New("the statement would read more than is left")
	ErrCheckTooLarge = errors.New("the statement would read more than may be read in a day")
	ErrCheckCost     = errors.New("the source does not say how much the statement would read")
	// ErrCheckTimeout means the table was too slow to read, and ErrCheckUnplanned that the source did not say in time what it would read.
	ErrCheckTimeout   = errors.New("the statement took too long")
	ErrCheckUnplanned = errors.New("the source did not answer in time")
	// ErrCheckBusy means that another program holds the source's file, so that nothing of it can be read until it is done.
	ErrCheckBusy = errors.New("another program holds the source's file")
	// ErrCheckTableBusy means that somebody is changing the table, or one of them, which says nothing of the source's others.
	ErrCheckTableBusy = errors.New("somebody is changing the table")
	// ErrNotCounting means that the source was told not to count how often its tables are scanned.
	ErrNotCounting = errors.New("the source does not count scans")
	// ErrCheckFailed means the source reported an error.
	ErrCheckFailed = errors.New("the source reported an error")
)

// CheckTable is a table Marmot may check.
type CheckTable struct {
	AssetID string
	MRN     string
	// From is the table as a statement names it.
	From string
	// RowCount is its size as last catalogued, when it was.
	RowCount *int64
	// Queries is how often it was queried in the last 30 days.
	Queries int64
	// Plugin is what its source is read with, which says how it writes SQL.
	Plugin string
	// Within is the most a statement may read of the table by its plan, where only a look at an index or a few partitions will do, or 0. One whose plan doesn't say how much it reads is not run.
	Within int64
	// Partitions are the MRNs of what a partitioned table is made of, which a plan names in its place.
	Partitions []string
	// Database is the one it is in, where the source has tables in several and its settings name none. No statement reads tables of two.
	Database string
}

// Checks is what measures tables by itself, for sources that were switched on. It is not a person's way to query: nothing here asks who is calling.
type Checks interface {
	// TablesToCheck lists tables of a source, the most queried in the last 30 days first, then those the most foreign keys point to, the most is made from and the most rows are in, and how it writes a column's name. It gives ErrCheckOff for one that is not switched on.
	TablesToCheck(ctx context.Context, source string) ([]CheckTable, func(string) string, error)
	// RunCheck runs a statement Marmot wrote that reads the given tables, each of them and nothing else. budget is what this run may still read of a source that bills by use, and is taken from; what is left of the day may be less.
	RunCheck(ctx context.Context, source, statement string, maxRows int64, budget *int64, tables ...CheckTable) (*QueryResult, error)
}

var _ Checks = (*service)(nil)

func (s *service) checkedSource(ctx context.Context, name string) (*Source, checkDialect, error) {
	source, err := s.sources.GetQueryableSource(ctx, name)
	if errors.Is(err, ErrSourceNotFound) {
		return nil, checkDialect{}, ErrCheckOff
	}
	if err != nil {
		return nil, checkDialect{}, err
	}
	dialect := checkDialects[source.PluginID]
	if !source.CheckTables || source.Served || dialect.quote == nil {
		return nil, checkDialect{}, ErrCheckOff
	}
	return source, dialect, nil
}

func (s *service) TablesToCheck(ctx context.Context, sourceName string) ([]CheckTable, func(string) string, error) {
	source, dialect, err := s.checkedSource(ctx, sourceName)
	if err != nil {
		return nil, nil, err
	}
	tables, err := s.checkedTables(ctx, source)
	if err != nil {
		return nil, nil, err
	}
	ids := make([]string, len(tables))
	for i, t := range tables {
		ids[i] = t.AssetID
	}
	partitions, err := s.repo.PartitionsOf(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	var out []CheckTable
	for _, t := range tables {
		from, ok := strings.CutPrefix(t.SampleStatement, "SELECT *\nFROM ")
		from, whole := strings.CutSuffix(from, "\nLIMIT 10")
		// What is under a view may be marked and is not listed
		if t.Type != "Table" || !ok || !whole {
			continue
		}
		if dialect.schema != "" && singleName.MatchString(from) {
			from = dialect.schema + "." + from
		}
		table := CheckTable{AssetID: t.AssetID, MRN: t.MRN, From: from, RowCount: t.RowCount, Queries: t.Queries, Plugin: source.PluginID, Database: t.database}
		for _, p := range partitions[t.AssetID] {
			table.Partitions = append(table.Partitions, *p.Asset.MRN)
		}
		out = append(out, table)
	}
	return out, dialect.quote, nil
}

// checkedTables lists the tables of a source that may be checked, those most worth it first and in turn from each of its databases, so that one with many tables keeps no other waiting.
func (s *service) checkedTables(ctx context.Context, source *Source) ([]SourceTable, error) {
	tables, err := s.sourceTables(ctx, nil, source.Name, SourceTablesFilter{Limit: maxTablesRead, ByWorth: true, EveryDatabase: true})
	if err != nil {
		return nil, err
	}
	var databases []string
	of := map[string][]SourceTable{}
	for _, t := range tables {
		if _, there := of[t.database]; !there {
			databases = append(databases, t.database)
		}
		of[t.database] = append(of[t.database], t)
	}
	if len(databases) < 2 {
		return tables, nil
	}
	var out []SourceTable
	for i := 0; ; i++ {
		before := len(out)
		for _, d := range databases {
			if i < len(of[d]) {
				out = append(out, of[d][i])
			}
		}
		if len(out) == before {
			return out, nil
		}
	}
}

// in has a runner reach one of a source's databases, or the one the source's settings lead to when it is empty.
func in(database string, runner sourceRunner) {
	if local, ok := runner.(localRunner); ok && database != "" {
		// Its own, as runnerFor copies it
		local.config["query_database"] = database
	}
}

// MayCheck reports whether an asset is a table that TablesToCheck could list for a source, which one in a database its queries never reach or a partition is not.
func (s *service) MayCheck(ctx context.Context, sourceName, assetID string) (bool, error) {
	source, _, err := s.checkedSource(ctx, sourceName)
	if errors.Is(err, ErrCheckOff) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	tables, err := s.sourceTables(ctx, nil, source.Name, SourceTablesFilter{AssetID: assetID, Limit: 1, ByWorth: true, EveryDatabase: true})
	return len(tables) > 0 && tables[0].Type == "Table" && strings.HasPrefix(tables[0].SampleStatement, "SELECT *\nFROM "), err
}

func (s *service) RunCheck(ctx context.Context, sourceName, statement string, maxRows int64, budget *int64, tables ...CheckTable) (result *QueryResult, err error) {
	logged := ""
	defer fault.Caught(fault.About{"source": sourceName}, "A check of a table failed", func() {
		if result, err = nil, fault.Err; logged != "" {
			err = RanError{fault.Err}
			msg := fault.Err.Error()
			s.complete(ctx, logged, QueryOutcome{Status: StatusFailed, Error: &msg})
		}
	})
	source, dialect, err := s.checkedSource(ctx, sourceName)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(tables, func(t CheckTable) bool { return t.Database != tables[0].Database }) {
		return nil, fmt.Errorf("%w: its tables are in different databases", ErrCheckRefused)
	}
	statement = dialect.note + statement
	if err := sqlguard.CheckReadOnly(statement); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCheckRefused, err)
	}
	runner, err := s.runnerFor(ctx, source)
	if err != nil {
		return nil, err
	}
	if len(tables) > 0 {
		in(tables[0].Database, runner)
	}
	req := pluginsdk.QueryRequest{Statement: statement, MaxRows: maxRows + 1, Identity: PrincipalMarmot}

	planCtx, cancelPlan := context.WithTimeout(ctx, checkTimeout)
	defer cancelPlan()
	plan, err := runner.plan(planCtx, OriginTableCheck, req)
	switch {
	case err != nil && ctx.Err() != nil:
		return nil, ctx.Err()
	case status.Code(err) == codes.Aborted:
		return nil, busyWith(source)
	case err != nil && failureReason(err) == ReasonSourceError:
		return nil, fmt.Errorf("%w: %s", ErrCheckFailed, checkMessage(err, planStates))
	case err != nil:
		return nil, ErrCheckUnplanned
	case plan == nil || plan.Incomplete || len(plan.ReferencedMRNs) == 0:
		return nil, fmt.Errorf("%w: its plan does not name its table", ErrCheckRefused)
	}
	read, err := s.assets.GetByMRNs(ctx, plan.ReferencedMRNs)
	if err != nil {
		return nil, fmt.Errorf("reading the table of a check: %w", err)
	}
	named := map[string]bool{}
	for _, id := range plan.ReferencedMRNs {
		a := read[id]
		i := slices.IndexFunc(tables, func(t CheckTable) bool {
			return a != nil && (a.ID == t.AssetID || a.MRN != nil && slices.Contains(t.Partitions, *a.MRN))
		})
		if i < 0 {
			return nil, fmt.Errorf("%w: its plan names another table", ErrCheckRefused)
		}
		named[tables[i].AssetID] = true
	}
	if slices.ContainsFunc(tables, func(t CheckTable) bool { return !named[t.AssetID] }) {
		return nil, fmt.Errorf("%w: its plan does not name every table", ErrCheckRefused)
	}
	for _, t := range tables {
		if t.Within > 0 && (plan.EstimatedBytes <= 0 || plan.EstimatedBytes > t.Within) {
			return nil, ErrCheckTooLarge
		}
	}
	var cost int64
	if dialect.bills {
		if cost, err = costOf(plan, *budget, tables); err != nil {
			return nil, err
		}
		if local, ok := runner.(localRunner); ok {
			// Its own, as runnerFor copies it
			local.config[dialect.limit] = lower(local.config[dialect.limit], cost)
		}
	}

	result, err = s.runOwn(ctx, source, runner, req, maxRows, ownRun{mrns: plan.ReferencedMRNs, bills: dialect.bills, cost: cost, budget: budget, say: func(err error) string { return checkMessage(err, runStates) }}, &logged)
	if err != nil && logged != "" {
		err = RanError{err}
	}
	return result, err
}

// RanError is what went wrong with a check whose statement was sent to its source, which may have read some of the table. An error without it came before that.
type RanError struct{ Err error }

func (e RanError) Error() string { return e.Err.Error() }
func (e RanError) Unwrap() error { return e.Err }

// ownRun is what is known of a statement Marmot wrote before it runs.
type ownRun struct {
	// mrns are the tables it reads.
	mrns []string
	// cost is what it may read of a source that bills by use, which is taken from budget.
	bills  bool
	cost   int64
	budget *int64
	// say is what the query log keeps of an error.
	say func(error) string
}

// runOwn runs a statement Marmot wrote and logs it as such. What may run is up to its callers. logged becomes its ID in the log.
func (s *service) runOwn(ctx context.Context, source *Source, runner sourceRunner, req pluginsdk.QueryRequest, maxRows int64, own ownRun, logged *string) (*QueryResult, error) {
	origin, agent := OriginTableCheck, "Marmot"
	record := &Query{
		PrincipalType: PrincipalMarmot, PrincipalID: PrincipalMarmot, AuditSubject: PrincipalMarmot, Client: PrincipalMarmot, Agent: &agent, Origin: &origin,
		SourceID: &source.ID, SourceName: source.Name, Statement: req.Statement, ReferencedMRNs: own.mrns,
		Decision: DecisionAllowed, Status: StatusRunning, OutcomeReason: ReasonPolicy, MayRead: own.cost,
	}
	if own.bills {
		within, err := s.repo.CreateCheck(ctx, record, CheckBudget)
		if err != nil {
			return nil, err
		}
		if !within {
			return nil, ErrCheckBudget
		}
		*own.budget -= own.cost
	} else if err := s.repo.CreateQuery(ctx, record); err != nil {
		return nil, err
	}
	*logged = record.ID
	timeoutCtx, cancelTimeout := context.WithTimeout(ctx, checkTimeout)
	defer cancelTimeout()
	queryCtx, cancel := context.WithCancelCause(timeoutCtx)
	defer cancel(nil)
	progress := s.running.add(record.ID, cancel)
	defer s.running.remove(record.ID)

	result, _, err := s.execute(queryCtx, runner, record.ID, OriginTableCheck, req, maxRows, progress)
	if err != nil {
		if cancelled := errors.Is(context.Cause(queryCtx), errCancelled); cancelled || ctx.Err() != nil {
			s.complete(ctx, record.ID, QueryOutcome{Status: StatusCancelled, Reason: ReasonCancelled})
			if cancelled {
				// Somebody found that it took too much of their database
				return nil, fmt.Errorf("%w: it was cancelled", ErrCheckTimeout)
			}
			return nil, ctx.Err()
		}
		msg := own.say(err)
		// A source may report the end of its time as an error of its own
		timedOut := failureReason(err) == ReasonTimeout || queryCtx.Err() != nil
		reason := failureReason(err)
		if timedOut {
			reason = ReasonTimeout
		}
		s.complete(ctx, record.ID, QueryOutcome{Status: StatusFailed, Reason: reason, Error: &msg})
		if timedOut {
			return nil, ErrCheckTimeout
		}
		if status.Code(err) == codes.Aborted {
			return nil, busyWith(source)
		}
		return nil, fmt.Errorf("%w: %s", ErrCheckFailed, msg)
	}
	s.complete(ctx, record.ID, QueryOutcome{Status: StatusCompleted, RowsReturned: &result.RowCount, Truncated: result.Truncated})
	result.QueryID, result.ReferencedMRNs = record.ID, own.mrns
	return result, nil
}

var (
	sqlState = regexp.MustCompile(`\(SQLSTATE ([0-9A-Z]{5})\)`)
	// planStates begin the SQLSTATEs whose messages name tables, columns and limits, and runStates those that do so also of a statement that reads rows. The others may quote what a row holds, as in invalid input syntax for type numeric: "1 High Street".
	planStates = strings.Fields("08 25 28 3D 3F 42 53 54 55 57 58")
	runStates  = strings.Fields("08 25 28 42501 53 55 57")
)

// busyWith is what a source means by a statement it gave up for what another program does.
func busyWith(source *Source) error {
	if checkDialects[source.PluginID].file {
		return ErrCheckBusy
	}
	return ErrCheckTableBusy
}

// checkMessage is pluginMessage without what a row holds, as nobody asked for the statement and its values are kept nowhere.
func checkMessage(err error, plain []string) string {
	msg := pluginMessage(err)
	// The database's own stands last, after anything it quotes
	all := sqlState.FindAllStringSubmatch(msg, -1)
	if len(all) == 0 {
		return msg
	}
	last := all[len(all)-1]
	if slices.ContainsFunc(plain, func(p string) bool { return strings.HasPrefix(last[1], p) }) {
		return msg
	}
	return "the database stopped with an error " + last[0]
}

// costOf is the most a statement may read of a source that bills by use, in whole megabytes as they are billed, or an error when that is not known or is more than this run may still read.
func costOf(plan *pluginsdk.QueryPlan, budget int64, tables []CheckTable) (int64, error) {
	// BigQuery says 0 of a table with row access policies, and also of one without rows
	if plan.EstimatedBytes <= 0 && slices.ContainsFunc(tables, func(t CheckTable) bool { return t.RowCount == nil || *t.RowCount > 0 }) {
		return 0, ErrCheckCost
	}
	if plan.EstimatedBytes > CheckBudget {
		return 0, ErrCheckTooLarge
	}
	const mb = 1 << 20
	cost := max((plan.EstimatedBytes+mb-1)/mb*mb, minBilled)
	if cost > budget {
		return 0, ErrCheckBudget
	}
	return cost, nil
}

// lower is most, or what a source's settings already allow when that is less.
func lower(set any, most int64) int64 {
	n, err := strconv.ParseFloat(fmt.Sprint(set), 64)
	if err != nil || n < 1 || n >= float64(most) {
		return most
	}
	return int64(n)
}
