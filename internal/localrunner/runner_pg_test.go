//go:build linux

package localrunner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/background"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// These tests run the real thing: a child process, a plugin process under it, Postgres and the signed connection between them. They read /proc to see what is running, so they are for Linux; what they check of the pipe is the same everywhere.

const secretSetting = "hunter2-not-for-anyone"

var buildPlugin = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "marmot-localrunner")
	if err != nil {
		return "", err
	}
	pluginDir = dir
	path := filepath.Join(dir, "marmot-plugin-faketools")
	cmd := exec.Command("go", "build", "-o", path, ".")
	cmd.Dir = "../plugin/testdata/faketools"
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("building the fake plugin: %v\n%s", err, out)
	}
	plugin.LoadBinary(path)
	plugin.GetLoadState().MarkReady()
	return path, nil
})

type rig struct {
	// held is what every server reads as all agents being stopped, and unreadable makes reading it fail.
	held, unreadable atomic.Bool
	// switchedBy is read in place of held when it is set.
	switchedBy func(context.Context) (bool, error)

	t         *testing.T
	ctx       context.Context
	db        *pgxpool.Pool
	schedules *runs.ScheduleService
	encryptor *crypto.Encryptor
	state     string
	dir       string
	pluginBin string
	// identity mints for the servers, which have no issuer without it.
	identity Identity
	// connections gives their tools tokens for pipelines that sign in through a connection.
	connections Connections
}

func newRig(t *testing.T) *rig {
	t.Helper()
	db := pgtest.TempDB(t)
	path, err := buildPlugin()
	require.NoError(t, err)
	encryptor, err := crypto.NewEncryptor(bytes.Repeat([]byte{7}, 32))
	require.NoError(t, err)
	return &rig{
		t: t, ctx: context.Background(), db: db, encryptor: encryptor, pluginBin: path,
		schedules: runs.NewScheduleService(runs.NewSchedulePostgresRepository(db)),
		state:     filepath.Join(t.TempDir(), "state"),
		dir:       t.TempDir(),
	}
}

func (r *rig) pipeline(name string) *runs.Schedule {
	r.t.Helper()
	s, err := r.schedules.CreateSchedule(r.ctx, name, "faketools", map[string]any{"state_file": r.state, "note": secretSetting}, "0 3 * * *", true, false, false, nil)
	require.NoError(r.t, err)
	return s
}

// server is one Marmot's local runner. takeover zero keeps the real wait.
func (r *rig) server(replica string, takeover time.Duration) *Runner {
	r.t.Helper()
	return r.serverOpening(replica, takeover, nil)
}

// serverOpening is server with another way to open its hub.
func (r *rig) serverOpening(replica string, takeover time.Duration, open func(context.Context) (*Serving, error)) *Runner {
	r.t.Helper()
	sas := serviceaccount.NewService(serviceaccount.NewPostgresRepository(r.db))
	var runner *Runner
	runner = New(Options{
		Enabled: true, Replica: replica, DB: r.db, LockDSN: r.dsn(), Schedules: r.schedules, Encryptor: r.encryptor, Identity: r.identity, Connections: r.connections,
		Held: func(ctx context.Context) (bool, error) {
			if r.switchedBy != nil {
				return r.switchedBy(ctx)
			}
			if r.unreadable.Load() {
				return false, errors.New("the database is away")
			}
			return r.held.Load(), nil
		},
		Dir: filepath.Join(r.dir, replica), AllowedFilePaths: []string{filepath.Dir(r.state)}, Command: testCommand,
		Open: func(ctx context.Context) (*Serving, error) {
			store := pluginserve.NewStore(r.db)
			keyring, err := pluginserve.LoadKeyring(ctx, store, r.encryptor, pluginserve.KeyConfig{})
			if err != nil {
				return nil, err
			}
			hub := pluginserve.NewHub(keyring, store, func(ctx context.Context, source string) (pluginserve.Owner, error) {
				s, err := r.schedules.GetScheduleByName(ctx, source)
				if err != nil {
					return pluginserve.Owner{}, err
				}
				owner, ok, err := runner.Owner(ctx, s)
				if err == nil && !ok {
					err = fmt.Errorf("%s is not served", source)
				}
				return owner, err
			}, pluginserve.Principals{ServiceAccounts: sas}, pluginserve.HubConfig{ListenAddress: "127.0.0.1:0", MayRunTool: runner.MayRunTool})
			if err := hub.Start(); err != nil {
				return nil, err
			}
			return &Serving{Hub: hub, Keyring: keyring, Close: hub.Stop, Enroller: pluginserve.NewEnroller(keyring, store, r.schedules, hub.Addr().String(), "")}, nil
		},
	})
	if takeover > 0 {
		runner.sup.takeover = takeover
	}
	if open != nil {
		runner.opts.Open = open
	}
	runner.Start()
	r.t.Cleanup(runner.Stop)
	return runner
}

