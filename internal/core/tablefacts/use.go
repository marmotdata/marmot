package tablefacts

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/fault"
)

const (
	// maxCountTime is how much of maxRunTime the counts may take where the source tells how much its tables are used, so that the joins have some left.
	maxCountTime = maxRunTime * 4 / 5
	// maxTableTime is how long all statements of one table may take in a run there.
	maxTableTime = 20 * time.Second
	// usedADay is how many scans a day make a table a used one. A backup every night makes one.
	usedADay = 2
	// usedAge is how long a measurement stands of a table that is used at the source and that nobody queries through Marmot.
	usedAge = 7 * 24 * time.Hour
	// halfLife is how long it takes for what a table was used to count half beside what it is used now.
	halfLife = 7 * 24 * time.Hour
	// cleanAge is how long a watch goes on in which Marmot scanned the table in every run. What others read in those minutes is lost, so a job at the hour of the pipeline would never be seen. A pipeline that runs once a week has a day to spare.
	cleanAge = 8 * 24 * time.Hour
	// maxLag is how long a source takes to count a scan at most. It keeps those of the last seconds back.
	maxLag = 12 * time.Second
)

// use is how much a table of a source is used by the source's own counter. Its figures are told nobody and only say which tables are measured first. What is told is in Reads.
type use struct {
	counter int64
	// tuples is how many rows were read by the source's counter, and index how many of the scans were of an index, which is known only during a run.
	tuples, index int64
	// perDay is how many scans there are a day of late.
	perDay float64
	// since is when the watch began that nothing broke, seen how many scans others made from then on, and lastRead the first day of the month of the last of them whose month is certain, with readBefore the one before.
	since                time.Time
	seen                 int64
	lastRead, readBefore *time.Time
	// quiet is until when somebody may have read the table, and quietBefore the last such time before the month that is in.
	quiet, quietBefore time.Time
	// clean is when the counter was last read without Marmot's own scans in between, and wasClean when it was before this run, for a table that the run scans after all.
	clean, wasClean time.Time
	// mark is what the counter is of, with unseenMark behind it where the table could be read without it.
	mark string
}

// unseenMark is kept with a counter whose table could be read without it when it was last looked at. That may have gone on until just before the next reading, whatever that one finds.
const unseenMark = " unseen"

// uses are those of the open tables of a source. A closed or marked table has none.
type uses struct {
	of map[string]use
	at time.Time
	// unsure means that Marmot's own scans may be in what the counters rise by next.
	unsure bool
	// first means that there was no reading before, so that only the counters themselves say something.
	first bool
}

// advanced is what the counters say now of some tables. What they rose by since Marmot last read them is how much others used the tables. A lower one began anew.
//
// own are the tables Marmot scanned itself meanwhile. How often it did cannot be told, as a source may share one statement out over several scans and a join may be thousands, so nothing is credited to them. A read of others in the minutes of a run that measured the same table is not credited, and shows in the rows read, whose number own has where it is known.
func (u uses) advanced(tables []string, counters map[string]dataquery.Scanned, own map[string]int64, now time.Time) uses {
	out := uses{of: map[string]use{}, at: now, first: len(u.of) == 0}
	gone := max(now.Sub(u.at), time.Second)
	keep := math.Exp2(-float64(gone) / float64(halfLife))
	days := float64(gone) / float64(24*time.Hour)
	for _, id := range tables {
		is, counted := counters[id]
		if !counted {
			continue
		}
		before, known := u.of[id]
		next := use{counter: is.Count, tuples: is.Tuples, index: is.Index, perDay: before.perDay, since: now, clean: now, wasClean: now, mark: is.Mark}
		// It may be the next month already where somebody reads it
		next.quiet, next.quietBefore = now.Add(zonesAhead), now.Add(zonesAhead)
		if is.Unseen {
			next.mark += unseenMark
		}
		if !known || u.unsure {
			out.of[id] = next
			continue
		}
		rose := is.Count - before.counter
		read := is.Tuples - before.tuples
		rows, mine := own[id]
		mark, wasUnseen := strings.CutSuffix(before.mark, unseenMark)
		if rose >= 0 && is.Mark == mark && now.Sub(before.clean) <= cleanAge {
			next.since, next.seen, next.lastRead, next.wasClean = before.since, before.seen, before.lastRead, before.clean
			next.readBefore, next.quiet, next.quietBefore = before.readBefore, before.quiet, before.quietBefore
			// Marmot reads whole tables, however many workers share that, and no index
			onlyMine := mine && rows > 0 && read == rows && is.Index == before.index
			if is.Unseen || wasUnseen || (rose > 0 || read != 0) && !onlyMine {
				next.mayHaveBeenRead(u.at, now)
			}
			if mine {
				next.clean = before.wasClean
			}
			if rose > 0 && !mine {
				next.seen = before.seen + rose
				next.wasRead(u.at, now)
			}
		}
		if rose < 0 {
			rose = is.Count
		}
		switch {
		case mine:
		case before.perDay == 0:
			next.perDay = float64(rose) / max(days, 1)
		default:
			next.perDay = before.perDay*keep + float64(rose)/days*(1-keep)
		}
		out.of[id] = next
	}
	return out
}

