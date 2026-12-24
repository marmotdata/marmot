package quickstart

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const link = "http://127.0.0.1:8080/setup#a-code"

// fakeDocker writes down what it is asked and answers as the FAKE_ variables say.
const fakeDocker = `#!/bin/sh
echo "$*" >>"$FAKE_CALLS"
case "$*" in
"version "*) [ -z "$FAKE_DOWN" ] || { echo "$FAKE_DOWN" >&2; exit 1; }; echo 29.0.0 ;;
"compose version --short") [ "$FAKE_COMPOSE" != none ] || exit 1; echo "${FAKE_COMPOSE:-5.0.0}" ;;
"inspect -f {{.State.Health.Status}} marmot-id") echo starting ;;
"inspect -f {{.State.Status}} {{.State.Health.Status}} {{.RestartCount}} "*) echo "${FAKE_POSTGRES:-running healthy 0}" ;;
"inspect "*) echo "$FAKE_STATE" ;;
*" run "*) echo "$FAKE_KEY" ;;
*" logs "*" init") printf '%s\n' "$FAKE_INIT" ;;
*" ps -q marmot") echo marmot-id ;;
*" ps "*) [ -z "$FAKE_STATE" ] || echo an-id ;;
*" config") p=${MARMOT_PORT:-$(sed -n 's/^MARMOT_PORT=//p' "$HOME/marmot/.env" 2>/dev/null | tail -n 1)}; printf '      MARMOT_SERVER_PORT: "%s"\n' "${p:-8080}" ;;
"info "*) echo 2026-12-24T03:00:00Z ;;
*" up "*) echo "port $MARMOT_PORT" >>"$FAKE_CALLS"; touch "$FAKE_CALLS.up"; sleep "${FAKE_SLOW:-0}"; exit "${FAKE_UP:-0}" ;;
*" logs "*" marmot") printf '%s\n' "$FAKE_LOG" ;;
*" logs "*" postgres") printf '%s\n' "$FAKE_POSTGRES_LOG" ;;
*" setup-link") cat; echo "Open this link to choose your password: ` + link + `" ;;
esac
`

type run struct {
	home, bin, calls string
	script           string
	env              []string
}

func newRun(t *testing.T, env ...string) *run {
	t.Helper()
	script, err := os.ReadFile("up.sh")
	require.NoError(t, err)
	file, err := os.ReadFile("compose.yaml")
	require.NoError(t, err)
	dir := t.TempDir()
	r := &run{
		home:   filepath.Join(dir, "a home with spaces"),
		bin:    filepath.Join(dir, "bin"),
		calls:  filepath.Join(dir, "calls"),
		script: strings.Replace(string(script), "@compose.yaml@\n", string(file), 1),
		env:    env,
	}
	require.NoError(t, os.Mkdir(r.home, 0o755))
	require.NoError(t, os.Mkdir(r.bin, 0o755))
	r.tool(t, "docker", fakeDocker)
	// Nothing on the machine that runs the tests decides whether a port is free, or gets a browser opened.
	r.tool(t, "curl", "#!/bin/sh\nexit 7\n")
	r.tool(t, "xdg-open", "#!/bin/sh\necho \"browser $1\" >>\"$FAKE_CALLS\"\n")
	r.tool(t, "open", "#!/bin/sh\necho \"browser $1\" >>\"$FAKE_CALLS\"\n")
	return r
}

func (r *run) tool(t *testing.T, name, body string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(r.bin, name), []byte(body), 0o755)) //nolint:gosec // G306: has to run
}

func (r *run) command(ctx context.Context) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "sh")
	cmd.Stdin = strings.NewReader(r.script)
	cmd.Env = append([]string{"HOME=" + r.home, "PATH=" + r.bin + ":/usr/bin:/bin", "FAKE_CALLS=" + r.calls, "DISPLAY=:0"}, r.env...)
	return cmd
}

// play pipes the script into sh, as the pasted line does.
func (r *run) play(t *testing.T) (string, error) {
	t.Helper()
	out, err := r.command(t.Context()).CombinedOutput()
	return string(out), err
}

// asked is what docker and the browser were called with. The browser is started beside the script, so it is given a moment.
func (r *run) asked(t *testing.T) string {
	t.Helper()
	time.Sleep(100 * time.Millisecond)
	b, err := os.ReadFile(r.calls)
	if !errors.Is(err, os.ErrNotExist) {
		require.NoError(t, err)
	}
	return string(b)
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}