// dsn reaches this test's own database, which the pool's connection string does not name.
func (r *rig) dsn() string {
	c := r.db.Config().ConnConfig
	return fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", c.User, c.Password, c.Host, c.Port, c.Database)
}

func (r *rig) turnOn(runner *Runner, s *runs.Schedule) {
	r.t.Helper()
	_, err := runner.Tools().Set(r.ctx, s.ID, []string{"set_count"}, nil, nil)
	require.NoError(r.t, err)
	runner.sup.poke()
}

func (r *rig) healthy(runner *Runner) int {
	r.t.Helper()
	require.Eventually(r.t, func() bool { return runner.State().Healthy }, 40*time.Second, 20*time.Millisecond, "state: %+v", runner.State())
	return runner.childPID()
}

func (r *Runner) childPID() int {
	r.sup.mu.Lock()
	defer r.sup.mu.Unlock()
	if r.sup.running == nil {
		return 0
	}
	return r.sup.running.child.(*process).cmd.Process.Pid
}

func (r *rig) plan(runner *Runner, source string) (*pluginsdk.ToolPlan, error) {
	entry, err := plugin.GetRegistry().Get("faketools")
	require.NoError(r.t, err)
	hub := runner.Hub()
	if hub == nil {
		return nil, fmt.Errorf("no hub")
	}
	ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
	defer cancel()
	schedule, err := r.schedules.GetScheduleByName(ctx, source)
	require.NoError(r.t, err)
	binding, err := runner.Binding(ctx, schedule.ID)
	if err != nil {
		return nil, err
	}
	call := pluginserve.ToolCall{
		Source: source, ManifestDigest: pluginsdk.ManifestDigest(entry.Meta.Tools), Binding: binding,
		Request: pluginsdk.ToolRequest{Tool: "set_count", Params: map[string]any{"count": 3}, Identity: "user:alice", Origin: "task_run:1"},
	}
	for {
		plan, _, err := hub.PlanTool(ctx, call)
		if notConnected(err) && ctx.Err() == nil {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		return plan, err
	}
}

// notConnected is what the hub answers in the moment between a child saying it is connected and the hub having its session.
func notConnected(err error) bool {
	return err != nil && strings.Contains(err.Error(), pluginserve.ErrNotConnected.Error())
}

// planned plans put_count on a pipeline and returns it approved for the pipeline and settings as they are now.
func (r *rig) planned(runner *Runner, s *runs.Schedule) pluginserve.ToolCall {
	r.t.Helper()
	entry, err := plugin.GetRegistry().Get("faketools")
	require.NoError(r.t, err)
	binding, err := runner.Binding(r.ctx, s.ID)
	require.NoError(r.t, err)
	call := pluginserve.ToolCall{
		Source: s.Name, ID: uuid.NewString(), ManifestDigest: pluginsdk.ManifestDigest(entry.Meta.Tools), Binding: binding,
		Request: pluginsdk.ToolRequest{Tool: "put_count", Params: map[string]any{"count": 3}, Identity: "user:alice", Origin: "task_run:1"},
	}
	plan, _, err := runner.Hub().PlanTool(r.ctx, call)
	require.NoError(r.t, err)
	call.Request.Precondition = plan.Precondition
	now := time.Now().Truncate(time.Second)
	call.Approval = &pluginserve.Approval{ExpiresAt: now.Add(10 * time.Minute), Approvers: []pluginserve.Approver{{UserID: "alice", Name: "alice", ApprovedAt: now}}}
	require.NoError(r.t, runner.Hub().SignApproval(call, call.Approval))
	return call
}

// replaced waits for the child that has caught up with the pipelines' settings.
func (r *rig) replaced(runner *Runner, pid int) int {
	r.t.Helper()
	runner.sup.poke()
	require.Eventually(r.t, func() bool { return runner.childPID() != pid && runner.State().Healthy }, 40*time.Second, 20*time.Millisecond)
	for _, name := range []string{"staging", "prod", "old"} {
		if _, err := r.schedules.GetScheduleByName(r.ctx, name); err == nil {
			_, err = r.plan(runner, name)
			require.NoError(r.t, err)
		}
	}
	return runner.childPID()
}

// isRunning reports whether pid is a process that has not ended; one waiting to be reaped has.
func isRunning(pid int) bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	fields := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
	return fields[0] != "Z" && fields[0] != "X"
}

