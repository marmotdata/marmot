package home

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/core/answers"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sight"
	"github.com/marmotdata/marmot/internal/safetext"
)

const (
	// lately is how long Home tells of a failed run, and ahead how far a source's clock may be before the server's.
	lately = 24 * time.Hour
	ahead  = 5 * time.Minute
	// maxName and maxWord are how many bytes of a name, and of a type or provider, Home shows.
	maxName = 80
	maxWord = 40
)

// Failed is the job of the catalog whose newest run failed last, and how many more there are.
type Failed struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	MRN      string    `json:"mrn"`
	Type     string    `json:"type"`
	Provider string    `json:"provider,omitempty"`
	At       time.Time `json:"at"`
	// Others is how many other jobs that the person may view failed their newest run in the last day.
	Others int `json:"others"`
} // @name HomeFailedJob

// JobRuns reads from the catalog how jobs went.
type JobRuns struct {
	db    *pgxpool.Pool
	sight sight.Sight
}

func NewJobRuns(db *pgxpool.Pool, s sight.Sight) *JobRuns { return &JobRuns{db: db, sight: s} }

// failedRuns are the jobs whose newest event in the last day is a failure. Only what a writer that describes the job sent counts, so that nobody can call another's job failed, nor hide that it did.
const failedRuns = `
	SELECT a.id, a.name, a.mrn, a.type, COALESCE(a.providers[1], ''), r.event_time
	FROM (SELECT DISTINCT asset_id FROM run_history WHERE upper(event_type) = 'FAIL' AND event_time > $1 AND event_time <= $2) f
	JOIN assets a ON a.id = f.asset_id
	CROSS JOIN LATERAL (
		SELECT h.event_type, h.event_time FROM run_history h
		WHERE h.asset_id = a.id AND upper(h.event_type) <> 'OTHER' AND EXISTS (SELECT 1 FROM asset_contributions c WHERE c.asset_id = a.id AND c.writer = h.sent_by)
		ORDER BY h.event_time DESC, upper(h.event_type) IN ('START', 'RUNNING'), h.id LIMIT 1) r
	WHERE NOT a.is_stub AND upper(r.event_type) = 'FAIL' AND r.event_time > $1 AND r.event_time <= $2`

// failedProperties are those of sources that only send how the last run went as a property. The date is theirs to write, so it is read afterwards.
const failedProperties = `
	SELECT a.id, a.name, a.mrn, a.type, COALESCE(a.providers[1], ''), COALESCE(a.metadata->>'last_run_at', a.metadata->>'last_run_date', '')
	FROM assets a
	WHERE a.metadata @> ANY($1::jsonb[]) AND NOT a.is_stub AND lower(btrim(COALESCE(a.metadata->>'last_run_status', a.metadata->>'last_run_state'))) = ANY($2)
		AND NOT EXISTS (SELECT 1 FROM run_history h WHERE h.asset_id = a.id AND upper(h.event_type) <> 'OTHER')`

// Failed returns the newest failure of the last day that a person may view, or nil where there is none.
func (j *JobRuns) Failed(ctx context.Context, by auth.Principal) (*Failed, error) {
	now := time.Now()
	from, to := now.Add(-lately), now.Add(ahead)
	var found []Failed
	rows, err := j.db.Query(ctx, failedRuns, from, to)
	if err != nil {
		return nil, fmt.Errorf("reading failed runs: %w", err)
	}
	var f Failed
	if _, err := pgx.ForEachRow(rows, []any{&f.ID, &f.Name, &f.MRN, &f.Type, &f.Provider, &f.At}, func() error {
		found = append(found, f)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading failed runs: %w", err)
	}
	if rows, err = j.db.Query(ctx, failedProperties, failedAsWritten, answers.FailedWords); err != nil {
		return nil, fmt.Errorf("reading failed jobs: %w", err)
	}
	var at string
	if _, err := pgx.ForEachRow(rows, []any{&f.ID, &f.Name, &f.MRN, &f.Type, &f.Provider, &at}, func() error {
		// Without a date nobody knows that it was lately
		if t, err := time.Parse(time.RFC3339, at); err == nil && t.After(from) && !t.After(to) {
			f.At = t
			found = append(found, f)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading failed jobs: %w", err)
	}
	ids := make([]string, len(found))
	for i, f := range found {
		ids[i] = f.ID
	}
	seen, err := j.sight.Sees(ctx, by, ids)
	if err != nil {
		return nil, fmt.Errorf("asking what may be seen: %w", err)
	}
	found = slices.DeleteFunc(found, func(f Failed) bool { return !seen[f.ID] })
	if len(found) == 0 {
		return nil, nil
	}
	newest := slices.MaxFunc(found, func(a, b Failed) int {
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return strings.Compare(b.ID, a.ID)
	})
	newest.Name = safetext.Truncate(safetext.Line(newest.Name), maxName)
	newest.Type, newest.Provider = safetext.Truncate(safetext.Line(newest.Type), maxWord), safetext.Truncate(safetext.Line(newest.Provider), maxWord)
	if newest.At.After(now) {
		newest.At = now
	}
	newest.Others = len(found) - 1
	return &newest, nil
}

// failedAsWritten are the properties by which a source says that a last run failed, in the ways of writing the words, so that the index on metadata finds them.
var failedAsWritten = func() []string {
	var out []string
	for _, key := range []string{"last_run_status", "last_run_state"} {
		for _, word := range answers.FailedWords {
			for _, written := range []string{word, strings.ToUpper(word), strings.ToUpper(word[:1]) + word[1:]} {
				out = append(out, `{"`+key+`": "`+written+`"}`)
			}
		}
	}
	return out
}()