func TestUpStartsMarmotAndOpensTheLink(t *testing.T) {
	r := newRun(t)
	out, err := r.play(t)
	require.NoError(t, err, out)
	assert.Contains(t, out, link)
	asked := r.asked(t)
	assert.Contains(t, asked, "up -d --wait\n")
	assert.Contains(t, asked, "browser "+link)

	want, err := os.ReadFile("compose.yaml")
	require.NoError(t, err)
	file := filepath.Join(r.home, "marmot", "compose.yaml")
	got, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got))

	// Changed by its owner, and Marmot runs.
	require.NoError(t, os.WriteFile(file, append(got, "# mine\n"...), 0o600)) //nolint:gosec // G703: a temporary folder of this test
	r.env = append(r.env, "FAKE_STATE=running healthy 3")
	r.tool(t, "curl", "#!/bin/sh\nexit 0\n")
	out, err = r.play(t)
	require.NoError(t, err, out)
	got, err = os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, string(want)+"# mine\n", string(got))
	assert.NotContains(t, r.asked(t), "--force-recreate")
	left, err := os.ReadDir(r.home)
	require.NoError(t, err)
	assert.Len(t, left, 1, "it writes only into its own folder")
}

func TestUpSaysWhatIsMissing(t *testing.T) {
	for name, tc := range map[string]struct{ env, says string }{
		"docker does not run":                  {"FAKE_DOWN=Cannot connect to the Docker daemon", "Docker is not running."},
		"docker is not allowed":                {"FAKE_DOWN=permission denied while trying to connect to the Docker daemon socket", "Your user may not use Docker"},
		"docker's own settings cannot be read": {"FAKE_DOWN=WARNING: open /home/me/.docker/config.json: permission denied\nCannot connect to the Docker daemon", "Docker is not running."},
		"compose is missing":                   {"FAKE_COMPOSE=none", "this machine has none"},
		"compose is too old":                   {"FAKE_COMPOSE=v2.19.1", "this machine has 2.19.1"},
		"compose says no version":              {"FAKE_COMPOSE=dev", "this machine has dev"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRun(t, tc.env)
			out, err := r.play(t)
			require.Error(t, err)
			assert.Contains(t, lastLine(out), tc.says)
			assert.NoDirExists(t, filepath.Join(r.home, "marmot"))
		})
	}

	r := newRun(t)
	require.NoError(t, os.Remove(filepath.Join(r.bin, "docker")))
	cmd := r.command(t.Context())
	sh, err := exec.LookPath("sh")
	require.NoError(t, err)
	cmd.Path = sh
	cmd.Env = append(cmd.Env, "PATH="+r.bin)
	out, err := cmd.CombinedOutput()
	require.Error(t, err)
	assert.Contains(t, string(out), "Marmot needs Docker, which is not on this machine")
}

func TestUpRepairsAStartThatFailed(t *testing.T) {
	for _, state := range []string{"restarting unhealthy 4", "running starting 2", "running unhealthy 0"} {
		r := newRun(t, "FAKE_STATE="+state)
		out, err := r.play(t)
		require.NoError(t, err, out)
		assert.Contains(t, r.asked(t), "up -d --wait --force-recreate\n", state)
	}
}

func TestUpSaysWhyMarmotDidNotStart(t *testing.T) {
	r := newRun(t, "FAKE_UP=1", "FAKE_STATE=restarting unhealthy 4", "FAKE_LOG={\"message\":\"Starting\"}\nError: the encryption key file is damaged. Put it back.")
	out, err := r.play(t)
	require.Error(t, err)
	assert.Equal(t, "Marmot did not start: the encryption key file is damaged. Put it back. Once that is put right, run the same line again.", lastLine(out))
	assert.NotContains(t, r.asked(t), "setup-link")
	assert.Contains(t, r.asked(t), "--since 2026-12-24T03:00:00Z marmot", "an older run's reason is not this one's")

	r = newRun(t, "FAKE_UP=1")
	out, err = r.play(t)
	require.Error(t, err)
	assert.Contains(t, lastLine(out), "internet connection")
}