// scanned stands between a run and its source. It reads the counters before the first statement and after the last, since what Marmot scans itself is nobody's use, and how often a statement scans a table cannot be told from the statement.
type scanned struct {
	dataquery.Checks
	checker *Checker
	scans   dataquery.Scans
	source  string
	uses    uses
	// read means that this run tried to read the counters, opened that it could, and asked that a statement followed.
	read, opened, asked bool
	// own are the tables Marmot scanned in this run, each with how many of its rows it read in all, or unknownRows.
	own map[string]int64
	// rows is how many rows each table that was counted has.
	rows map[string]int64
}

// begin reads the counters, unless that was done, and keeps that Marmot is about to scan tables itself.
func (s *scanned) begin(ctx context.Context) error {
	if s.asked {
		return nil
	}
	if !s.read {
		s.open(ctx)
	}
	if err := s.checker.store.unsure(ctx, s.source); err != nil {
		return err
	}
	s.asked = true
	return nil
}

// RunCheck reads the counters first, where it is the run's first statement.
func (s *scanned) RunCheck(ctx context.Context, source, statement string, maxRows int64, budget *int64, tables ...dataquery.CheckTable) (*dataquery.QueryResult, error) {
	if err := s.begin(ctx); err != nil {
		return nil, err
	}
	res, err := s.Checks.RunCheck(ctx, source, statement, maxRows, budget, tables...)
	if err == nil || errors.As(err, new(dataquery.RanError)) {
		s.count(statement, res, err, tables)
	}
	return res, err
}

// unknownRows is what Marmot read of a table where nobody can tell.
const unknownRows = -1

// count keeps how many rows a statement of Marmot's read. Each reads the whole of its tables once, and one that doesn't is taken for a read of somebody else.
func (s *scanned) count(statement string, res *dataquery.QueryResult, err error, tables []dataquery.CheckTable) {
	if err == nil && len(tables) == 1 && strings.HasPrefix(statement, "SELECT count(*)") && len(res.Rows) == 1 && len(res.Rows[0]) > 0 {
		if n, ok := number(res.Rows[0][0]); ok {
			s.rows[tables[0].AssetID] = n
		}
	}
	for _, t := range tables {
		n, before := s.rows[t.AssetID], s.own[t.AssetID]
		// Of an empty table a read of others shows in nothing
		if err != nil || n <= 0 || before == unknownRows {
			s.own[t.AssetID] = unknownRows
			continue
		}
		s.own[t.AssetID] = before + n
	}
}

// open reads the counters before Marmot asks for anything, and reports whether that went well.
func (s *scanned) open(ctx context.Context) bool {
	s.read = true
	err := fault.Try(fault.About{"source": s.source}, "Reading how much tables are used failed", func() error {
		tables, _, err := s.Checks.TablesToCheck(ctx, s.source)
		if err != nil {
			return err
		}
		open, err := s.checker.open(ctx, tables)
		if err != nil {
			return err
		}
		// One marked or closed since loses its use whether or not the source answers
		if err := s.checker.store.onlyUses(ctx, s.source, open); err != nil {
			return err
		}
		counters, err := s.scans.TableScans(ctx, s.source)
		if errors.Is(err, dataquery.ErrNotCounting) {
			// Reads are lost from now on, so whatever was watched begins anew once it counts again
			return errors.Join(err, s.checker.store.onlyUses(ctx, s.source, nil))
		}
		if err != nil {
			return err
		}
		next := s.uses.advanced(open, counters, nil, s.checker.now())
		if err := s.checker.store.saveUses(ctx, s.source, next); err != nil {
			return err
		}
		s.uses, s.opened = next, true
		return nil
	})
	if err != nil {
		sayUnread(ctx, s.source, err)
	}
	return err == nil
}

