package tablefacts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/background"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/joinfinder"
	"github.com/marmotdata/marmot/internal/core/joinwitness"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/sqlwitness"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/plugin"
)

// Bounds on what one pipeline run makes Marmot ask of its source. Statements run one after another, each for 10 seconds at most (see dataquery.RunCheck).
const (
	maxTablesARun = 20
	// maxTables is how many tables of a source are measured in all.
	maxTables  = 200
	maxRunTime = 5 * time.Minute
	// maxTableRows is the most rows a table may be catalogued with to be read. Of a larger one only the ends of its periods are, where an index has them.
	maxTableRows = 5_000_000
	// indexBytes is the most a source may say it reads for the two ends of an index, with one in each of a few thousand partitions. It is less than one column of the smallest table that is too large to be read.
	indexBytes = 32 << 20
	// minAge is how long a measurement stands before another run replaces it, since a pipeline may run every few minutes. It is less than a day, so that a daily run that ends a little sooner is not passed over.
	minAge = 20 * time.Hour
	// unusedAge is the same for a table nobody queries.
	unusedAge = 30 * 24 * time.Hour
	// maxFailures is how many tables in a row may fail before the source is left alone until its next run.
	maxFailures = 3
)

// Catalog reads the assets that are measured.
type Catalog interface {
	Assets
	Get(ctx context.Context, id string) (*asset.Asset, error)
}

// Checker measures the tables of a source, those people query first, and then looks for joins between them, after a pipeline run that ended well, for the sources where that is switched on. One source is measured at a time on each server, and never by two servers at once.
type Checker struct {
	db      *pgxpool.Pool
	store   store
	reader  *Reader
	checks  dataquery.Checks
	catalog Catalog
	marks   Marks
	judge   sensitivity.Classifier
	seen    func(context.Context, []sqlwitness.Table) ([]joinfinder.Seen, error)
	now     func() time.Time
	// lag is how long the counters of a source may take to have Marmot's own scans in them.
	lag time.Duration
	// pause is how long joins that were found wait to be kept together, by how long that took the last time.
	pause func(took time.Duration) time.Duration
	// doing is what is being counted at this moment, or nil.
	doing atomic.Pointer[Doing]

	mu      sync.Mutex
	waiting []string
	wake    chan struct{}
	stop    context.CancelFunc
	done    chan struct{}
}

func NewChecker(db *pgxpool.Pool, checks dataquery.Checks, catalog Catalog, marks Marks, judge sensitivity.Classifier) *Checker {
	c := &Checker{db: db, store: store{db}, reader: NewReader(db, catalog, marks, judge), checks: checks, catalog: catalog, marks: marks, judge: judge, seen: joinwitness.New(db).JoinsSeen, now: time.Now, lag: maxLag, pause: stepPause, wake: make(chan struct{}, 1)}
	c.reader.now = func() time.Time { return c.now() }
	return c
}

// IngestionFinished has the source of a run that ended well measured. It implements runs.FinishObserver.
func (c *Checker) IngestionFinished(_ context.Context, run *plugin.Run) {
	if run == nil || run.Status != plugin.StatusCompleted || run.PipelineName == "" {
		return
	}
	c.mu.Lock()
	if !slices.Contains(c.waiting, run.PipelineName) {
		c.waiting = append(c.waiting, run.PipelineName)
	}
	c.mu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Start measures what runs from now on ask for, until Stop.
func (c *Checker) Start(ctx context.Context) {
	ctx, c.stop = context.WithCancel(ctx)
	c.done = make(chan struct{})
	go func() {
		defer close(c.done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-c.wake:
			}
			for {
				source := c.next()
				if source == "" || ctx.Err() != nil {
					break
				}
				if err := c.checkSafely(ctx, source); err != nil && ctx.Err() == nil {
					log.Warn().Err(err).Str("source", source).Msg("Marmot could not check the tables of a source")
				}
			}
		}
	}()
}

// Stop ends what is under way and waits for it.
func (c *Checker) Stop() {
	if c == nil || c.stop == nil {
		return
	}
	c.stop()
	<-c.done
}

func (c *Checker) next() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.waiting) == 0 {
		return ""
	}
	source := c.waiting[0]
	c.waiting = c.waiting[1:]
	return source
}