// inGroup lists the live processes in pid's group but itself, which are the plugins it started.
func inGroup(t *testing.T, group int) []int {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	require.NoError(t, err)
	var pids []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == group {
			continue
		}
		if pgid, err := syscall.Getpgid(pid); err == nil && pgid == group && isRunning(pid) {
			pids = append(pids, pid)
		}
	}
	return pids
}

func gone(t *testing.T, within time.Duration, pids ...int) {
	t.Helper()
	assert.Eventually(t, func() bool { return !slices.ContainsFunc(pids, isRunning) }, within, 10*time.Millisecond, "still running of %v", pids)
}

// lockHolder is the backend whose connection holds the local runner's lock, or zero.
func (r *rig) lockHolder() (pid int) {
	id := background.GenerateLockID(lockName)
	err := r.db.QueryRow(r.ctx, `SELECT pid FROM pg_locks WHERE locktype = 'advisory' AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
		AND classid = (($1::bigint >> 32) & 4294967295)::oid AND objid = ($1::bigint & 4294967295)::oid AND granted`, id).Scan(&pid)
	if !errors.Is(err, pgx.ErrNoRows) {
		require.NoError(r.t, err)
	}
	return pid
}

func TestTheLocalRunnerServesToolsAndStopsWithThem(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := r.pipeline("counter pipeline")
	runner := r.server("one", time.Millisecond)
	time.Sleep(2 * time.Second)
	require.Equal(t, StatusIdle, runner.State().Status)
	require.Nil(t, runner.Hub(), "nothing listens before a tool is on")
	require.Zero(t, r.lockHolder())
	require.Zero(t, runner.childPID())
	require.NoFileExists(t, runner.policyFile())

	r.turnOn(runner, s)
	pid := r.healthy(runner)
	require.NotZero(t, r.lockHolder())
	plan, err := r.plan(runner, s.Name)
	require.NoError(t, err)
	assert.Equal(t, "set to 3", plan.Summary)

	after, err := r.schedules.GetSchedule(r.ctx, s.ID)
	require.NoError(t, err)
	assert.Equal(t, s.Config, after.Config, "enrolment leaves the settings alone")
	assert.Equal(t, "0 3 * * *", after.CronExpression)
	assert.Equal(t, s.Enabled, after.Enabled)
	assert.False(t, after.Served())
	assert.Equal(t, s.UpdatedAt, after.UpdatedAt)

	plugins := inGroup(t, pid)
	require.NotEmpty(t, plugins, "the plugin is in the runner's process group")
	_, err = runner.Tools().Set(r.ctx, s.ID, nil, nil, nil)
	require.NoError(t, err)
	runner.sup.poke()
	require.Eventually(t, func() bool { return runner.State().Status == StatusIdle }, 15*time.Second, 20*time.Millisecond)
	gone(t, time.Second, append(plugins, pid)...)
	assert.Nil(t, runner.Hub())
	assert.Zero(t, r.lockHolder())
}

func TestAKilledRunnerLeavesNoPluginAndComesBack(t *testing.T) {
	// Its plugins must go without the signal Linux would send them, which other systems do not have.
	t.Setenv(withoutParentDeath, "1")
	r := newRig(t)
	s := r.pipeline("p")
	runner := r.server("one", time.Millisecond)
	r.turnOn(runner, s)
	pid := r.healthy(runner)
	_, err := r.plan(runner, s.Name)
	require.NoError(t, err)
	plugins := inGroup(t, pid)
	require.NotEmpty(t, plugins)

	require.NoError(t, syscall.Kill(pid, syscall.SIGKILL))
	gone(t, 2*time.Second, append(plugins, pid)...)
	require.Eventually(t, func() bool { return runner.childPID() != pid && runner.State().Healthy }, 20*time.Second, 20*time.Millisecond)
	assert.Equal(t, 1, runner.State().Restarts)
	_, err = r.plan(runner, s.Name)
	require.NoError(t, err)
}