// close reads the counters after the last statement, once they have Marmot's own scans in them. What others read meanwhile counts, such as a job that runs every night beside the pipeline. Without it the next reading counts nothing as use.
func (s *scanned) close(ctx context.Context) {
	if !s.asked || !s.opened {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	err := fault.Try(fault.About{"source": s.source}, "Reading how much tables are used failed", func() error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.checker.lag):
		}
		// The first makes the source count what its session still holds back
		if _, err := s.scans.TableScans(ctx, s.source); err != nil {
			return err
		}
		counters, err := s.scans.TableScans(ctx, s.source)
		if err != nil {
			return err
		}
		// Another pipeline of the same database may have scanned tables meanwhile and said so
		stored, err := s.checker.store.uses(ctx, s.source)
		if err != nil {
			return err
		}
		for id, is := range s.uses.of {
			if other := stored.of[id]; is.mark == other.mark {
				is.counter, is.tuples = other.counter, other.tuples
				if other.quiet.After(is.quiet) {
					is.quiet, is.quietBefore = other.quiet, other.quietBefore
				}
				s.uses.of[id] = is
			}
		}
		if err := s.checker.store.tellOthers(ctx, s.source, s.checker.now(), s.uses, counters, s.own); err != nil {
			return err
		}
		return s.checker.store.saveUses(ctx, s.source, s.uses.advanced(slices.Collect(maps.Keys(s.uses.of)), counters, s.own, s.checker.now()))
	})
	if err != nil {
		sayUnread(ctx, s.source, err)
	}
}

func sayUnread(ctx context.Context, source string, err error) {
	if ctx.Err() == nil && !errors.Is(err, dataquery.ErrCheckOff) {
		log.Info().Str("source", source).Msg("Marmot could not read how much the tables of a source are used, so it measures them in the order it knows")
	}
}

// scanning puts scanned between a run and a source that counts scans, or gives nil for any other.
func (c *Checker) scanning(ctx context.Context, source string, tables []dataquery.CheckTable) (*scanned, error) {
	scans, ok := c.checks.(dataquery.Scans)
	if !ok || len(tables) == 0 || !dataquery.CountsScans(tables[0].Plugin) {
		return nil, nil
	}
	before, err := c.store.uses(ctx, source)
	if err != nil {
		return nil, err
	}
	s := &scanned{Checks: c.checks, checker: c, scans: scans, source: source, uses: before, own: map[string]int64{}, rows: map[string]int64{}}
	if c.now().Sub(before.at) >= minAge && !s.open(ctx) {
		// The run is one of a source that counts nothing, but what it scans still has to be known as Marmot's
		s.uses = uses{}
	}
	return s, nil
}

// open lists those of some tables that may be measured by what is known of them.
func (c *Checker) open(ctx context.Context, tables []dataquery.CheckTable) ([]string, error) {
	var out []string
	for some := range slices.Chunk(tables, asset.MaxBatchIDs) {
		ids := make([]string, len(some))
		for i, t := range some {
			ids[i] = t.AssetID
		}
		assets, err := c.catalog.GetByIDs(ctx, ids)
		if err != nil {
			return nil, fmt.Errorf("reading the tables of a source: %w", err)
		}
		about, err := c.reader.describeAll(ctx, assets)
		if err != nil {
			return nil, err
		}
		for _, a := range assets {
			if len(measurable(a, about[a.ID])) > 0 {
				out = append(out, a.ID)
			}
		}
	}
	return out, nil
}

// turn is a table that is due.
type turn struct {
	dataquery.CheckTable
	// waits is since when it does, and used how much it is used.
	waits time.Time
	used  float64
	seen  bool
}