// checkSafely keeps a panic in one check, of a driver for example, from taking the server down.
func (c *Checker) checkSafely(ctx context.Context, source string) error {
	return fault.Try(fault.About{"source": source}, "Checking the tables of a source failed", func() error { return c.Check(ctx, source) })
}

// Check measures the tables of one source that are due, within the bounds of one pipeline run.
func (c *Checker) Check(ctx context.Context, source string) error {
	// Asked first and without a lock, as most sources are not switched on
	tables, quote, err := c.checks.TablesToCheck(ctx, source)
	if err := c.store.expire(ctx, c.now().Add(-toldAge)); err != nil {
		return err
	}
	if errors.Is(err, dataquery.ErrCheckOff) {
		return c.store.forgetSource(ctx, source)
	}
	if err != nil {
		return err
	}
	conn, err := c.db.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	lock := background.GenerateLockID("table_facts:" + source)
	var mine bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", lock).Scan(&mine); err != nil || !mine {
		return err
	}
	defer func() {
		unlock, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(unlock, "SELECT pg_advisory_unlock($1)", lock); err != nil {
			log.Warn().Err(err).Str("source", source).Msg("Could not release the lock on a source's checks")
		}
	}()
	run, cancel := context.WithTimeout(ctx, maxRunTime)
	defer cancel()
	if err := c.tidy(run, source); err != nil {
		return err
	}
	asks := &sourceRun{checks: c.checks, source: source, quote: quote, budget: dataquery.CheckBudget}
	scans, err := c.scanning(run, source, tables)
	if err != nil {
		return err
	}
	if scans != nil {
		asks.checks = scans
	}
	counted := c.countingNow(ctx, conn, source)
	err = fault.Try(fault.About{"source": source}, "Checking the tables of a source failed", func() error {
		defer counted()
		if scans != nil && len(scans.uses.of) > 0 {
			counts, end := context.WithTimeout(run, maxCountTime)
			defer end()
			asks.byUse = true
			if err := c.checkByUse(counts, asks, scans, tables); err != nil {
				return err
			}
		} else if err := c.checkAll(run, asks, tables); err != nil {
			return err
		}
		return c.findJoins(run, asks, tables)
	})
	if scans != nil {
		scans.close(ctx)
	}
	// Switched off meanwhile, it may have been kept after everything else was deleted
	after, cancelAfter := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancelAfter()
	if _, _, off := c.checks.TablesToCheck(after, source); errors.Is(off, dataquery.ErrCheckOff) {
		return c.store.forgetSource(after, source)
	}
	return err
}

// tidy deletes what may no longer be told, also of tables nobody opens.
func (c *Checker) tidy(ctx context.Context, source string) error {
	ids, err := c.store.measured(ctx, source)
	if err != nil {
		return err
	}
	for _, id := range ids {
		a, err := c.catalog.Get(ctx, id)
		if errors.Is(err, asset.ErrAssetNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("reading a measured table: %w", err)
		}
		err = fault.Try(fault.About{"source": source, "asset_id": id}, "Tidying what was measured of a table failed", func() error {
			_, err := c.reader.Of(ctx, a)
			return err
		})
		if err != nil && !errors.Is(err, fault.Err) {
			return err
		}
	}
	return nil
}

func (c *Checker) checkAll(ctx context.Context, run *sourceRun, tables []dataquery.CheckTable) error {
	ids := make([]string, len(tables))
	for i, t := range tables {
		ids[i] = t.AssetID
	}
	looks, err := c.store.looks(ctx, run.source, ids)
	if err != nil {
		return err
	}
	r := &round{}
	// Those that may not be read leave their places to others
	var open []candidate
	for _, t := range tables {
		if len(open) == maxTables || ctx.Err() != nil {
			break
		}
		o, err := c.candidate(ctx, run, t)
		if err != nil {
			return err
		}
		if o != nil {
			open = append(open, *o)
		}
	}
	// The one looked at longest ago goes first and among those never looked at the most used, so that each has its turn and none that fails is in the way of the rest
	slices.SortStableFunc(open, func(a, b candidate) int { return looks[a.AssetID].at.Compare(looks[b.AssetID].at) })
	for _, t := range open {
		if r.done == maxTablesARun || len(r.failed) == maxFailures || ctx.Err() != nil {
			break
		}
		before, seen := looks[t.AssetID]
		again := minAge
		if t.Queries == 0 && before.counted.Why == "" && !before.counted.Unfinished {
			again = unusedAge
		}
		if seen && c.now().Sub(before.at) < again {
			continue
		}
		if end, err := c.measure(ctx, run, r, t, before, seen); end || err != nil {
			return err
		}
	}
	return nil
}