func TestPluginSocketsGoWithTheRunner(t *testing.T) {
	temp, err := os.MkdirTemp("", "t")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(temp) })
	t.Setenv("TMPDIR", temp)
	t.Setenv(withoutParentDeath, "1")
	// sockets are what is in the runner's folder, and folders every runner's.
	sockets := func() (sockets, folders []string) {
		folders, err := filepath.Glob(filepath.Join(temp, "marmot-s*"))
		require.NoError(t, err)
		for _, f := range folders {
			in, err := filepath.Glob(filepath.Join(f, "plugin*"))
			require.NoError(t, err)
			sockets = append(sockets, in...)
		}
		return sockets, folders
	}
	r := newRig(t)
	s := r.pipeline("p")
	runner := r.server("one", time.Millisecond)
	r.turnOn(runner, s)
	pid := r.healthy(runner)
	_, err = r.plan(runner, s.Name)
	require.NoError(t, err)
	open, was := sockets()
	require.NotEmpty(t, open)
	require.Len(t, was, 1)

	require.NoError(t, syscall.Kill(pid, syscall.SIGKILL))
	require.Eventually(t, func() bool { return runner.childPID() != pid && runner.State().Healthy }, 20*time.Second, 20*time.Millisecond)
	_, now := sockets()
	require.Len(t, now, 1)
	assert.NotEqual(t, was, now)
	runner.Stop()
	_, now = sockets()
	assert.Empty(t, now)
	loose, err := filepath.Glob(filepath.Join(temp, "plugin*"))
	require.NoError(t, err)
	assert.Empty(t, loose)
}

// frameFor prepares a real frame without a supervisor running it, for tests that kill whoever holds the runner.
func (r *rig) frameFor(runner *Runner) *frame {
	r.t.Helper()
	w, err := runner.want(r.ctx)
	require.NoError(r.t, err)
	require.Len(r.t, w.pipelines, 1)
	require.NoError(r.t, runner.open(r.ctx))
	r.t.Cleanup(runner.close)
	f, err := runner.prepare(r.ctx, w)
	require.NoError(r.t, err)
	return f
}

func (r *rig) idleServer(replica string) *Runner {
	runner := r.server(replica, time.Millisecond)
	runner.Stop()
	return runner
}

func TestTheRunnerDiesWithTheServer(t *testing.T) {
	t.Parallel()
	for name, env := range map[string][]string{
		"however it can": nil,
		// The parent-death signal is Linux's alone, so the pipe must be enough without it.
		"by the pipe alone": {withoutParentDeath + "=1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			s := r.pipeline("p")
			runner := r.idleServer("one")
			_, err := runner.Tools().Set(r.ctx, s.ID, []string{"set_count"}, nil, nil)
			require.NoError(t, err)
			f, err := json.Marshal(r.frameFor(runner)) //nolint:gosec // G117: goes down a pipe to the test's own child
			require.NoError(t, err)

			self, err := os.Executable()
			require.NoError(t, err)
			server := exec.Command(self, holdRunner)
			server.Env = append(os.Environ(), env...)
			server.Stdin = bytes.NewReader(append(f, '\n'))
			out, err := server.StdoutPipe()
			require.NoError(t, err)
			require.NoError(t, server.Start())
			t.Cleanup(func() { _ = server.Process.Kill(); _ = server.Wait() })
			lines := bufio.NewScanner(out)
			pid := 0
			for connected := false; !connected || pid == 0; {
				require.True(t, lines.Scan())
				if n, err := strconv.Atoi(lines.Text()); err == nil {
					pid = n
				} else {
					connected = lines.Text() == "connected"
				}
			}
			plugins := inGroup(t, pid)
			require.NotEmpty(t, plugins)

			require.NoError(t, server.Process.Kill())
			gone(t, 2*time.Second, append(plugins, pid)...)
		})
	}
}