// checkByUse measures the tables of a source that tells how much each is used. Half the time goes to those looked at longest ago whatever their use, so that no table keeps the others waiting however busy, slow or locked it is, and half to the used ones. One that fails has had its turn.
func (c *Checker) checkByUse(ctx context.Context, run *sourceRun, scans *scanned, tables []dataquery.CheckTable) error {
	ids := make([]string, len(tables))
	for i, t := range tables {
		ids[i] = t.AssetID
	}
	looks, err := c.store.looks(ctx, run.source, ids)
	if err != nil {
		return err
	}
	catalogued, err := c.store.catalogued(ctx, ids)
	if err != nil {
		return err
	}
	now, u := c.now(), scans.uses
	left := maxTables
	for _, l := range looks {
		if now.Sub(l.at) < minAge {
			left--
		}
	}
	var oldest, used []turn
	for _, t := range tables {
		is, open := u.of[t.AssetID]
		if !open || t.RowCount != nil && *t.RowCount > maxTableRows {
			continue
		}
		before, seen := looks[t.AssetID]
		again := unusedAge
		switch {
		case t.Queries > 0 || before.counted.Why != "" || before.counted.Unfinished:
			again = minAge
		case is.perDay >= usedADay:
			again = usedAge
		}
		if seen && now.Sub(before.at) < again {
			continue
		}
		w := turn{CheckTable: t, waits: catalogued[t.AssetID], used: is.perDay + float64(t.Queries)/30, seen: seen}
		if seen {
			w.waits = before.at
		}
		if u.first {
			w.used += float64(is.counter)
		}
		oldest = append(oldest, w)
		if t.Queries > 0 || w.used >= usedADay {
			used = append(used, w)
		}
	}
	// Of one day those never looked at go first, and the rest keep the order of their worth
	slices.SortStableFunc(oldest, func(a, b turn) int {
		if c := a.waits.Truncate(24 * time.Hour).Compare(b.waits.Truncate(24 * time.Hour)); c != 0 || a.seen == b.seen {
			return c
		}
		if a.seen {
			return 1
		}
		return -1
	})
	slices.SortStableFunc(used, func(a, b turn) int {
		switch {
		case a.seen && b.seen:
			return a.waits.Compare(b.waits)
		case a.seen:
			return 1
		case b.seen:
			return -1
		case a.used > b.used:
			return -1
		case a.used < b.used:
			return 1
		}
		return 0
	})
	halves, spent, turns, had := [2][]turn{oldest, used}, [2]time.Duration{}, [2]int{}, map[string]bool{}
	r := &round{}
	for r.done < left && ctx.Err() == nil {
		begun := c.now()
		if begun.Sub(now) >= maxCountTime {
			break
		}
		half := 0
		for i := range halves {
			halves[i] = slices.DeleteFunc(halves[i], func(t turn) bool { return had[t.AssetID] })
		}
		if len(halves[0]) == 0 || len(halves[1]) > 0 && (spent[1] < spent[0] || spent[1] == spent[0] && turns[1] <= turns[0]) {
			half = 1
		}
		if len(halves[half]) == 0 {
			break
		}
		t := halves[half][0]
		had[t.AssetID] = true
		turns[half]++
		o, err := c.candidate(ctx, run, t.CheckTable)
		if err != nil {
			return err
		}
		if o == nil {
			continue
		}
		// Not within the time of a table
		if err := scans.begin(ctx); err != nil {
			return err
		}
		before, seen := looks[t.AssetID]
		if end, err := c.measure(ctx, run, r, *o, before, seen); end || err != nil {
			if ctx.Err() != nil {
				// The time is over and the next run goes on from here
				return nil
			}
			return err
		}
		spent[half] += c.now().Sub(begun)
	}
	return nil
}

// catalogued is when each of some tables came into the catalogue.
func (s store) catalogued(ctx context.Context, assetIDs []string) (map[string]time.Time, error) {
	rows, err := s.db.Query(ctx, `SELECT id, created_at FROM assets WHERE id = ANY($1)`, assetIDs)
	if err != nil {
		return nil, fmt.Errorf("reading when tables were catalogued: %w", err)
	}
	out := map[string]time.Time{}
	var id string
	var at time.Time
	_, err = pgx.ForEachRow(rows, []any{&id, &at}, func() error { out[id] = at; return nil })
	return out, err
}

// uses is what was last read of a source.
func (s store) uses(ctx context.Context, source string) (uses, error) {
	out := uses{of: map[string]use{}}
	rows, err := s.db.Query(ctx, `SELECT u.asset_id, u.counter, u.per_day, u.last_read, u.read_at, u.unsure, u.since, u.seen, u.mark, u.clean_at, u.tuples, u.quiet_since, u.quiet_before, u.read_before FROM asset_use u JOIN ingestion_schedules s ON s.id = u.schedule_id WHERE s.name = $1`, source)
	if err != nil {
		return out, fmt.Errorf("reading how much tables are used: %w", err)
	}
	var id string
	var u use
	_, err = pgx.ForEachRow(rows, []any{&id, &u.counter, &u.perDay, &u.lastRead, &out.at, &out.unsure, &u.since, &u.seen, &u.mark, &u.clean, &u.tuples, &u.quiet, &u.quietBefore, &u.readBefore}, func() error { out.of[id] = u; return nil })
	return out, err
}

