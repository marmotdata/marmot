package tablefacts

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/runs"
)

// countedLate is how long after a read its source may count it, as a session keeps its counts back until its transaction ends.
const countedLate = 24 * time.Hour

// zonesAhead is how much earlier than here a month begins where it begins first. What is read there on the first is read in that month. Where it ends last is within countedLate.
const zonesAhead = 14 * time.Hour

// readsPath is what a line about the reads of a whole table is turned off by. No column has that name.
const readsPath = "(reads)"

// readsID names that line. It is the same whatever the line says, so that it stays off.
var readsID = lineID("reads", readsPath)

// Reads is whether a source counted reads of a table, by whole months that are over. It holds no figure, no day and nobody's name, and changes only with the month, since a table may have one reader.
type Reads struct {
	// From and To are the first days of the first and the last month it is about, and are zero when nothing is known.
	From, To time.Time
	// None means that no read was counted or may have been missed in any of them.
	None bool
}

// Line says it in the words of what was counted.
func (r Reads) Line() string {
	if r.To.IsZero() {
		return ""
	}
	if r.None {
		return "Its source counted no read of it " + r.months() + "."
	}
	return "Its source counted reads of it " + r.months() + ", which may be by people, jobs or updates."
}

func (r Reads) months() string {
	switch {
	case r.From.Equal(r.To):
		return "in " + r.To.Format("January 2006")
	case r.From.Year() == r.To.Year():
		return "from " + r.From.Format("January") + " to " + r.To.Format("January 2006")
	}
	return "from " + r.From.Format("January 2006") + " to " + r.To.Format("January 2006")
}

