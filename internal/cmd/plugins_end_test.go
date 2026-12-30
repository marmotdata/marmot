//go:build linux || darwin

package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// stops are the ways in which a process ends. Of one that is told twice the second comes while it still stops.
var stops = []struct {
	name    string
	signals []syscall.Signal
}{
	{"told to stop", []syscall.Signal{syscall.SIGTERM}},
	{"interrupted", []syscall.Signal{syscall.SIGINT}},
	{"told twice", []syscall.Signal{syscall.SIGTERM, syscall.SIGTERM}},
	{"killed", []syscall.Signal{syscall.SIGKILL}},
	{"crashed", []syscall.Signal{syscall.SIGABRT}},
}

func buildLingers(t *testing.T, older bool) (dir string) {
	t.Helper()
	dir = t.TempDir()
	args := []string{"build", "-o", filepath.Join(dir, "marmot-plugin-lingers")}
	if older {
		args = append(args, "-ldflags", "-X main.older=yes")
	}
	build := exec.Command("go", append(args, ".")...) //nolint:gosec // G204: this repository's own test plugin
	build.Dir = "../plugin/testdata/lingers"
	out, err := build.CombinedOutput()
	require.NoError(t, err, string(out))
	return dir
}

// plugins returns the processes the plugin noted in dir that still run.
func plugins(t *testing.T, dir string) (alive []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name()[strings.LastIndex(e.Name(), ".")+1:])
		require.NoError(t, err)
		if syscall.Kill(pid, 0) == nil {
			alive = append(alive, e.Name())
		}
	}
	return alive
}

