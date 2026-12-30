//go:build !windows

package cmd

import (
	"bytes"
	"cmp"
	"context"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// dockerStops is how long Docker waits before it kills a container it told to stop.
const dockerStops = 10 * time.Second

// realServer is a Marmot in a process of its own.
type realServer struct {
	cmd    *exec.Cmd
	said   *lockedBuffer
	exited chan error
	url    string
}

// freePort returns a port below those a system gives to whoever asks for any. Between looking for one and Marmot's listening on it, another test's server could be given such a port, and would then answer for Marmot and get what is meant for it.
func freePort(t *testing.T) string {
	t.Helper()
	for range 100 {
		port := strconv.Itoa(20000 + rand.IntN(12000)) //nolint:gosec // G404: any port will do
		if l, err := net.Listen("tcp", "127.0.0.1:"+port); err == nil {
			require.NoError(t, l.Close())
			return port
		}
	}
	t.Fatal("no free port")
	return ""
}

func startMarmot(t *testing.T, db *pgxpool.Pool) *realServer {
	t.Helper()
	port := freePort(t)
	c := db.Config().ConnConfig
	s := &realServer{cmd: exec.CommandContext(context.WithoutCancel(t.Context()), os.Args[0], "run"), said: &lockedBuffer{}, exited: make(chan error, 1), url: "http://127.0.0.1:" + port} //nolint:gosec // G204: this test binary
	s.cmd.Dir = t.TempDir()
	s.cmd.Env = append(os.Environ(), asMarmot+"=1", "HOME="+s.cmd.Dir, "MARMOT_SERVER_HOST=127.0.0.1", "MARMOT_SERVER_PORT="+port, "MARMOT_SERVER_ALLOW_UNENCRYPTED=true",
		"MARMOT_DATABASE_HOST="+c.Host, "MARMOT_DATABASE_PORT="+strconv.Itoa(int(c.Port)), "MARMOT_DATABASE_USER="+c.User, "MARMOT_DATABASE_PASSWORD="+c.Password, "MARMOT_DATABASE_NAME="+c.Database, "MARMOT_DATABASE_SSLMODE=disable",
		"MARMOT_PLUGINS_AUTOINSTALL=false", "MARMOT_PLUGINS_LOCAL_RUNNER_ENABLED=false", "MARMOT_PLUGINS_DIR="+cmp.Or(os.Getenv("TEST_PLUGINS_DIR"), s.cmd.Dir), "MARMOT_TELEMETRY_ENABLED=false")
	s.cmd.Stdout, s.cmd.Stderr = s.said, s.said
	require.NoError(t, s.cmd.Start())
	go func() { s.exited <- s.cmd.Wait() }()
	t.Cleanup(func() {
		if t.Failed() && s.cmd.Process.Signal(syscall.SIGQUIT) == nil {
			// It writes where each of its goroutines is, and ends
			time.Sleep(time.Second)
		}
		_ = s.cmd.Process.Kill()
		if t.Failed() {
			t.Logf("the server said:\n%s", withoutMigrations(s.said.String()))
		}
	})
	require.Eventually(t, func() bool {
		if len(s.exited) > 0 {
			return true
		}
		r, err := http.Get(s.url + "/readyz") //nolint:noctx // a poll of this test
		if err != nil {
			return false
		}
		_ = r.Body.Close()
		return r.StatusCode == http.StatusOK
	}, time.Minute, 50*time.Millisecond)
	require.Empty(t, s.exited, "the server ended before it was ready")
	return s
}

// lockedBuffer may be read while the server still writes to it.
type lockedBuffer struct {
	mu   sync.Mutex
	said bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.said.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.said.String()
}

func withoutMigrations(said string) string {
	lines := strings.Split(said, "\n")
	return strings.Join(slices.DeleteFunc(lines, func(l string) bool { return strings.Contains(l, "Running migration") }), "\n")
}

// terminated waits until the server told to stop has, which has to be before Docker would kill it.
func (s *realServer) terminated(t *testing.T, told time.Time) {
	t.Helper()
	select {
	case err := <-s.exited:
		require.NoError(t, err, s.said.String())
		assert.NotContains(t, s.said.String(), "panic")
		t.Logf("stopped after %s", time.Since(told).Round(time.Millisecond))
	case <-time.After(time.Until(told.Add(dockerStops))):
		t.Fatalf("still running after %s", dockerStops)
	}
}

type pipelines struct {
	*testing.T
	db        *pgxpool.Pool
	schedules *runs.ScheduleService
}

func (p pipelines) add(name string, assets int, wait bool) *runs.Schedule {
	p.Helper()
	s, err := p.schedules.CreateSchedule(p.Context(), name, countedPlugin, map[string]any{"name": name, "assets": assets, "wait": wait}, "", true, false, false, nil)
	require.NoError(p, err)
	return s
}

func (p pipelines) run(s *runs.Schedule) string {
	p.Helper()
	job, err := p.schedules.CreateJobRun(p.Context(), &s.ID, "admin")
	require.NoError(p, err)
	return job.ID
}

func (p pipelines) reaches(id, phase string) {
	p.Helper()
	require.Eventually(p, func() bool {
		var there bool
		require.NoError(p, p.db.QueryRow(p.Context(), `SELECT to_jsonb(j)->>($2 || '_at') IS NOT NULL FROM ingestion_job_runs j WHERE id = $1`, id, phase).Scan(&there))
		return there
	}, 30*time.Second, 10*time.Millisecond, "%s", phase)
}

// ended returns how a run and its plugin run, if it has one yet, stand and why.
func (p pipelines) ended(id string) string {
	p.Helper()
	var how string
	require.NoError(p, p.db.QueryRow(p.Context(), `SELECT j.status || ' ' || COALESCE(r.status, '') || ' ' || COALESCE(j.error_message, '') FROM ingestion_job_runs j LEFT JOIN runs r ON r.id = j.plugin_run_id WHERE j.id = $1`, id).Scan(&how))
	return how
}

func (p pipelines) assets(name string) int {
	p.Helper()
	var n int
	require.NoError(p, p.db.QueryRow(p.Context(), `SELECT count(*) FROM assets WHERE name LIKE $1 || '-%'`, name).Scan(&n))
	return n
}

const stoppedWords = "failed failed The Marmot server that ran this was stopped. Run the pipeline again, or wait for its next scheduled run"

func TestAServerToldToStopEndsItsRunsInTime(t *testing.T) {
	db := pgtest.TempDB(t)
	p := pipelines{t, db, runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))}
	_, err := db.Exec(t.Context(), `INSERT INTO tasks (name, prompt, trigger_type, on_event, run_as_type, run_as_id, max_steps, max_queries, max_rows, max_tokens, timeout_seconds)
		SELECT 'listens', 'Say what failed', 'event', '{"source_kind": "pipelines", "events": ["ingestion.finished"]}', 'user', id::text, 1, 1, 1, 1, 60 FROM users WHERE username = 'admin'`)
	require.NoError(t, err)
	server := startMarmot(t, db)
	reading, writing, long := p.add("reading", 3, true), p.add("writing", 300, false), p.add("long", 20_000, false)

	first := []string{p.run(reading), p.run(long)}
	p.reaches(first[0], runs.JobPhaseExtracting)
	p.reaches(first[1], runs.JobPhaseWriting)
	first = append(first, p.run(writing))
	p.reaches(first[2], runs.JobPhaseWriting)
	require.Eventually(t, func() bool { return p.assets("long") > 0 }, 30*time.Second, 10*time.Millisecond)
	told := time.Now()
	require.NoError(t, server.cmd.Process.Signal(syscall.SIGTERM))
	server.terminated(t, told)

	assert.Equal(t, stoppedWords, p.ended(first[0]))
	assert.Equal(t, stoppedWords, p.ended(first[1]))
	assert.Equal(t, "succeeded completed ", p.ended(first[2]))
	assert.Equal(t, 0, p.assets("reading"))
	assert.Equal(t, 300, p.assets("writing"))
	var notices int
	require.NoError(t, db.QueryRow(t.Context(), `SELECT count(*) FROM notifications WHERE title = 'Pipeline Failed'`).Scan(&notices))
	assert.Equal(t, 2, notices, "whoever started a run hears that it was stopped")
	var heard int
	require.NoError(t, db.QueryRow(t.Context(), `SELECT count(*) FROM task_trigger_events`).Scan(&heard))
	assert.Equal(t, 3, heard, "an agent that waits for pipelines hears of all three")
	half := p.assets("long")
	assert.Greater(t, half, 0)
	assert.Less(t, half, 20_000)

	// The next start need not wait for the lease, and mends what was cut short.
	for name, s := range map[string]*runs.Schedule{"reading": reading, "long": long} {
		_, err := p.schedules.UpdateSchedule(t.Context(), s.ID, s.Name, s.PluginID, map[string]any{"name": name, "assets": 2, "wait": false}, "", true, false, false)
		require.NoError(t, err)
	}
	server = startMarmot(t, db)
	for _, s := range []*runs.Schedule{reading, writing, long} {
		id := p.run(s)
		require.Eventually(t, func() bool { return p.ended(id) == "succeeded completed " }, time.Minute, 50*time.Millisecond, "%s", s.Name)
	}
	assert.Equal(t, []int{2, 300, 2}, []int{p.assets("reading"), p.assets("writing"), p.assets("long")})
	told = time.Now()
	require.NoError(t, server.cmd.Process.Signal(syscall.SIGTERM))
	server.terminated(t, told)
}