// round is what came of the tables of a run so far.
type round struct {
	// failed are the tables whose statements the source refused, which says nothing of them until it answers for another
	failed       []looked
	done, unkept int
}

// candidate reads what is known of a table, or gives nil for one that is not to be measured.
func (c *Checker) candidate(ctx context.Context, run *sourceRun, t dataquery.CheckTable) (o *candidate, err error) {
	large := t.RowCount != nil && *t.RowCount > maxTableRows
	a, err := c.catalog.Get(ctx, t.AssetID)
	if errors.Is(err, asset.ErrAssetNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading a table to check: %w", err)
	}
	// One table that Marmot breaks on leaves the others theirs
	err = fault.Try(fault.About{"source": run.source, "table": t.MRN}, "Reading what is known of a table failed", func() error {
		about, err := c.reader.describe(ctx, a)
		if err != nil {
			return err
		}
		if columns := measurable(a, about); len(columns) > 0 && (!large || len(periodColumns(columns)) > 0) {
			o = &candidate{CheckTable: t, columns: columns, facts: Of(a.Providers, a.Schema, a.Metadata), floor: floorOf(about), about: about, large: large}
		}
		return nil
	})
	if errors.Is(err, fault.Err) {
		return nil, nil
	}
	return o, err
}

// measure looks at one table and keeps what came of it. It reports whether the source is to be left alone.
func (c *Checker) measure(ctx context.Context, run *sourceRun, r *round, t candidate, before fact, seen bool) (end bool, err error) {
	c.at(run.source, false, t.CheckTable)
	defer c.at(run.source, false)
	var l looked
	err = fault.Try(fault.About{"source": run.source, "table": t.MRN}, "Measuring a table failed", func() (err error) {
		l, err = c.look(ctx, run, t, before, seen)
		return err
	})
	if errors.Is(err, fault.Err) {
		// What was known of its columns stays, and it has its turn after the others
		l, err = looked{table: t.AssetID, counted: before.counted}, nil
		l.counted.Why, l.counted.Settled = brokeInMarmot, false
	}
	if err != nil {
		return false, err
	}
	if l.stop && l.untouched {
		return true, nil
	}
	busy := l.busy && run.byUse
	if busy {
		// It has had its turn, so that whoever holds many tables keeps no others waiting, and what is known of it stays
		l = looked{table: t.AssetID, counted: before.counted}
		l.counted.Unfinished, l.counted.Settled = true, false
	}
	if l.untouched && !l.later {
		return false, nil
	}
	r.done++
	if l.later {
		return false, nil
	}
	// What was measured is kept also when the time of the run is over
	if err := c.keep(ctx, run.source, t.AssetID, l.counted.Why == "" && !busy, append(l.facts, l.fact(c.now()))...); err != nil {
		log.Warn().Err(err).Str("source", run.source).Str("table", t.MRN).Msg("Could not keep what was measured of a table")
		// It is not the first to be read the next time, which may go better
		l.counted.Why = whyNotKept
		if err := c.keep(ctx, run.source, t.AssetID, false, l.fact(c.now())); err != nil {
			if r.unkept++; r.unkept == maxFailures {
				return false, fmt.Errorf("keeping what was measured of tables: %w", err)
			}
		}
	}
	switch {
	case l.stop:
		return true, nil
	case l.refused:
		r.failed = append(r.failed, l)
	case l.answered:
		for _, f := range r.failed {
			f.counted.Settled = true
			if err := c.keep(ctx, run.source, f.table, false, f.fact(c.now())); err != nil {
				return false, fmt.Errorf("keeping that a table could not be measured: %w", err)
			}
		}
		r.failed = nil
	}
	return false, nil
}

func (c *Checker) keep(ctx context.Context, source, assetID string, all bool, facts ...fact) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return c.store.save(ctx, source, assetID, all, facts...)
}

// brokeInMarmot is why a table has no measurement when Marmot broke on it.
const brokeInMarmot = "something went wrong inside Marmot"

// candidate is a table that may be measured.
type candidate struct {
	dataquery.CheckTable
	columns []asset.SchemaColumn
	// facts are what the source says of its keys.
	facts Table
	// numbers are those of its columns that can be summed.
	numbers []asset.SchemaColumn
	// floor is how many rows must share a value.
	floor int64
	about *table
	// large is set for a table with too many rows to be read.
	large bool
}