// pidsDir is where plugins note their processes. Those that are left when the test is over, however it went, are stopped.
func pidsDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() {
		for _, name := range plugins(t, dir) {
			pid, _ := strconv.Atoi(name[strings.LastIndex(name, ".")+1:])
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return dir
}

// freeze stops the plugins that are to answer nothing at all, not even that they should end.
func freeze(t *testing.T, pids string) {
	t.Helper()
	for _, name := range plugins(t, pids) {
		if strings.HasPrefix(name, "discover-is-frozen") {
			pid, err := strconv.Atoi(name[strings.LastIndex(name, ".")+1:])
			require.NoError(t, err)
			require.NoError(t, syscall.Kill(pid, syscall.SIGSTOP))
		}
	}
}

// endWith requires that no plugin is left soon after the process they belong to was stopped.
func endWith(t *testing.T, pids string, exited <-chan error, process *os.Process, signals []syscall.Signal) {
	t.Helper()
	for i, s := range signals {
		if i > 0 {
			time.Sleep(300 * time.Millisecond)
		}
		if err := process.Signal(s); !errors.Is(err, os.ErrProcessDone) {
			require.NoError(t, err)
		}
	}
	select {
	case err := <-exited:
		t.Logf("it ended: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("it still runs")
	}
	gone := time.Now()
	for len(plugins(t, pids)) > 0 && time.Since(gone) < 12*time.Second {
		time.Sleep(20 * time.Millisecond)
	}
	assert.Empty(t, plugins(t, pids))
	t.Logf("%s after it had ended", time.Since(gone).Round(10*time.Millisecond))
}

// A plugin runs in a process of its own, which nothing ends for Marmot on its way out.
func TestNoPluginOutlivesTheServer(t *testing.T) {
	t.Setenv("MARMOT_AUTH_ANONYMOUS_ENABLED", "true")
	t.Setenv("MARMOT_AUTH_ANONYMOUS_ROLE", "admin")
	for _, older := range []bool{false, true} {
		dir := buildLingers(t, older)
		t.Setenv("TEST_PLUGINS_DIR", dir)
		for _, stop := range stops {
			t.Run(fmt.Sprintf("%s older=%v", stop.name, older), func(t *testing.T) {
				db := pgtest.TempDB(t)
				schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
				server, pids := startMarmot(t, db), pidsDir(t)
				add := func(does string) *runs.Schedule {
					s, err := schedules.CreateSchedule(t.Context(), does, "lingers", map[string]any{"pids": pids, "does": does}, "", true, true, false, nil)
					require.NoError(t, err)
					return s
				}
				for _, does := range []string{"reads", "hangs"} {
					_, err := schedules.CreateJobRun(t.Context(), &add(does).ID, "admin")
					require.NoError(t, err)
				}
				add("answers")
				var last atomic.Value
				t.Cleanup(func() {
					if t.Failed() {
						noted, _ := filepath.Glob(filepath.Join(pids, "*"))
						t.Logf("the last query: %v; plugins that ever noted themselves: %v", last.Load(), noted)
						rows, _ := db.Query(context.Background(), `SELECT s.name || ' ' || j.status || ' ' || COALESCE(j.error_message, '') || ' created ' || j.created_at::time || ' claimed ' || COALESCE(j.claimed_at::time::text, '') || ' finished ' || COALESCE(j.finished_at::time::text, '') FROM ingestion_job_runs j JOIN ingestion_schedules s ON s.id = j.schedule_id`)
						jobs, err := pgx.CollectRows(rows, pgx.RowTo[string])
						t.Logf("the runs: %q %v", jobs, err)
					}
				})
				require.Eventually(t, func() bool {
					last.Store("asked at " + time.Now().Format(time.TimeOnly))
					r, err := http.Post(server.url+"/api/v1/query/run", "application/json", strings.NewReader(`{"source": "answers", "statement": "SELECT 1"}`)) //nolint:noctx // a request of this test
					if err == nil {
						body, _ := io.ReadAll(r.Body)
						last.Store(time.Now().Format(time.TimeOnly) + " " + r.Status + " " + string(body))
						_ = r.Body.Close()
					}
					alive := strings.Join(plugins(t, pids), " ")
					return strings.Contains(alive, "query-answers") && strings.Contains(alive, "discover-reads") && strings.Contains(alive, "discover-hangs")
				}, time.Minute, 200*time.Millisecond)
				endWith(t, pids, server.exited, server.cmd.Process, stop.signals)
			})
		}
	}
}

// macOS and Windows have no signal that ends a child with its parent. An older plugin then stays when Marmot is killed, but not when it is told to stop as it works.
func TestNoOlderPluginOutlivesAnOrdinaryStopWhereNothingTiesThem(t *testing.T) {
	t.Setenv("TEST_WITHOUT_PARENT_DEATH_SIGNAL", "yes")
	t.Setenv("TEST_PLUGINS_DIR", buildLingers(t, true))
	db := pgtest.TempDB(t)
	schedules := runs.NewScheduleService(runs.NewSchedulePostgresRepository(db))
	server, pids := startMarmot(t, db), pidsDir(t)
	for _, does := range []string{"reads", "hangs", "is-frozen", "never-validates"} {
		s, err := schedules.CreateSchedule(t.Context(), does, "lingers", map[string]any{"pids": pids, "does": does}, "", true, false, false, nil)
		require.NoError(t, err)
		_, err = schedules.CreateJobRun(t.Context(), &s.ID, "admin")
		require.NoError(t, err)
	}
	require.Eventually(t, func() bool {
		alive := strings.Join(plugins(t, pids), " ")
		return strings.Contains(alive, "validate-never") && strings.Contains(alive, "discover-is-frozen") && strings.Contains(alive, "discover-reads") && strings.Contains(alive, "discover-hangs")
	}, time.Minute, 100*time.Millisecond)
	freeze(t, pids)
	endWith(t, pids, server.exited, server.cmd.Process, []syscall.Signal{syscall.SIGTERM})
}

func TestNoPluginOutlivesAnIngest(t *testing.T) {
	t.Setenv("MARMOT_AUTH_ANONYMOUS_ENABLED", "true")
	t.Setenv("MARMOT_AUTH_ANONYMOUS_ROLE", "admin")
	server := startMarmot(t, pgtest.TempDB(t))
	for _, older := range []bool{false, true} {
		dir := buildLingers(t, older)
		for _, does := range []string{"reads", "hangs"} {
			for _, stop := range stops {
				t.Run(fmt.Sprintf("%s %s older=%v", does, stop.name, older), func(t *testing.T) {
					ingestAndStop(t, server.url, dir, does, stop.signals)
				})
			}
		}
	}
}

// Whoever stops it is told that once, and not that reading failed as well.
func TestNoOlderPluginOutlivesAnIngestThatIsStoppedWhereNothingTiesThem(t *testing.T) {
	t.Setenv("MARMOT_AUTH_ANONYMOUS_ENABLED", "true")
	t.Setenv("MARMOT_AUTH_ANONYMOUS_ROLE", "admin")
	server := startMarmot(t, pgtest.TempDB(t))
	t.Setenv("TEST_WITHOUT_PARENT_DEATH_SIGNAL", "yes")
	dir := buildLingers(t, true)
	for _, does := range []string{"reads", "hangs", "is-frozen"} {
		for _, stop := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
			t.Run(does+" "+stop.String(), func(t *testing.T) {
				said := ingestAndStop(t, server.url, dir, does, []syscall.Signal{stop})
				assert.Contains(t, said, "Stopping")
				assert.NotContains(t, said, "failed")
			})
		}
	}
}

func ingestAndStop(t *testing.T, url, dir, does string, signals []syscall.Signal) string {
	t.Helper()
	// Tests started with nohup or in the background pass that on.
	if signal.Ignored(signals[0]) {
		t.Skip("this signal is ignored here")
	}
	home, pids := t.TempDir(), pidsDir(t)
	// A socket's path may not be long.
	tmp, err := os.MkdirTemp("", "m")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	file := filepath.Join(home, "pipeline.yaml")
	require.NoError(t, os.WriteFile(file, []byte(fmt.Sprintf("name: nightly\nruns:\n  - lingers: {pids: %q, does: %s}\n", pids, does)), 0o600))
	ingest := exec.CommandContext(context.WithoutCancel(t.Context()), os.Args[0], "ingest", "-c", file, "--host", url) //nolint:gosec // G204: this test binary
	said := &bytes.Buffer{}
	ingest.Dir, ingest.Stdout, ingest.Stderr = home, said, said
	ingest.Env = append(os.Environ(), asMarmot+"=1", "HOME="+home, "XDG_CONFIG_HOME="+home, "MARMOT_API_KEY=", "MARMOT_PLUGINS_AUTOINSTALL=false", "MARMOT_PLUGINS_DIR="+dir, "TMPDIR="+tmp)
	require.NoError(t, ingest.Start())
	exited := make(chan error, 1)
	go func() { exited <- ingest.Wait() }()
	t.Cleanup(func() { _ = ingest.Process.Kill() })
	require.Eventually(t, func() bool { return strings.Contains(strings.Join(plugins(t, pids), " "), "discover-") }, time.Minute, 20*time.Millisecond)
	freeze(t, pids)
	endWith(t, pids, exited, ingest.Process, signals)
	loose, err := filepath.Glob(filepath.Join(tmp, "plugin*"))
	require.NoError(t, err)
	assert.Empty(t, loose, "sockets that nothing will clear away")
	return said.String()
}
