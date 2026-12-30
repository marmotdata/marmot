package tablefacts

import (
	"context"
	"fmt"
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
	months := "in " + r.To.Format("January 2006")
	switch {
	case r.From.Equal(r.To):
	case r.From.Year() == r.To.Year():
		months = "from " + r.From.Format("January") + " to " + r.To.Format("January 2006")
	default:
		months = "from " + r.From.Format("January 2006") + " to " + r.To.Format("January 2006")
	}
	if r.None {
		return "Its source counted no read of it " + months + "."
	}
	return "Its source counted reads of it " + months + ", which may be by people, jobs or updates."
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

// Reads says whether a table was read at its source, as far as its source counts that, or nothing. Everything that forbids it is looked at now, whatever the last run knew: marks and closed tables, the switch and what somebody turned off.
func (r *Reader) Reads(ctx context.Context, a *asset.Asset) (Reads, error) {
	if r == nil || r.countsOff || a == nil {
		return Reads{}, nil
	}
	said, err := r.store.reads(ctx, a.ID, r.now())
	if err != nil || said.To.IsZero() {
		return Reads{}, err
	}
	// The rows of a hypertable are in tables of their own, some of which count for no other
	if hypertable, _ := a.Metadata["hypertable"].(bool); hypertable && said.None {
		return Reads{}, nil
	}
	off, err := r.store.refused(ctx, a.ID)
	if err != nil || off.has(readsID) {
		return Reads{}, err
	}
	about, err := r.describe(ctx, a)
	if err != nil || len(measurable(a, about)) == 0 {
		return Reads{}, err
	}
	return said, nil
}

// reads puts together what the sources of a table say. One read in any of them was read, and it was not only when every source that can be asked about it was watched and none counted any.
func (s store) reads(ctx context.Context, assetID string, now time.Time) (Reads, error) {
	rows, err := s.db.Query(ctx, `
		SELECT u.read_at, u.quiet_since, u.quiet_before, u.last_read, u.read_before
		FROM asset_schedules link
		JOIN ingestion_schedules s ON s.id = link.schedule_id
		LEFT JOIN asset_use u ON u.schedule_id = s.id AND u.asset_id = link.asset_id AND s.plugin_id = ANY($2) AND `+runs.ChecksTablesSQL+`
		WHERE link.asset_id = $1 AND (s.queryable OR s.plugin_id = ANY($2))`, assetID, dataquery.ScanningPlugins())
	if err != nil {
		return Reads{}, fmt.Errorf("reading whether a table is used: %w", err)
	}
	var at, quiet, before *time.Time
	var u use
	var some, none Reads
	first, unknown := true, false
	_, err = pgx.ForEachRow(rows, []any{&at, &quiet, &before, &u.lastRead, &u.readBefore}, func() error {
		if at == nil || now.Sub(*at) > toldAge {
			unknown = true
			return nil
		}
		u.quiet, u.quietBefore = *quiet, *before
		is := u.reads(*at)
		if !is.None {
			unknown = true
			if is.To.After(some.To) {
				some = is
			}
			return nil
		}
		if first {
			none, first = is, false
			return nil
		}
		if is.From.After(none.From) {
			none.From = is.From
		}
		if is.To.Before(none.To) {
			none.To = is.To
		}
		return nil
	})
	if err != nil {
		return Reads{}, fmt.Errorf("reading whether a table is used: %w", err)
	}
	if unknown || first || none.From.After(none.To) {
		return some, nil
	}
	return none, nil
}
