package quickstart

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

const question = "Let Marmot see what runs in Docker here? It reads names, images and ports, never passwords. [Y/n] "

// typing plays the script at a terminal of its own, on which somebody types.
func (r *run) typing(t *testing.T, typed string) (string, error) {
	t.Helper()
	person, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	require.NoError(t, err)
	defer func() { _ = person.Close() }()
	fd := int(person.Fd()) //nolint:gosec // G115: a file descriptor
	require.NoError(t, unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0))
	n, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	require.NoError(t, err)
	terminal, err := os.OpenFile("/dev/pts/"+strconv.Itoa(n), os.O_RDWR|syscall.O_NOCTTY, 0)
	require.NoError(t, err)
	_, err = person.WriteString(typed)
	require.NoError(t, err)

	cmd := r.command(t.Context())
	cmd.Stdout, cmd.Stderr = terminal, terminal
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 1}
	require.NoError(t, cmd.Start())
	require.NoError(t, terminal.Close())
	said := make(chan string, 1)
	go func() {
		// Reading ends with an error once nobody holds the terminal any more.
		b, _ := io.ReadAll(person)
		said <- strings.ReplaceAll(string(b), "\r\n", "\n")
	}()
	err = cmd.Wait()
	return <-said, err
}

func (r *run) saved(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.home, "marmot", ".env"))
	if !os.IsNotExist(err) {
		require.NoError(t, err)
	}
	return string(b)
}

func TestUpAsksOnceWhetherMarmotMaySeeDocker(t *testing.T) {
	yes := "\nCOMPOSE_PROFILES=docker\nDOCKER_GID=998\nDOCKER_SOCKET=/var/run/docker.sock\n"
	no := "\nCOMPOSE_PROFILES=\nDOCKER_GID=\nDOCKER_SOCKET=/var/run/docker.sock\n"
	for typed, want := range map[string]string{"\n": yes, "y\n": yes, "YES\n": yes, "n\n": no, "No\n": no, "what?\nn\n": no, "\x04": ""} {
		r := newRun(t, "FAKE_GROUP=998", "DOCKER_GID=0", "DOCKER_SOCKET=/another")
		out, err := r.typing(t, typed)
		require.NoError(t, err, out)
		assert.Contains(t, out, link)
		assert.Equal(t, 1+strings.Count(typed, "?"), strings.Count(out, question), typed)
		assert.Equal(t, want, r.saved(t), typed)
		assert.Equal(t, want == yes, strings.Contains(r.asked(t), "socket /var/run/docker.sock"), typed)
		if want == "" {
			continue
		}
		out, err = r.typing(t, "\n")
		require.NoError(t, err, out)
		assert.NotContains(t, out, question)
		assert.Equal(t, want, r.saved(t))
	}
}

func TestUpWithoutATerminalCountsAsNo(t *testing.T) {
	r := newRun(t, "FAKE_GROUP=998")
	out, err := r.play(t)
	require.NoError(t, err, out)
	assert.NotContains(t, out, question)
	assert.Empty(t, r.saved(t), "whoever comes to a terminal later is asked")
	assert.NotContains(t, r.asked(t), " run ", "nothing touches the socket")

	// Marmot runs by now, so its containers are made anew and not replaced.
	r.env = append(r.env, "FAKE_STATE=running healthy 0")
	out, err = r.typing(t, "\n")
	require.NoError(t, err, out)
	assert.Contains(t, r.saved(t), "COMPOSE_PROFILES=docker\n")
	assert.Regexp(t, `(?s) rm -sf init marmot\n[^\n]* up -d --wait\n`, r.asked(t))
}