func TestUpFindsAFreePort(t *testing.T) {
	busy := "#!/bin/sh\ncase \"$*\" in *:8080/|*:8081/) exit 52 ;; esac\nexit 7\n"
	r := newRun(t)
	r.tool(t, "curl", busy)
	out, err := r.play(t)
	require.NoError(t, err, out)
	assert.Contains(t, out, "Port 8080 is taken by another program, so Marmot uses 8082.")
	assert.Contains(t, r.asked(t), "port 8082\n")
	_, err = r.play(t)
	require.NoError(t, err)
	kept, err := os.ReadFile(filepath.Join(r.home, "marmot", ".env"))
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(string(kept), "MARMOT_PORT=8082"))

	r = newRun(t, "MARMOT_PORT=8081")
	r.tool(t, "curl", busy)
	out, err = r.play(t)
	require.Error(t, err)
	assert.Contains(t, out, "Port 8081 is taken by another program. Put another port in the line")
	for _, port := range []string{"0", "08", "99999", "123456", "a"} {
		r = newRun(t, "MARMOT_PORT="+port)
		out, err = r.play(t)
		require.Error(t, err)
		assert.Contains(t, out, "a port is a number from 1 to 65535")
		assert.NoFileExists(t, filepath.Join(r.home, "marmot", ".env"))
	}
}

// The one check that asks a real port with the real curl.
func TestUpSeesATakenPort(t *testing.T) {
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("needs curl")
	}
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	address, err := url.Parse(server.URL)
	require.NoError(t, err)
	free, err := net.Listen("tcp", "127.0.0.1:0") //nolint:noctx // closed at once
	require.NoError(t, err)
	_, freePort, err := net.SplitHostPort(free.Addr().String())
	require.NoError(t, err)
	require.NoError(t, free.Close())
	for port, taken := range map[string]bool{address.Port(): true, freePort: false} {
		r := newRun(t, "MARMOT_PORT="+port, "http_proxy=http://127.0.0.1:1")
		r.tool(t, "curl", "#!/bin/sh\nexec "+curl+" \"$@\"\n")
		out, err := r.play(t)
		assert.Equal(t, taken, err != nil, out)
	}
}