func TestTheRunnerDiesWhenThePipeCloses(t *testing.T) {
	t.Setenv(withoutParentDeath, "1")
	r := newRig(t)
	s := r.pipeline("p")
	runner := r.server("one", time.Millisecond)
	r.turnOn(runner, s)
	pid := r.healthy(runner)
	plugins := inGroup(t, pid)
	require.NotEmpty(t, plugins)
	runner.sup.mu.Lock()
	pipe := runner.sup.running.child.(*process).pipe
	runner.sup.mu.Unlock()
	require.NoError(t, pipe.Close())
	gone(t, 2*time.Second, append(plugins, pid)...)
}

func TestTwoServersNeverRunTwoRunners(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := r.pipeline("p")
	one := r.server("one", 0)
	r.turnOn(one, s)
	first := r.healthy(one)
	_, err := r.plan(one, s.Name)
	require.NoError(t, err)
	plugins := inGroup(t, first)

	two := r.server("two", 0)
	require.Eventually(t, func() bool { return two.State().Status == StatusWaiting }, 10*time.Second, 20*time.Millisecond)

	// Only this test's own lock connection, on this test's own database.
	holder := r.lockHolder()
	require.NotZero(t, holder)
	lost := time.Now()
	_, err = r.db.Exec(r.ctx, `SELECT pg_terminate_backend($1)`, holder)
	require.NoError(t, err)

	gone(t, 5*time.Second, append(plugins, first)...)
	t.Logf("the first runner was gone %s after its lock connection", time.Since(lost).Round(time.Millisecond))
	var second *Runner
	require.Eventually(t, func() bool {
		a, b := one.childPID(), two.childPID()
		if a == first {
			// Seen to be gone above; its server has yet to notice.
			a = 0
		}
		require.False(t, a != 0 && b != 0, "two runners at once")
		if a != 0 {
			second = one
		} else if b != 0 {
			second = two
		}
		return second != nil
	}, 60*time.Second, 5*time.Millisecond)
	waited := time.Since(lost)
	t.Logf("%s started the next one %s after", second.opts.Replica, waited.Round(time.Millisecond))
	assert.GreaterOrEqual(t, waited, takeoverWait)
	r.healthy(second)
	_, err = r.plan(second, s.Name)
	require.NoError(t, err)

	// The chain carries on from one server's file to the next, wherever they are.
	second.Stop()
	files, err := AuditFiles(r.ctx, r.db)
	require.NoError(t, err)
	require.Len(t, files, 2)
	assert.Equal(t, files[0].File, files[1].PrevFile)
	assert.NotEmpty(t, files[1].PrevHead)
	dir := t.TempDir()
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(r.dir, f.Replica, auditDirName, f.File))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, f.File), data, 0o600)) //nolint:gosec // G703: the test's own temporary directory
	}
	chain, err := pluginserve.VerifyAuditChain(dir, files)
	require.NoError(t, err)
	assert.Empty(t, chain.Problems)
	assert.Equal(t, 2, chain.Files)

	require.NoError(t, os.Remove(filepath.Join(dir, files[0].File)))
	chain, err = pluginserve.VerifyAuditChain(dir, files)
	require.NoError(t, err)
	require.Len(t, chain.Problems, 1)
	assert.Contains(t, chain.Problems[0], files[0].File)
}