func TestARollingUpgradeHandsPipelinesOver(t *testing.T) {
	db := pgtest.TempDB(t)
	p := pipelines{t, db, runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))}
	old := startMarmot(t, db)
	reading, writing := p.add("reading", 2, true), p.add("writing", 60, false)
	first := p.run(reading)
	p.reaches(first, runs.JobPhaseExtracting)

	next := startMarmot(t, db)
	// Whichever server takes it, it ends well: 60 assets are written within the seconds a stopping server gives, on a busy machine too.
	second := p.run(writing)
	p.reaches(second, runs.JobPhaseWriting)
	told := time.Now()
	require.NoError(t, old.cmd.Process.Signal(syscall.SIGTERM))
	require.Eventually(t, func() bool { return p.ended(first) == stoppedWords }, 5*time.Second, 20*time.Millisecond, "while the old server still stops")

	_, err := p.schedules.UpdateSchedule(t.Context(), reading.ID, reading.Name, reading.PluginID, map[string]any{"name": "reading", "assets": 2, "wait": false}, "", true, false, false)
	require.NoError(t, err)
	again := p.run(reading)
	for _, id := range []string{again, second} {
		require.Eventually(t, func() bool { return p.ended(id) == "succeeded completed " }, 30*time.Second, 50*time.Millisecond, "%s", id)
	}
	old.terminated(t, told)
	assert.Equal(t, []int{2, 60}, []int{p.assets("reading"), p.assets("writing")})
	told = time.Now()
	require.NoError(t, next.cmd.Process.Signal(syscall.SIGTERM))
	next.terminated(t, told)
}
