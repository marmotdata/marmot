package home

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sight"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// only is the sight of somebody to whom single jobs are closed.
type only struct {
	sight.Sight
	closed []string
	err    error
}

func (o only) Sees(_ context.Context, _ auth.Principal, ids []string) (map[string]bool, error) {
	seen := map[string]bool{}
	for _, id := range ids {
		seen[id] = true
	}
	for _, id := range o.closed {
		delete(seen, id)
	}
	return seen, o.err
}

type shop struct {
	t  *testing.T
	db *pgxpool.Pool
}

func (s shop) exec(sql string, args ...any) {
	s.t.Helper()
	_, err := s.db.Exec(s.t.Context(), sql, args...)
	require.NoError(s.t, err)
}

// job adds a job that the pipeline nightly describes, with properties of its own.
func (s shop) job(id, metadata string) {
	s.t.Helper()
	s.exec(`INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by) VALUES ($1::text, $1::text, 'mrn://asset/job/airflow/' || $1::text, 'Job', '{Airflow}', $2::jsonb, 't')`, id, metadata)
	s.exec(`INSERT INTO asset_contributions (asset_id, writer, role) VALUES ($1, 'run:nightly/airflow', 'native')`, id)
}

// ran adds an event of a job, so long ago.
func (s shop) ran(id, event, by string, ago time.Duration) {
	s.t.Helper()
	s.exec(`INSERT INTO run_history (id, asset_id, run_id, job_namespace, job_name, event_type, event_time, sent_by) VALUES (gen_random_uuid()::text, $1::text, 'r', 'n', $1::text, $2, $3, NULLIF($4, ''))`, id, event, time.Now().Add(-ago), by)
}

const nightly = "run:nightly/airflow"

func (s shop) failed(sees sight.Sight) *Failed {
	s.t.Helper()
	f, err := NewJobRuns(s.db, sees).Failed(s.t.Context(), person("assets", "view"))
	require.NoError(s.t, err)
	return f
}

func TestAJobWhoseNewestRunFailedIsToldOfForADay(t *testing.T) {
	for name, c := range map[string]struct {
		metadata string
		ran      func(s shop)
		told     bool
	}{
		"never ran":                     {},
		"failed":                        {told: true, ran: func(s shop) { s.ran("j", "START", nightly, 3*time.Hour); s.ran("j", "FAIL", nightly, 2*time.Hour) }},
		"failed in small letters":       {told: true, ran: func(s shop) { s.ran("j", "fail", nightly, time.Hour) }},
		"went well since":               {ran: func(s shop) { s.ran("j", "FAIL", nightly, 2*time.Hour); s.ran("j", "COMPLETE", nightly, time.Hour) }},
		"runs again":                    {ran: func(s shop) { s.ran("j", "FAIL", nightly, 2*time.Hour); s.ran("j", "START", nightly, time.Hour) }},
		"was stopped":                   {ran: func(s shop) { s.ran("j", "ABORT", nightly, time.Hour) }},
		"failed yesterday morning":      {ran: func(s shop) { s.ran("j", "FAIL", nightly, 25*time.Hour) }},
		"fails next week":               {ran: func(s shop) { s.ran("j", "FAIL", nightly, -7*24*time.Hour) }},
		"somebody else calls it failed": {ran: func(s shop) { s.ran("j", "FAIL", "run:other/airflow", time.Hour) }},
		"nobody knows who sent it":      {ran: func(s shop) { s.ran("j", "FAIL", "", time.Hour) }},
		"somebody else calls it well": {told: true, ran: func(s shop) {
			s.ran("j", "FAIL", nightly, 2*time.Hour)
			s.ran("j", "COMPLETE", "run:other/airflow", time.Hour)
		}},
		"a property says it failed":    {told: true, metadata: `{"last_run_status": "failed", "last_run_at": "` + time.Now().Add(-time.Hour).Format(time.RFC3339) + `"}`},
		"a state says it failed":       {told: true, metadata: `{"last_run_state": "FAILED", "last_run_date": "` + time.Now().Add(-time.Hour).Format(time.RFC3339) + `"}`},
		"a property says it once did":  {metadata: `{"last_run_status": "failed", "last_run_at": "` + time.Now().Add(-48*time.Hour).Format(time.RFC3339) + `"}`},
		"a property without a date":    {metadata: `{"last_run_status": "failed"}`},
		"a property with no real date": {metadata: `{"last_run_status": "failed", "last_run_at": "this morning"}`},
		"history beats a property": {
			metadata: `{"last_run_status": "failed", "last_run_at": "` + time.Now().Add(-time.Hour).Format(time.RFC3339) + `"}`,
			ran:      func(s shop) { s.ran("j", "COMPLETE", nightly, 2*time.Hour) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := shop{t, pgtest.TempDB(t)}
			if c.metadata == "" {
				c.metadata = `{}`
			}
			s.job("j", c.metadata)
			if c.ran != nil {
				c.ran(s)
			}
			f := s.failed(only{})
			assert.Equal(t, c.told, f != nil)
			if c.told && f != nil {
				assert.Equal(t, "mrn://asset/job/airflow/j", f.MRN)
				assert.Zero(t, f.Others)
			}
		})
	}
}

func TestTheNewestFailureLeadsAndOnlyThoseSeenAreCounted(t *testing.T) {
	s := shop{t, pgtest.TempDB(t)}
	for i, id := range []string{"newest", "older", "oldest"} {
		s.job(id, `{}`)
		s.ran(id, "FAIL", nightly, time.Duration(i+1)*time.Hour)
	}
	f := s.failed(only{})
	require.NotNil(t, f)
	assert.Equal(t, "newest", f.ID)
	assert.Equal(t, 2, f.Others)

	f = s.failed(only{closed: []string{"newest"}})
	require.NotNil(t, f)
	assert.Equal(t, "older", f.ID)
	assert.Equal(t, 1, f.Others, "a hidden job must not be counted either")
	assert.Nil(t, s.failed(only{closed: []string{"newest", "older", "oldest"}}))

	_, err := NewJobRuns(s.db, only{err: errors.New("no")}).Failed(t.Context(), person())
	assert.Error(t, err)
}

func TestANameOfAJobIsOneShortLine(t *testing.T) {
	s := shop{t, pgtest.TempDB(t)}
	s.job("j", `{}`)
	s.exec(`UPDATE assets SET name = $1`, "load\n\u202epayouts "+strings.Repeat("x", 200))
	s.ran("j", "FAIL", nightly, time.Hour)
	f := s.failed(only{})
	require.NotNil(t, f)
	assert.LessOrEqual(t, len(f.Name), maxName)
	assert.NotContains(t, f.Name, "\n")
	assert.NotContains(t, f.Name, "\u202e")
}
