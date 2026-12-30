package actions

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestActionLogTamperingIsDetected(t *testing.T) {
	pool := pgtest.TempDB(t)
	ctx := t.Context()
	s := NewService(Config{}, Deps{DB: pool})
	at := time.Now()
	for i := range 5 {
		s.now = func() time.Time { return at.Add(time.Duration(i) * time.Second) }
		require.NoError(t, s.logEvent(ctx, Entry{Kind: EventRead, Actor: "user:alice", Detail: map[string]any{"n": i}}))
	}
	v, err := s.VerifyLog(ctx, LogHead{})
	require.NoError(t, err)
	require.True(t, v.Valid, v.Problem)
	assert.EqualValues(t, 5, v.Entries)
	_, err = pool.Exec(ctx, `UPDATE task_action_events SET actor = 'user:mallory' WHERE seq = 2`)
	require.Error(t, err, "the database lets the application rewrite the log")

	for name, sql := range map[string]string{
		"a changed body":   `UPDATE task_action_events SET body = replace(body, '"n":2', '"n":9') WHERE seq = 3`,
		"a changed column": `UPDATE task_action_events SET actor = 'user:mallory' WHERE seq = 3`,
		"a removed entry":  `DELETE FROM task_action_events WHERE seq = 3`,
		"a rehashed entry": `UPDATE task_action_events SET hash = sha256(hash) WHERE seq = 3`,
	} {
		t.Run(name, func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			require.NoError(t, err)
			defer tx.Rollback(ctx) //nolint:errcheck // the tampering is undone for the next case
			for _, q := range []string{`ALTER TABLE task_action_events DISABLE TRIGGER task_action_events_append_only`, sql} {
				_, err := tx.Exec(ctx, q)
				require.NoError(t, err)
			}
			v, err := verifyLog(ctx, tx, LogHead{})
			require.NoError(t, err)
			assert.False(t, v.Valid)
			require.NotNil(t, v.BrokenAt)
			assert.GreaterOrEqual(t, *v.BrokenAt, int64(3))
			assert.LessOrEqual(t, *v.BrokenAt, int64(4))
		})
	}
	v, err = s.VerifyLog(ctx, LogHead{})
	require.NoError(t, err)
	assert.True(t, v.Valid, "the log verifies again once the tampering is undone")
}

// A log written before this package existed must still verify, so what is hashed is fixed: these are the bytes and hash of a first entry.
func TestTheLogsFormatIsFixed(t *testing.T) {
	body := `{"v":1,"seq":1,"proposal_id":"","task_id":"","kind":"observed","actor":"user:alice","detail":{"n":0},"at":"2026-01-02T03:04:05.000006Z"}`
	pool := pgtest.TempDB(t)
	s := NewService(Config{}, Deps{DB: pool})
	s.now = func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 6789, time.UTC) }
	require.NoError(t, s.logEvent(t.Context(), Entry{Kind: EventRead, Actor: "user:alice", Detail: map[string]any{"n": 0}}))
	var got string
	var covered bool
	require.NoError(t, pool.QueryRow(t.Context(), `
		SELECT body, hash = sha256(convert_to('marmot task action log v1', 'UTF8') || '\x00'::bytea || decode(repeat('00', 32), 'hex') || convert_to(body, 'UTF8')) FROM task_action_events`).Scan(&got, &covered))
	assert.Equal(t, body, got)
	assert.True(t, covered)
}