func TestSecretsStayInThePipe(t *testing.T) {
	const serverSecret = "server-encryption-key-value"
	t.Setenv("MARMOT_SERVER_ENCRYPTION_KEY", serverSecret)
	t.Setenv("MARMOT_DATABASE_PASSWORD", serverSecret)
	logs := captureLogs(t)
	r := newRig(t)
	s := r.pipeline("p")
	runner := r.server("one", time.Millisecond)
	r.turnOn(runner, s)
	pid := r.healthy(runner)
	_, err := r.plan(runner, s.Name)
	require.NoError(t, err)

	var keys []string
	require.NoError(t, r.db.QueryRow(r.ctx, `SELECT array_agg(key_lookup) FROM service_account_api_keys`).Scan(&keys))
	require.Len(t, keys, 1)
	for _, p := range append(inGroup(t, pid), pid) {
		for _, what := range []string{"environ", "cmdline"} {
			data, err := os.ReadFile(fmt.Sprintf("/proc/%d/%s", p, what))
			require.NoError(t, err)
			// The one name of Marmot's a plugin has says that it is one, and is the same for everybody.
			data = bytes.ReplaceAll(data, []byte("MARMOT_PLUGIN="), nil)
			for _, secret := range []string{serverSecret, secretSetting, serviceaccount.APIKeyPrefix, "MARMOT_"} {
				// Not NotContains, which would print the environment.
				assert.False(t, bytes.Contains(data, []byte(secret)), "%s of %d holds %s", what, p, secret)
			}
		}
	}

	runner.Stop()
	require.NoError(t, filepath.WalkDir(r.dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), path)
		data, err := os.ReadFile(path) //nolint:gosec // G122: the test's own temporary directory
		require.NoError(t, err)
		for _, secret := range []string{serverSecret, secretSetting, serviceaccount.APIKeyPrefix} {
			assert.NotContains(t, string(data), secret, path)
		}
		return nil
	}))
	for _, secret := range []string{serverSecret, secretSetting, serviceaccount.APIKeyPrefix} {
		assert.NotContains(t, logs.String(), secret, "the log")
	}
	var n int
	require.NoError(t, r.db.QueryRow(r.ctx, `SELECT count(*) FROM service_account_api_keys`).Scan(&n))
	assert.Zero(t, n, "the credential goes with the runner")
}

// captureLogs keeps what this process logs, its runner's own lines included. Call it before newRig, so the logger is put back only once everything that writes to it has stopped.
func captureLogs(t *testing.T) *lockedBuffer {
	logs := &lockedBuffer{}
	before := log.Logger
	log.Logger = zerolog.New(io.MultiWriter(logs, os.Stderr)).Level(zerolog.DebugLevel)
	t.Cleanup(func() { log.Logger = before })
	return logs
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestTheEnrolmentEndpointIsForTheLocalRunnerOnly(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	on, off := r.pipeline("on"), r.pipeline("off")
	runner := r.idleServer("one")
	_, err := runner.Tools().Set(r.ctx, on.ID, []string{"set_count"}, nil, nil)
	require.NoError(t, err)
	first := r.frameFor(runner)

	enrol := func(key, source, pluginID string) error {
		_, err := enrolWith(first.EnrolURL, first.EnrolCertSHA256, key)(r.ctx, pluginserve.EnrolInput{CSR: testCSR(t), Sources: []pluginserve.EnrolSource{{Name: source, PluginID: pluginID, Config: map[string]any{"state_file": "/elsewhere"}}}})
		return err
	}
	require.NoError(t, enrol(first.APIKey, on.Name, "faketools"))
	require.ErrorContains(t, enrol(first.APIKey, off.Name, "faketools"), "403")
	require.ErrorContains(t, enrol(first.APIKey, "new", "faketools"), "403")
	require.ErrorContains(t, enrol(first.APIKey, on.Name, "postgresql"), "403")

	// A service account with every right to serve is still not the local runner.
	sas := serviceaccount.NewService(serviceaccount.NewPostgresRepository(r.db))
	var role string
	require.NoError(t, r.db.QueryRow(r.ctx, `INSERT INTO roles (name, description) VALUES ('server', '') RETURNING id`).Scan(&role))
	_, err = r.db.Exec(r.ctx, `INSERT INTO role_permissions (role_id, permission_id) SELECT $1, id FROM permissions WHERE name = 'serve_ingestion'`, role)
	require.NoError(t, err)
	other, err := sas.Create(r.ctx, serviceaccount.CreateInput{Name: "someone", RoleIDs: []string{role}}, nil)
	require.NoError(t, err)
	key, err := sas.CreateAPIKey(r.ctx, other.ID, "k", nil)
	require.NoError(t, err)
	require.ErrorContains(t, enrol(key.Key, on.Name, "faketools"), "401")
	require.ErrorContains(t, enrol("", on.Name, "faketools"), "401")

	// Another certificate on the port gets nothing sent to it.
	wrong := bytes.Repeat([]byte{1}, 32)
	_, err = enrolWith(first.EnrolURL, wrong, first.APIKey)(r.ctx, pluginserve.EnrolInput{})
	require.ErrorContains(t, err, "not the Marmot that started this runner")
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: insecure()}}
	resp, err := client.Get(strings.TrimSuffix(first.EnrolURL, enrolPath) + "/api/v1/users")
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusNotFound, resp.StatusCode, "nothing else is served")

	for _, s := range []*runs.Schedule{on, off} {
		after, err := r.schedules.GetSchedule(r.ctx, s.ID)
		require.NoError(t, err)
		assert.Equal(t, s, after)
	}

	// The next start's credential replaces this one.
	w, err := runner.want(r.ctx)
	require.NoError(t, err)
	_, err = runner.prepare(r.ctx, w)
	require.NoError(t, err)
	require.ErrorContains(t, enrol(first.APIKey, on.Name, "faketools"), "401")
}