// looked is what came of looking at one table.
type looked struct {
	table   string
	facts   []fact
	counted counted
	// untouched means nothing was asked of the source, answered that it gave a result, refused that it reported an error, later that it has to wait for another run and stop that the source is to be left alone.
	untouched, answered, refused, later, stop bool
	// ended means that nothing more is asked of the table.
	ended bool
	// notRun means the last statement was not one that may be run.
	notRun bool
	// busy means that somebody is changing the table, so that it is left as it was for the next run.
	busy bool
}

func (l looked) fact(at time.Time) fact {
	return fact{kind: kindLook, counted: l.counted, at: at}
}

// look measures one table: how many rows have no value in each column, by one statement, then what each category column holds. before is the last look at it.
func (c *Checker) look(ctx context.Context, run *sourceRun, t candidate, before fact, seen bool) (looked, error) {
	l := looked{table: t.AssetID}
	columns, floor := t.columns, t.floor
	t.numbers = numbers(columns, t.facts, t.about)
	l.counted.Schema = fingerprint(columns)
	same := seen && before.counted.Schema == l.counted.Schema && c.now().Sub(before.at) < maxAge
	if same && before.counted.Settled {
		l.untouched = true
		return l, nil
	}

	origin := func(statement string, results []string) sensitivity.Origin {
		return sensitivity.Origin{Kind: sensitivity.Rows, Source: run.source, Statement: statement, Columns: results, MRNs: []string{t.MRN}}
	}
	var spans []asset.SchemaColumn
	counting := func(cols []asset.SchemaColumn) (string, []string) {
		statement, results := "SELECT count(*)", []string{"count"}
		for _, col := range cols {
			statement += ", count(" + run.quote(col.Name) + ")"
			results = append(results, "count")
		}
		// The ends of a period come with the scan that counts
		for _, col := range spans {
			statement += ", min(" + run.quote(col.Name) + "), max(" + run.quote(col.Name) + ")"
			results = append(results, col.Name, col.Name)
		}
		return statement + " FROM " + t.From, results
	}
	mayCount := func(cols ...asset.SchemaColumn) bool {
		return c.judge.Classify(ctx, origin(counting(cols))).Class == sensitivity.Clean
	}
	asked, asking := false, ctx
	if run.byUse {
		var end context.CancelFunc
		asking, end = context.WithTimeout(ctx, maxTableTime)
		defer end()
	}
	// ask runs a statement when the gate takes its result for harmless, and turns what went wrong into what is known of the table
	ask := func(statement string, results []string, most int64) (*dataquery.QueryResult, bool, error) {
		if c.judge.Classify(ctx, origin(statement, results)).Class != sensitivity.Clean {
			l.counted.Why, l.untouched = "not known to be harmless", true
			return nil, false, nil
		}
		asked = true
		res, err := run.checks.RunCheck(asking, run.source, statement, most, &run.budget, t.CheckTable)
		switch {
		case err == nil:
			l.answered = true
			return res, true, nil
		case errors.Is(err, dataquery.ErrCheckOff), errors.Is(err, dataquery.ErrCheckBusy), ctx.Err() != nil:
			// Nothing of this table is kept, so what was there stays and it has its turn first the next time
			l.untouched, l.stop = true, true
			return nil, false, nil
		case errors.Is(err, dataquery.ErrCheckTableBusy):
			l.untouched, l.busy = true, true
			return nil, false, nil
		case errors.Is(err, dataquery.ErrCheckUnplanned):
			l.counted.Why, l.ended, l.stop = "the source did not answer in time", true, !run.byUse
		case errors.Is(err, dataquery.ErrCheckTimeout), asking.Err() != nil:
			// One slow table is enough for one run
			l.counted.Why, l.counted.Settled, l.ended, l.stop = whySlow, true, true, !run.byUse
		case errors.Is(err, dataquery.ErrCheckRefused):
			// A partition made since the last pipeline run is not in the catalogue yet
			l.counted.Why, l.counted.Settled, l.notRun = "not run", len(t.Partitions) == 0, true
		case errors.Is(err, dataquery.ErrCheckBudget):
			l.counted.Why, l.later = whyLeftOver, true
		case errors.Is(err, dataquery.ErrCheckCost):
			l.counted.Why, l.counted.Settled = "its cost is not known", true
		case errors.Is(err, dataquery.ErrCheckTooLarge):
			l.counted.Why, l.counted.Settled = whyLarge, true
		case errors.Is(err, dataquery.ErrCheckFailed):
			l.counted.Why, l.refused = "the source reported an error", true
		case errors.Is(err, fault.Err):
			l.counted.Why = brokeInMarmot
		default:
			return nil, false, err
		}
		log.Debug().Err(err).Str("source", run.source).Str("table", t.MRN).Msg("A check of a table gave no result")
		return nil, false, nil
	}

	at := c.now()
	if since := before.counted.SkipSince; same && since != nil && at.Sub(*since) < maxAge {
		l.counted.Skip, l.counted.SkipSince = slices.Clone(before.counted.Skip), since
	}
	skip := func(column string) {
		if l.counted.SkipSince == nil {
			l.counted.SkipSince = &at
		}
		l.counted.Skip = append(l.counted.Skip, column)
	}
	text := t.Plugin == "sqlite"
	// listing is a statement for the values of a column, with what they add up to in each period where cal has any
	listing := func(col asset.SchemaColumn, cal calendar, where string) (string, []string, int64) {
		quoted := run.quote(col.Name)
		if cal.by == "" {
			return fmt.Sprintf("SELECT %s, count(*) FROM %s GROUP BY %s LIMIT %d", quoted, t.From, quoted, maxKinds+2), []string{col.Name, "count"}, maxKinds + 2
		}
		statement, results := "SELECT "+quoted+", "+cal.by+", count(*)", []string{col.Name, "period", "count"}
		for _, n := range t.numbers {
			statement += ", sum(" + run.quote(n.Name) + ")"
			results = append(results, "sum")
		}
		// One more period has the rows of none, and one at each end those that are not whole
		most := int64(cal.compared()+2) * int64(cal.most+3)
		return fmt.Sprintf("%s FROM %s%s GROUP BY %s, %s LIMIT %d", statement, t.From, where, quoted, cal.by, most), results, most
	}
	// chosen are the columns to compare beside some that are listed, by how many values they have in the first rows
	chosen := func(besides []asset.SchemaColumn, cal calendar, where string) ([]asset.SchemaColumn, error) {
		looked := slices.DeleteFunc(unlisted(columns, besides, t.facts, t.about), func(c asset.SchemaColumn) bool {
			return slices.Contains(l.counted.Skip, c.Name) || !mayCount(c)
		})
		if t.Plugin == "bigquery" {
			// A LIMIT spares it nothing: each column is read whole
			looked = looked[:min(len(looked), 3)]
		}
		if len(looked) == 0 {
			return nil, nil
		}
		var each, names, results []string
		for _, c := range looked {
			names = append(names, run.quote(c.Name))
			each = append(each, "count(DISTINCT "+run.quote(c.Name)+")")
			results = append(results, "count")
		}
		before := l
		res, ok, err := ask(fmt.Sprintf("SELECT %s FROM (SELECT %s FROM %s%s LIMIT %d) AS first_rows", strings.Join(each, ", "), strings.Join(names, ", "), t.From, where, headRows), results, 1)
		if err != nil {
			return nil, err
		}
		if !ok && !l.busy && (!l.stop || !l.untouched) {
			// Nothing hangs on it but the choice
			later := l.later
			before.ended, before.stop = l.ended, l.stop
			l = before
			if later || l.stop || l.ended {
				l.counted.Unfinished = true
				return nil, nil
			}
			for _, c := range looked {
				skip(c.Name)
			}
			return nil, nil
		}
		if !ok || len(res.Rows) != 1 || len(res.Rows[0]) != len(looked) {
			return nil, nil
		}
		return kindly(looked, res.Rows[0], cal.compared()), nil
	}
	// repeated is what the values of a column that may be told add up to alike
	repeated := func(col asset.SchemaColumn, listed fact, by map[string]*sums, cal calendar, statement string, id string) bool {
		found := repeats(col.Name, by, listed.counted.Values, t.numbers, cal)
		if len(found) == 0 {
			return false
		}
		f := fact{column: col.Name, kind: kindRepeats, columnType: col.Type, counted: counted{Repeats: found, Types: map[string]string{cal.column.Name: cal.column.Type}}, source: run.source, statement: statement, queryID: &id, at: at}
		for _, n := range t.numbers {
			f.counted.Types[n.Name] = n.Type
		}
		l.facts = append(l.facts, f)
		return true
	}
	if t.large {
		t.Within = indexBytes
		for _, col := range periodColumns(columns) {
			quoted := run.quote(col.Name)
			statement := "SELECT min(" + quoted + "), max(" + quoted + ") FROM " + t.From
			res, ok, err := ask(statement, []string{col.Name, col.Name}, 1)
			switch {
			case err != nil:
				return l, err
			case !ok && l.counted.Why == whyLarge:
				// Without an index it would be a scan of its own
				l.counted.Why, l.counted.Settled = "", false
				continue
			case !ok && l.untouched && !l.stop && !l.busy:
				l.counted.Why, l.untouched = "", false
				continue
			case !ok:
				return l, nil
			}
			if len(res.Rows) != 1 || len(res.Rows[0]) != 2 {
				continue
			}
			if first, last, ok := spanOf(col.Name, res.Rows[0][0], res.Rows[0][1], at); ok {
				l.facts = append(l.facts, fact{column: col.Name, kind: kindCounts, columnType: col.Type, counted: counted{First: first, Last: last}, source: run.source, statement: statement, queryID: &res.QueryID, at: at})
			}
		}
		if len(l.facts) == 0 {
			l.counted.Why, l.counted.Settled = whyLarge, true
			l.untouched = !asked
			return l, nil
		}
		kinds := categories(columns)
		cal, ok := calendarIn(l.facts, columns, run.quote, at, text)
		if ok && len(t.numbers) > 0 && !slices.Contains(l.counted.Skip, noSums) {
			t.Within = readBytes
			counted := l.counted
			cal, where := cal.latestOf(run.quote(cal.column.Name))
			if len(kinds) == 0 {
				var err error
				if kinds, err = chosen(nil, cal, where); err != nil {
					return l, err
				}
			}
			if len(kinds) == 0 {
				if !l.busy {
					l.counted, l.refused, l.untouched, l.later = counted, false, false, false
				}
				return l, nil
			}
			col := kinds[0]
			statement, results, most := listing(col, cal, where)
			res, ok, err := ask(statement, results, most)
			if err != nil {
				return l, err
			}
			if ok && !res.Truncated {
				if rows, by, ok := grouped(res.Rows, cal, len(t.numbers), strings.ToLower(col.Type)); ok {
					if f, ok := listedOf(rows, col, floor, cal.compared(), t.about); ok {
						repeated(col, f, by, cal, statement, res.QueryID)
					}
				}
			}
			if !ok && !l.busy {
				// The spans stand. What didn't run for want of an index or of budget isn't tried again before the table changes either
				l.counted, l.refused, l.untouched, l.later = counted, false, false, false
				skip(noSums)
			}
		}
		l.untouched = !asked
		return l, nil
	}
	empties := columns[:0:0]
	for _, col := range columns {
		if (col.Nullable == nil || *col.Nullable) && len(empties) < maxCounted {
			empties = append(empties, col)
		}
	}
	if !slices.Contains(l.counted.Skip, "") {
		if len(empties) > 0 && !mayCount(empties...) && mayCount() {
			// One name the gate cannot read, such as b-status, takes no other column with it
			empties = slices.DeleteFunc(empties, func(col asset.SchemaColumn) bool { return !mayCount(col) })
		}
		for _, col := range periodColumns(columns) {
			if spans = append(spans, col); !mayCount(empties...) {
				spans = spans[:len(spans)-1]
			}
		}
	}
	if len(empties)+len(spans) > 0 && !slices.Contains(l.counted.Skip, "") {
		statement, results := counting(empties)
		res, ok, err := ask(statement, results, 1)
		switch {
		case err != nil:
			return l, err
		case !ok && l.notRun && len(t.Partitions) == 0:
			// ClickHouse answers a count from what it keeps of a table, and its plan then names none
			skip("")
			l.counted.Why, l.counted.Settled, l.notRun = "", false, false
		case !ok:
			return l, nil
		default:
			facts, rows, err := countsOf(res, empties, spans, at)
			if err != nil {
				l.counted.Why, l.counted.Settled = "the source gave no counts", true
				return l, nil
			}
			for _, f := range facts {
				f.source, f.statement, f.queryID, f.at = run.source, statement, &res.QueryID, at
				l.facts = append(l.facts, f)
			}
			if floor == minSharedPeople && rows < floor {
				l.facts, rows = nil, 0
			}
			if rows == 0 || rows > maxTableRows {
				return l, nil
			}
		}
	}
	cal, dated := calendarIn(l.facts, columns, run.quote, at, text)
	kinds := categories(columns)
	summing := func() bool { return dated && len(t.numbers) > 0 && !slices.Contains(l.counted.Skip, noSums) }
	listed := len(kinds)
	for i := 0; ; i++ {
		if i == listed && len(kinds) == listed && summing() && (i == 0 || t.Plugin != "bigquery") {
			more, err := chosen(kinds, cal, "")
			if err != nil {
				return l, err
			}
			if l.busy || l.stop && l.untouched {
				return l, nil
			}
			if t.Plugin == "bigquery" {
				more = more[:min(len(more), 1)]
			}
			kinds = append(kinds, more...)
		}
		// alone is set for a column that is read for its sums and for nothing else
		alone := i >= listed
		if i >= len(kinds) || alone && !summing() || l.ended || l.stop {
			break
		}
		col := kinds[i]
		if slices.Contains(l.counted.Skip, col.Name) {
			continue
		}
		counted, by := l.counted, calendar{}
		// Where each column that is read costs, the sums are read for one list alone
		if summing() && (i == 0 || t.Plugin != "bigquery") {
			by = cal
		}
		statement, results, most := listing(col, by, "")
		res, ok, err := ask(statement, results, most)
		if err == nil && !ok && !alone && by.by != "" && !l.busy && (!l.stop || !l.untouched) {
			// The list goes without the sums, at once where nothing was read for them and in the next run otherwise
			unread := l.untouched || l.notRun || l.later
			slow := l.ended || l.stop
			l.counted = counted
			skip(noSums)
			if !unread {
				l.counted.Unfinished, l.refused = true, false
				if slow {
					break
				}
				continue
			}
			counted, by = l.counted, calendar{}
			l.untouched, l.notRun, l.later = false, false, false
			statement, results, most = listing(col, by, "")
			res, ok, err = ask(statement, results, most)
		}
		if err != nil {
			return l, err
		}
		if !ok {
			if l.busy || l.stop && l.untouched {
				return l, nil
			}
			// What was counted stands
			settled, late, end := l.counted.Settled, l.later, l.stop || l.ended || l.later
			l.counted, l.refused, l.untouched, l.later = counted, false, false, false
			if settled || alone && !late {
				skip(col.Name)
			}
			l.later = late && !l.answered
			if late && l.answered {
				// The count took what the lists need, so the next run goes without it
				skip("")
			}
			if end {
				l.counted.Unfinished = true
				break
			}
			continue
		}
		rows, added := res.Rows, map[string]*sums(nil)
		if by.by != "" {
			if rows, added, ok = grouped(res.Rows, by, len(t.numbers), strings.ToLower(col.Type)); res.Truncated && len(rows) <= by.compared() {
				// Its periods are more than its span says
				skip(noSums)
				l.counted.Unfinished = true
				continue
			}
		}
		f, holds := fact{}, false
		if ok && !res.Truncated {
			f, holds = listedOf(rows, col, floor, by.compared(), t.about)
		}
		if holds && !alone && len(rows) <= maxKinds+1 && len(f.counted.Values)+f.counted.OtherValues <= maxKinds {
			f.source, f.statement, f.queryID, f.at = run.source, statement, &res.QueryID, at
			l.facts = append(l.facts, f)
			if added != nil {
				repeated(col, f, added, by, statement, res.QueryID)
			}
			continue
		}
		if !holds || !repeated(col, f, added, by, statement, res.QueryID) {
			skip(col.Name)
		}
	}
	l.untouched = !asked
	if !l.answered {
		l.counted.Why = "not run"
	}
	return l, nil
}