func TestUpTakesNothingDownThatRuns(t *testing.T) {
	// Nothing changes with a first no.
	r := newRun(t, "FAKE_GROUP=998")
	_, err := r.play(t)
	require.NoError(t, err)
	r.env = append(r.env, "FAKE_STATE=running healthy 0")
	out, err := r.typing(t, "n\n")
	require.NoError(t, err, out)
	assert.NotContains(t, r.asked(t), " rm -sf")

	// Whatever reads Docker fails all the time, and Marmot is well.
	require.NoError(t, os.WriteFile(filepath.Join(r.home, "marmot", ".env"), []byte("COMPOSE_PROFILES=docker\n"), 0o600))
	r.env = append(r.env, "FAKE_PROXY=a-proxy")
	out, err = r.typing(t, "")
	require.NoError(t, err, out)
	assert.NotContains(t, r.asked(t), " rm -sf")

	// A later no takes away what an earlier yes started.
	require.NoError(t, os.Remove(filepath.Join(r.home, "marmot", ".env")))
	out, err = r.typing(t, "n\n")
	require.NoError(t, err, out)
	assert.Regexp(t, `(?s) rm -sf init marmot\n[^\n]* rm -sf docker-proxy\n[^\n]* up -d --wait\n`, r.asked(t))
}

func TestUpDoesNotAskWhereItCannotKeepTheAnswer(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root may write anywhere")
	}
	r := newRun(t, "FAKE_GROUP=998")
	_, err := r.play(t)
	require.NoError(t, err)
	dir := filepath.Join(r.home, "marmot")
	require.NoError(t, os.Chmod(dir, 0o555))                       //nolint:gosec // G302: a folder of this test
	t.Cleanup(func() { require.NoError(t, os.Chmod(dir, 0o755)) }) //nolint:gosec // G302: a folder of this test
	r.env = append(r.env, "FAKE_STATE=running healthy 0")
	out, err := r.typing(t, "\n")
	require.NoError(t, err, out)
	assert.NotContains(t, out, question)
	assert.Contains(t, out, link)
	assert.NotContains(t, r.asked(t), " rm -sf")
}

func TestUpPutsMarmotBackWhenStoppedAfterAYes(t *testing.T) {
	r := newRun(t, "FAKE_GROUP=998")
	_, err := r.play(t)
	require.NoError(t, err)
	require.NoError(t, os.Remove(r.calls+".up"))
	r.env = append(r.env, "FAKE_STATE=running healthy 0")
	r.tool(t, "docker", strings.Replace(fakeDocker, `case "$*" in`, `case "$*" in
*" up -d --wait") kill -INT "$PPID"; sleep 1; exit 1 ;;`, 1))
	_, err = r.typing(t, "\n")
	require.Error(t, err)
	assert.Regexp(t, `(?s) up -d --wait\n.* up -d marmot\n`, r.asked(t))
}

func TestUpFindsTheSocketOfADockerWithoutRoot(t *testing.T) {
	r := newRun(t, "FAKE_GROUP=0", "FAKE_ROOTLESS= name=rootless")
	out, err := r.typing(t, "\n")
	require.NoError(t, err, out)
	assert.Contains(t, r.saved(t), "DOCKER_GID=0\nDOCKER_SOCKET=/run/user/1000/docker.sock\n")
	assert.Contains(t, r.asked(t), "socket /run/user/1000/docker.sock\n")
}

func TestUpStartsMarmotWhenDockerCannotBeSeen(t *testing.T) {
	r := newRun(t, "FAKE_GROUP=")
	out, err := r.typing(t, "\n")
	require.NoError(t, err, out)
	assert.Contains(t, out, "Docker's socket could not be opened, so Marmot starts without seeing what runs here.")
	assert.Contains(t, out, link)
	assert.Empty(t, r.saved(t))
}

func TestUpAsksNothingOfAComposeFileFromBefore(t *testing.T) {
	r := newRun(t, "FAKE_GROUP=998")
	before, _, _ := strings.Cut(r.file, "  # Runs only after a yes")
	r.script = strings.Replace(r.script, r.file, before, 1)
	out, err := r.typing(t, "\n")
	require.NoError(t, err, out)
	assert.NotContains(t, out, question)
	assert.Empty(t, r.saved(t))
}