func TestThePolicyFileIsWrittenOnceAndFaultsAreShown(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := r.pipeline("p")
	runner := r.server("one", time.Millisecond)
	r.turnOn(runner, s)
	pid := r.healthy(runner)
	require.FileExists(t, runner.policyFile())

	mine := []byte("deny: [\"p/set_*\"]\n")
	require.NoError(t, os.WriteFile(runner.policyFile(), mine, 0o600))
	require.Eventually(t, func() bool { return runner.childPID() != pid && runner.State().Healthy }, 30*time.Second, 50*time.Millisecond)
	_, err := r.plan(runner, s.Name)
	require.ErrorContains(t, err, "not allowed")
	data, err := os.ReadFile(runner.policyFile())
	require.NoError(t, err)
	assert.Equal(t, mine, data, "an edited file is never overwritten")

	require.NoError(t, os.WriteFile(runner.policyFile(), []byte("denied: []\n"), 0o600))
	require.Eventually(t, func() bool { return runner.State().Status == StatusPolicyInvalid }, 30*time.Second, 50*time.Millisecond)
	assert.Contains(t, runner.State().Message, "denied")
	require.NoError(t, os.WriteFile(runner.policyFile(), nil, 0o600))
	r.healthy(runner)
	_, err = r.plan(runner, s.Name)
	require.NoError(t, err)

	// Every start so far wrote to one file, whose chain holds.
	runner.Stop()
	files, err := AuditFiles(r.ctx, r.db)
	require.NoError(t, err)
	require.Len(t, files, 1)
	chain, err := pluginserve.VerifyAuditChain(runner.auditDir(), files)
	require.NoError(t, err)
	assert.Empty(t, chain.Problems)
	assert.EqualValues(t, files[0].Lines, chain.Lines, "the database has the last line")
}

func TestAPipelineThatStopsBeingServableStopsTheRunner(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	s := r.pipeline("p")
	runner := r.server("one", time.Millisecond)
	r.turnOn(runner, s)
	r.healthy(runner)
	_, err := r.db.Exec(r.ctx, `UPDATE ingestion_schedules SET config = config || '{"audience": "https://nobody.example"}' WHERE id = $1`, s.ID)
	require.NoError(t, err)
	runner.sup.poke()
	require.Eventually(t, func() bool { return runner.State().Status == StatusIdle }, 15*time.Second, 50*time.Millisecond)
	require.Len(t, runner.State().Problems, 1)
	assert.Contains(t, runner.State().Problems[0].Message, "Marmot's own identity")
}