// sourceRun is what one pipeline run may still ask of its source.
type sourceRun struct {
	checks dataquery.Checks
	source string
	quote  func(string) string
	budget int64
	// byUse is set where the source tells how much each table is used. One that is slow then ends no run, and each has a time of its own.
	byUse bool
}

// fingerprint stands for the columns of a table and their types.
func fingerprint(columns []asset.SchemaColumn) string {
	h := sha256.New()
	for _, c := range columns {
		fmt.Fprintf(h, "%q %q\n", c.Name, c.Type)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

var errNoCounts = errors.New("the result is not one of counts")

// countsOf reads how many rows a table has, in how many each column has no value and what the spans run from and to.
func countsOf(res *dataquery.QueryResult, columns, spans []asset.SchemaColumn, now time.Time) ([]fact, int64, error) {
	if len(res.Rows) != 1 || len(res.Rows[0]) != len(columns)+2*len(spans)+1 {
		return nil, 0, errNoCounts
	}
	rows, ok := number(res.Rows[0][0])
	if !ok || rows < 0 {
		return nil, 0, errNoCounts
	}
	var out []fact
	for i, c := range columns {
		n, ok := number(res.Rows[0][i+1])
		if !ok || n < 0 || n > rows {
			return nil, 0, errNoCounts
		}
		out = append(out, fact{column: c.Name, kind: kindCounts, columnType: c.Type, counted: counted{Rows: rows, Empty: rows - n}})
	}
	for i, c := range spans {
		at := len(columns) + 1 + 2*i
		first, last, ok := spanOf(c.Name, res.Rows[0][at], res.Rows[0][at+1], now)
		if !ok {
			continue
		}
		k := slices.IndexFunc(out, func(f fact) bool { return f.column == c.Name })
		if k < 0 {
			k = len(out)
			out = append(out, fact{column: c.Name, kind: kindCounts, columnType: c.Type, counted: counted{Rows: rows}})
		}
		out[k].counted.First, out[k].counted.Last = first, last
	}
	return out, rows, nil
}

// listedOf is valuesOf without the values that may not be told. most is how many the column may have.
func listedOf(rows [][]any, c asset.SchemaColumn, floor int64, most int, about *table) (fact, bool) {
	f, ok := valuesOf(rows, c, floor, most)
	if ok {
		told := tellable(about, c.Name, f.counted.Values)
		f.counted.Values, f.counted.OtherValues = told, f.counted.OtherValues+len(f.counted.Values)-len(told)
	}
	return f, ok
}

// valuesOf reads what a category column holds, or reports false when it is none.
func valuesOf(rows [][]any, c asset.SchemaColumn, floor int64, most int) (fact, bool) {
	f := fact{column: c.Name, kind: kindValues, columnType: c.Type}
	var groups []Value
	for _, row := range rows {
		if len(row) != 2 {
			return f, false
		}
		n, ok := number(row[1])
		if !ok || n < 1 {
			return f, false
		}
		f.counted.Rows += n
		if row[0] == nil {
			f.counted.Empty += n
			continue
		}
		v, ok := valueOf(row[0], strings.ToLower(c.Type))
		if !ok {
			return f, false
		}
		v.Rows = n
		groups = append(groups, v)
	}
	kept, others, why := keepable(groups, floor, most)
	if floor == minSharedPeople {
		plain := commonValues(c, kept)
		kept, others = plain, others+len(kept)-len(plain)
		if len(kept) == 0 {
			return f, false
		}
	}
	if floor == minSharedPeople && f.counted.Rows < floor {
		return f, false
	}
	f.counted.Values, f.counted.OtherValues = kept, others
	return f, why == ""
}

// valueOf is a cell as a statement writes it.
func valueOf(cell any, kind string) (Value, bool) {
	switch v := cell.(type) {
	case string:
		if blankPadded.MatchString(kind) {
			v = strings.TrimRight(v, " ")
		}
		return Value{Value: v}, true
	case bool, nil:
		return Value{}, false
	default:
		n, ok := number(v)
		return Value{Value: strconv.FormatInt(n, 10), Number: true}, ok
	}
}

// number reads a whole number, which a plugin may send as any kind of number or as text.
func number(cell any) (int64, bool) {
	switch v := cell.(type) {
	case int64:
		return v, true
	case int:
		return int64(v), true
	case int32:
		return int64(v), true
	case uint64:
		return int64(v), v <= math.MaxInt64 //nolint:gosec // G115: false says that it did not fit
	case float64:
		return int64(v), v == math.Trunc(v) && math.Abs(v) < 1<<53
	case string:
		n, err := strconv.ParseInt(v, 10, 64)
		return n, err == nil
	case fmt.Stringer:
		n, err := strconv.ParseInt(v.String(), 10, 64)
		return n, err == nil
	}
	return 0, false
}
