package background_test

import (
	"context"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/background"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

func TestAJobThatPanicsRunsAgainAtItsNextTime(t *testing.T) {
	db := pgtest.TempDB(t)
	var runs atomic.Int32
	again := make(chan struct{})
	task := background.NewSingletonTask(background.SingletonConfig{Name: "breaks", DB: db, Interval: 1500 * time.Millisecond, InitialDelay: time.Millisecond, TaskFn: func(context.Context) error {
		if runs.Add(1) == 2 {
			close(again)
			return nil
		}
		panic("breaks")
	}})
	task.Start(context.Background())
	defer task.Stop()

	time.Sleep(700 * time.Millisecond)
	assert.EqualValues(t, 1, runs.Load(), "not again at once")
	var held int
	require.NoError(t, db.QueryRow(t.Context(), `SELECT COUNT(*) FROM pg_locks WHERE locktype = 'advisory' AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`).Scan(&held))
	assert.Zero(t, held, "another replica could run it")
	assert.Zero(t, db.Stat().AcquiredConns())
	select {
	case <-again:
	case <-time.After(10 * time.Second):
		t.Fatal("it did not run at its next time")
	}
}

func TestABreakBeforeTheJobIsReachedEndsOnlyThatTry(t *testing.T) {
	var tries atomic.Int32
	// Without a pool the job breaks as it asks for a connection
	task := background.NewSingletonTask(background.SingletonConfig{Name: "no pool", Interval: 10 * time.Millisecond, TaskFn: func(context.Context) error { tries.Add(1); return nil }})
	task.Start(context.Background())
	time.Sleep(100 * time.Millisecond)
	task.Stop()
	assert.Zero(t, tries.Load())
}