// The approval is genuine and the runner is the real child, restarted with what the pipelines became after it was given.
func TestAnApprovalHoldsOnlyForThePipelineItWasGivenFor(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	save := func(s *runs.Schedule, name, password string, more map[string]any) *runs.Schedule {
		config := map[string]any{"state_file": r.state, "password": password}
		maps.Copy(config, more)
		require.NoError(t, runs.EncryptScheduleConfig(&runs.Schedule{PluginID: "faketools", Config: config}, r.encryptor))
		require.NotEqual(t, password, config["password"])
		var err error
		if s == nil {
			s, err = r.schedules.CreateSchedule(r.ctx, name, "faketools", config, "0 3 * * *", true, false, false, nil)
		} else {
			s, err = r.schedules.UpdateSchedule(r.ctx, s.ID, name, "faketools", config, "0 3 * * *", true, false, false)
		}
		require.NoError(t, err)
		return s
	}
	staging, prod := save(nil, "staging", secretSetting, nil), save(nil, "prod", secretSetting, map[string]any{"note": "prod"})
	runner := r.server("one", time.Millisecond)
	for _, s := range []*runs.Schedule{staging, prod} {
		_, err := runner.Tools().Set(r.ctx, s.ID, []string{"put_count", "set_count"}, nil, nil)
		require.NoError(t, err)
	}
	runner.sup.poke()
	r.healthy(runner)
	refused := func(call pluginserve.ToolCall) {
		t.Helper()
		_, receipt, err := runner.Hub().ExecuteTool(r.ctx, call)
		require.ErrorContains(t, err, "this pipeline has changed since the change was approved; plan it again")
		assert.Nil(t, receipt)
		assert.NoFileExists(t, r.state)
	}

	// Saving the same settings again encrypts them anew, and says nothing new.
	call := r.planned(runner, staging)
	staging = save(staging, "staging", secretSetting, nil)
	pid := r.settled(runner)
	again, err := runner.Binding(r.ctx, staging.ID)
	require.NoError(t, err)
	assert.True(t, call.Binding.Equal(again))
	_, receipt, err := runner.Hub().ExecuteTool(r.ctx, call)
	require.NoError(t, err)
	assert.True(t, receipt.Verified(), receipt.Problem)
	require.NoError(t, os.Remove(r.state))

	// The two swap names, so the approved name is now the other pipeline's.
	call = r.planned(runner, staging)
	save(staging, "old", secretSetting, nil)
	prod = save(prod, "staging", secretSetting, map[string]any{"note": "prod"})
	pid = r.replaced(runner, pid)
	refused(call)

	// An edit in place.
	call = r.planned(runner, prod)
	prod = save(prod, "staging", secretSetting, map[string]any{"note": "elsewhere"})
	pid = r.replaced(runner, pid)
	refused(call)

	// A rotated password.
	call = r.planned(runner, prod)
	prod = save(prod, "staging", "correct horse", map[string]any{"note": "elsewhere"})
	r.replaced(runner, pid)
	refused(call)

	// Planned again, it runs.
	_, receipt, err = runner.Hub().ExecuteTool(r.ctx, r.planned(runner, prod))
	require.NoError(t, err)
	assert.True(t, receipt.Verified(), receipt.Problem)

	// Neither the settings' hash nor anything it was made from is in what the runner wrote.
	hash := hex.EncodeToString(call.Binding.ConfigHash)
	runner.Stop()
	require.NoError(t, filepath.WalkDir(r.dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path) //nolint:gosec // G122: the test's own temporary directory
		require.NoError(t, err)
		assert.NotContains(t, string(data), hash, path)
		assert.NotContains(t, string(data), secretSetting, path)
		return nil
	}))
}

// settled gives the runner time to be replaced if it is going to be, and returns the child there is.
func (r *rig) settled(runner *Runner) int {
	r.t.Helper()
	runner.sup.poke()
	time.Sleep(3 * time.Second)
	return r.healthy(runner)
}

func TestTheRunnerAndItsPluginsAreNotGivenAModelsKey(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "secret")
	t.Setenv("PLUGIN_OWN_TOKEN", "for the plugin")
	plugin.KeepFromPlugins([]string{"OPENAI_API_KEY"})
	t.Cleanup(func() { plugin.KeepFromPlugins(nil) })
	r := newRig(t)
	seen := filepath.Join(filepath.Dir(r.state), "env")
	s, err := r.schedules.CreateSchedule(r.ctx, "p", "faketools", map[string]any{"state_file": r.state, "env_file": seen}, "0 3 * * *", true, false, false, nil)
	require.NoError(t, err)
	runner := r.server("one", time.Millisecond)
	r.turnOn(runner, s)
	pid := r.healthy(runner)
	_, err = r.plan(runner, "p")
	require.NoError(t, err)

	child, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	require.NoError(t, err)
	pluginSaw, err := os.ReadFile(seen) //nolint:gosec // G304: the test's own temporary directory
	require.NoError(t, err)
	for name, env := range map[string]string{"the runner": string(child), "its plugin": string(pluginSaw)} {
		assert.Contains(t, env, "PLUGIN_OWN_TOKEN", name)
		assert.NotContains(t, env, "OPENAI_API_KEY", name)
	}
}