// saveUses puts a reading in the place of the last. The switch may be off by now, which the end of the run looks at.
func (s store) saveUses(ctx context.Context, source string, u uses) error {
	var ids []string
	var counters, tuples []int64
	var perDay []float64
	var months, monthsBefore []*time.Time
	var since, clean, quiet, quietBefore []time.Time
	var seen []int64
	var marks []string
	for id, is := range u.of {
		ids, counters, perDay, months = append(ids, id), append(counters, is.counter), append(perDay, is.perDay), append(months, is.lastRead)
		since, seen, marks = append(since, is.since), append(seen, is.seen), append(marks, is.mark)
		clean, tuples, monthsBefore = append(clean, is.clean), append(tuples, is.tuples), append(monthsBefore, is.readBefore)
		quiet, quietBefore = append(quiet, is.quiet), append(quietBefore, is.quietBefore)
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM asset_use u USING ingestion_schedules s WHERE s.id = u.schedule_id AND s.name = $1`, source); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO asset_use (schedule_id, asset_id, counter, per_day, last_read, read_at, since, seen, mark, clean_at, tuples, quiet_since, quiet_before, read_before)
			SELECT s.id, a.id, n.counter, n.per_day, n.last_read, $6, n.since, n.seen, n.mark, n.clean_at, n.tuples, n.quiet_since, n.quiet_before, n.read_before
			FROM unnest($2::text[], $3::bigint[], $4::float8[], $5::date[], $7::timestamptz[], $8::bigint[], $9::text[], $10::timestamptz[], $11::bigint[], $12::timestamptz[], $13::timestamptz[], $14::date[]) n(id, counter, per_day, last_read, since, seen, mark, clean_at, tuples, quiet_since, quiet_before, read_before) JOIN assets a ON a.id = n.id JOIN ingestion_schedules s ON s.name = $1`,
			source, ids, counters, perDay, months, u.at, since, seen, marks, clean, tuples, quiet, quietBefore, monthsBefore)
		return err
	})
}

// onlyUses deletes how much any other table of a source is used.
func (s store) onlyUses(ctx context.Context, source string, open []string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM asset_use u USING ingestion_schedules s WHERE s.id = u.schedule_id AND s.name = $1 AND u.asset_id <> ALL(coalesce($2::text[], '{}'))`, source, open)
	if err != nil {
		return fmt.Errorf("deleting how much tables were used: %w", err)
	}
	return nil
}

// tellOthers moves the counters that other pipelines of the same database last read past what this run scanned, so that Marmot is nobody's use there either. The mark says that it is the same counter. One read while this run was under way has some of its scans already, so none goes past what the source says now. Where others may have read a table meanwhile, no other pipeline says that nobody did.
func (s store) tellOthers(ctx context.Context, source string, at time.Time, u uses, counters map[string]dataquery.Scanned, own map[string]int64) error {
	var ids, marks []string
	var rose, now, read, tuples []int64
	var others []bool
	for id, rows := range own {
		if is, n := u.of[id], counters[id]; strings.TrimSuffix(is.mark, unseenMark) == n.Mark && n.Count > is.counter {
			ids, marks, rose, now = append(ids, id), append(marks, n.Mark), append(rose, n.Count-is.counter), append(now, n.Count)
			read, tuples = append(read, n.Tuples-is.tuples), append(tuples, n.Tuples)
			others = append(others, rows <= 0 || n.Tuples-is.tuples != rows || n.Index != is.index)
		}
	}
	_, err := s.db.Exec(ctx, `
		UPDATE asset_use u SET counter = greatest(u.counter, least(u.counter + n.rose, n.now)), tuples = greatest(u.tuples, least(u.tuples + n.read, n.tuples)),
			quiet_since = CASE WHEN n.others THEN $9 ELSE u.quiet_since END, quiet_before = CASE WHEN n.others THEN $9 ELSE u.quiet_before END
		FROM unnest($2::text[], $3::text[], $4::bigint[], $5::bigint[], $6::bigint[], $7::bigint[], $8::bool[]) n(id, mark, rose, now, read, tuples, others), ingestion_schedules s
		WHERE u.asset_id = n.id AND u.mark IN (n.mark, n.mark || $10) AND s.id = u.schedule_id AND s.name <> $1`, source, ids, marks, rose, now, read, tuples, others, at.Add(zonesAhead), unseenMark)
	if err != nil {
		return fmt.Errorf("telling other pipelines what Marmot read: %w", err)
	}
	return nil
}

// unsure keeps that Marmot is about to scan tables itself.
func (s store) unsure(ctx context.Context, source string) error {
	_, err := s.db.Exec(ctx, `UPDATE asset_use u SET unsure = true FROM ingestion_schedules s WHERE s.id = u.schedule_id AND s.name = $1`, source)
	if err != nil {
		return fmt.Errorf("keeping that Marmot reads tables itself: %w", err)
	}
	return nil
}