func TestUpLeavesOtherFoldersAlone(t *testing.T) {
	r := newRun(t)
	dir := filepath.Join(r.home, "marmot")
	require.NoError(t, os.Mkdir(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.txt"), nil, 0o600))
	out, err := r.play(t)
	require.Error(t, err)
	assert.Contains(t, out, "already used for something else")
	assert.NoFileExists(t, filepath.Join(dir, "compose.yaml"))

	require.NoError(t, os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {}\n"), 0o600))
	out, err = r.play(t)
	require.Error(t, err)
	assert.Contains(t, out, "not Marmot's")
	assert.NotContains(t, r.asked(t), " up ")

	r.env = append(r.env, "MARMOT_DIR="+filepath.Join(r.home, "my marmot"))
	out, err = r.play(t)
	require.NoError(t, err, out)
	assert.FileExists(t, filepath.Join(r.home, "my marmot", "compose.yaml"))
}

func TestUpWithoutABrowserPrintsTheLink(t *testing.T) {
	r := newRun(t, "SSH_CONNECTION=192.0.2.7 50000 192.0.2.8 22")
	out, err := r.play(t)
	require.NoError(t, err, out)
	assert.Contains(t, out, link)
	assert.Contains(t, lastLine(out), "-L 8080:127.0.0.1:8080")
	assert.NotContains(t, r.asked(t), "browser")
}

func TestUpCanBeStoppedAndGoneOnWith(t *testing.T) {
	r := newRun(t, "FAKE_SLOW=1")
	cmd := r.command(t.Context())
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	require.NoError(t, cmd.Start())
	require.Eventually(t, func() bool { _, err := os.Stat(r.calls + ".up"); return err == nil }, 10*time.Second, 20*time.Millisecond)
	// What Ctrl-C does: the whole group hears it.
	require.NoError(t, syscall.Kill(-cmd.Process.Pid, syscall.SIGINT))
	require.Error(t, cmd.Wait())
	assert.Contains(t, out.String(), "Stopped. ")
	assert.NotContains(t, r.asked(t), "setup-link")
	r.env = nil
	said, err := r.play(t)
	require.NoError(t, err, said)
	assert.Contains(t, said, link)
}

// A download that breaks off does nothing at all.
func TestUpHalfDownloadedDoesNothing(t *testing.T) {
	r := newRun(t)
	r.script = strings.TrimSuffix(r.script, "main\n")
	_, _ = r.play(t)
	assert.Empty(t, r.asked(t))
	assert.NoDirExists(t, filepath.Join(r.home, "marmot"))
}

func TestUpLeavesAFolderBehindALinkAlone(t *testing.T) {
	r := newRun(t)
	theirs := filepath.Join(r.home, "documents")
	require.NoError(t, os.Mkdir(theirs, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(theirs, "thesis.txt"), nil, 0o600))
	require.NoError(t, os.Symlink(theirs, filepath.Join(r.home, "marmot")))
	out, err := r.play(t)
	require.Error(t, err, out)
	assert.NoFileExists(t, filepath.Join(theirs, "compose.yaml"))
}

// Asks the real Compose, which reads the file for the launcher.
func TestUpReadsThePortAsComposeDoes(t *testing.T) {
	docker, err := exec.LookPath("docker")
	if err != nil || exec.CommandContext(t.Context(), docker, "compose", "version").Run() != nil { //nolint:gosec // G204: found on the path
		t.Skip("needs Docker Compose")
	}
	for _, line := range []string{"MARMOT_PORT=8090 # mine\n", "export MARMOT_PORT=8090\n", "MARMOT_PORT = 8090\r\n", "MARMOT_PORT='8090'"} {
		r := newRun(t)
		r.tool(t, "docker", strings.Replace(fakeDocker, "case ", "case \"$*\" in *\" config\") exec "+docker+" \"$@\" ;; esac\ncase ", 1))
		dir := filepath.Join(r.home, "marmot")
		require.NoError(t, os.Mkdir(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".env"), []byte(line), 0o600))
		out, err := r.play(t)
		require.NoError(t, err, out)
		assert.Contains(t, r.asked(t), "port 8090\n", line)
		kept, err := os.ReadFile(filepath.Join(dir, ".env"))
		require.NoError(t, err)
		assert.Equal(t, line, string(kept))
	}
}

func TestUpKnowsADatabaseThatWasNeverMade(t *testing.T) {
	const noKey, offer = "FAKE_KEY=none", "If you have never used this Marmot, delete it with this"
	for _, failure := range []string{
		"FAKE_POSTGRES=running unhealthy 0",
		"FAKE_POSTGRES=restarting starting 2",
		"FAKE_POSTGRES=running starting 3",
		"FAKE_POSTGRES_LOG=2026-12-24 FATAL:  the database system is in recovery mode",
		"FAKE_LOG=Error: pinging database: server error: FATAL: no pg_hba.conf entry for host",
	} {
		out, err := newRun(t, "FAKE_UP=1", "FAKE_STATE=restarting unhealthy 4", failure, noKey).play(t)
		require.Error(t, err)
		assert.Contains(t, lastLine(out), offer, failure)

		// A key means the database has worked, and no answer means nobody knows.
		out, err = newRun(t, "FAKE_UP=1", "FAKE_STATE=restarting unhealthy 4", failure).play(t)
		require.Error(t, err)
		assert.Contains(t, lastLine(out), "Marmot did not start: ", failure)
		assert.NotContains(t, out, "down -v", failure)
	}
	for _, other := range []string{
		"FAKE_POSTGRES=running starting 0",
		"FAKE_POSTGRES=running healthy 3",
		"FAKE_INIT=Error: the folder cannot be written",
		"FAKE_LOG=Error: pinging database: FATAL: password authentication failed for user",
	} {
		out, err := newRun(t, "FAKE_UP=1", "FAKE_STATE=running starting 0", other, noKey).play(t)
		require.Error(t, err)
		assert.NotContains(t, out, "down -v", other)
	}
}

func TestUpShowsWhatIsWrongWithTheFiles(t *testing.T) {
	r := newRun(t)
	r.tool(t, "docker", strings.Replace(fakeDocker, "case ", "case \"$*\" in *\" config\") echo 'yaml: line 3' >&2; exit 1 ;; esac\ncase ", 1))
	out, err := r.play(t)
	require.Error(t, err)
	assert.Contains(t, out, "yaml: line 3")
	assert.Contains(t, lastLine(out), "says why above")
	assert.NotContains(t, out, "MARMOT_PORT")
}