func monthOf(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// mayHaveBeenRead keeps that somebody may have read the table between two readings of its counters.
func (u *use) mayHaveBeenRead(from, to time.Time) {
	to = to.Add(zonesAhead)
	switch first, last := monthOf(from.Add(-countedLate)), monthOf(to); {
	case first.Before(last):
		// It may have been in the month before too
		u.quietBefore = to
	case monthOf(u.quiet).Before(last):
		u.quietBefore = u.quiet
	}
	u.quiet = to
}

// wasRead keeps the month others read the table in, where the two readings leave no doubt which it was.
func (u *use) wasRead(from, to time.Time) {
	month := monthOf(to)
	if monthOf(from.Add(-countedLate)).Equal(month) && (u.lastRead == nil || u.lastRead.Before(month)) {
		u.readBefore, u.lastRead = u.lastRead, &month
	}
}

// reads is what the use of a table in one source says of the months that were over when its counters were last read.
func (u use) reads(at time.Time) Reads {
	now := monthOf(at.Add(-countedLate))
	last := now.AddDate(0, -1, 0)
	quiet := u.quiet
	if !monthOf(quiet).Before(now) {
		quiet = u.quietBefore
	}
	if from := monthOf(quiet).AddDate(0, 1, 0); !from.After(last) {
		return Reads{From: from, To: last, None: true}
	}
	for _, month := range []*time.Time{u.lastRead, u.readBefore} {
		if month != nil && month.Equal(last) {
			return Reads{From: last, To: last}
		}
	}
	return Reads{}
}

// Short says it beside a result of a search.
func (r Reads) Short() string {
	if r.To.IsZero() {
		return ""
	}
	if r.None {
		return "no read counted " + r.months()
	}
	return "reads counted " + r.months() + ", by people, jobs or updates"
}

// Reads says whether a table was read at its source, as far as its source counts that, or nothing. Everything that forbids it is looked at now, whatever the last run knew: marks and closed tables, the switch and what somebody turned off.
func (r *Reader) Reads(ctx context.Context, a *asset.Asset) (Reads, error) {
	if r == nil || r.countsOff || a == nil {
		return Reads{}, nil
	}
	said, err := r.store.reads(ctx, []string{a.ID}, r.now())
	if err != nil || len(said) == 0 {
		return Reads{}, err
	}
	told, err := r.tellReads(ctx, said, []*asset.Asset{a})
	return told[a.ID], err
}

// ReadsOf is Reads for several tables, by ID, with as many reads of the database as for one. A table of which nothing is said is left out.
func (r *Reader) ReadsOf(ctx context.Context, ids []string) (map[string]Reads, error) {
	return r.readsOf(ctx, ids, false)
}

// NotRead are those of some tables that no read was counted of, as Reads would say it.
func (r *Reader) NotRead(ctx context.Context, ids []string) (map[string]bool, error) {
	told, err := r.readsOf(ctx, ids, true)
	out := map[string]bool{}
	for id := range told {
		out[id] = true
	}
	return out, err
}

func (r *Reader) readsOf(ctx context.Context, ids []string, onlyNone bool) (map[string]Reads, error) {
	if r == nil || r.countsOff || len(ids) == 0 {
		return nil, nil
	}
	said, err := r.store.reads(ctx, ids, r.now())
	if err != nil {
		return nil, err
	}
	maps.DeleteFunc(said, func(_ string, is Reads) bool { return onlyNone && !is.None })
	if len(said) == 0 {
		return nil, nil
	}
	list, err := r.assets.GetByIDs(ctx, slices.Collect(maps.Keys(said)))
	if err != nil {
		return nil, fmt.Errorf("reading the tables that a source counts reads of: %w", err)
	}
	return r.tellReads(ctx, said, list)
}

// tellReads leaves of what the sources say what may be told of some tables.
func (r *Reader) tellReads(ctx context.Context, said map[string]Reads, list []*asset.Asset) (map[string]Reads, error) {
	var ids []string
	for _, a := range list {
		ids = append(ids, a.ID)
	}
	off, err := r.store.refusedOf(ctx, ids)
	if err != nil {
		return nil, err
	}
	about, err := r.describeAll(ctx, list)
	if err != nil {
		return nil, err
	}
	out := map[string]Reads{}
	for _, a := range list {
		is, known := said[a.ID]
		// The rows of a hypertable are in tables of their own, some of which count for no other
		hypertable, _ := a.Metadata["hypertable"].(bool)
		if known && (!hypertable || !is.None) && !off[a.ID].has(readsID) && len(measurable(a, about[a.ID])) > 0 {
			out[a.ID] = is
		}
	}
	return out, nil
}

// reads puts together what the sources of some tables say, and leaves out those of which nothing is known.
func (s store) reads(ctx context.Context, assetIDs []string, now time.Time) (map[string]Reads, error) {
	rows, err := s.db.Query(ctx, `
		SELECT link.asset_id, u.read_at, u.quiet_since, u.quiet_before, u.last_read, u.read_before
		FROM asset_schedules link
		JOIN ingestion_schedules s ON s.id = link.schedule_id
		LEFT JOIN asset_use u ON u.schedule_id = s.id AND u.asset_id = link.asset_id AND s.plugin_id = ANY($2) AND `+runs.ChecksTablesSQL+`
		WHERE link.asset_id = ANY($1) AND (s.queryable OR s.plugin_id = ANY($2))`, assetIDs, dataquery.ScanningPlugins())
	if err != nil {
		return nil, fmt.Errorf("reading whether tables are used: %w", err)
	}
	var id string
	var at, quiet, before *time.Time
	var u use
	bySource := map[string][]Reads{}
	_, err = pgx.ForEachRow(rows, []any{&id, &at, &quiet, &before, &u.lastRead, &u.readBefore}, func() error {
		is := Reads{}
		if at != nil && now.Sub(*at) <= toldAge {
			u.quiet, u.quietBefore = *quiet, *before
			is = u.reads(*at)
		}
		bySource[id] = append(bySource[id], is)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading whether tables are used: %w", err)
	}
	out := map[string]Reads{}
	for id, sources := range bySource {
		if is := inAll(sources); !is.To.IsZero() {
			out[id] = is
		}
	}
	return out, nil
}

// inAll is what the sources of one table say together. One read in any of them was read, and it was not only when every source that can be asked about it was watched and none counted any.
func inAll(sources []Reads) Reads {
	var some, none Reads
	all := true
	for i, is := range sources {
		if !is.None {
			all = false
			if is.To.After(some.To) {
				some = is
			}
			continue
		}
		if i == 0 || is.From.After(none.From) {
			none.From = is.From
		}
		if i == 0 || is.To.Before(none.To) {
			none.To = is.To
		}
	}
	if !all || none.From.After(none.To) {
		return some
	}
	none.None = len(sources) > 0
	return none
}
