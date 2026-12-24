package quickstart

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

const question = "Let Marmot see what runs in Docker here? It keeps names, images, ports and folder paths, never passwords or the values of variables. [Y/n] "

// typing plays the script at a terminal of its own, on which somebody answers a line each time they are asked.
func (r *run) typing(t *testing.T, typed string) (string, error) {
	t.Helper()
	return r.typingEarly(t, "", typed)
}

// typingEarly also has something typed before the question.
func (r *run) typingEarly(t *testing.T, early, typed string) (string, error) {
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
	_, err = person.WriteString(early)
	require.NoError(t, err)

	cmd := r.command(t.Context())
	cmd.Stdout, cmd.Stderr = terminal, terminal
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 1}
	require.NoError(t, cmd.Start())
	require.NoError(t, terminal.Close())
	said := make(chan string, 1)
	go func() {
		var out []byte
		answers, b := strings.SplitAfter(typed, "\n"), make([]byte, 4096)
		for asked := 0; ; {
			n, err := person.Read(b)
			out = append(out, b[:n]...)
			if asked < len(answers) && strings.Count(string(out), question) > asked {
				// Enter held down since the question came, which a keyboard repeats only after a while.
				if r.held > 0 {
					_, _ = person.WriteString("\n")
					time.Sleep(660 * time.Millisecond)
				}
				for until := time.Now().Add(r.held); time.Now().Before(until); time.Sleep(33 * time.Millisecond) {
					_, _ = person.WriteString("\n")
				}
				// What comes earlier is thrown away.
				time.Sleep(time.Second)
				_, _ = person.WriteString(answers[asked])
				asked++
			}
			// Reading ends with an error once nobody holds the terminal any more.
			if err != nil {
				break
			}
		}
		said <- strings.ReplaceAll(string(out), "\r\n", "\n")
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
	yes := "\nMARMOT_SEES_DOCKER=1\nMARMOT_DOCKER_GID=998\nMARMOT_DOCKER_SOCKET=/var/run/docker.sock\n"
	no := "\nMARMOT_SEES_DOCKER=\nMARMOT_DOCKER_GID=\nMARMOT_DOCKER_SOCKET=/var/run/docker.sock\n"
	for typed, want := range map[string]string{"\n": yes, "y\n": yes, "YES\n": yes, "n\n": no, "No\n": no, "what?\nn\n": no, "\x04": ""} {
		r := newRun(t, "FAKE_GROUP=998", "MARMOT_SEES_DOCKER=1", "MARMOT_DOCKER_GID=0", "MARMOT_DOCKER_SOCKET=/another")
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

func TestUpForgetsWhatWasTypedBeforeTheQuestion(t *testing.T) {
	for _, early := range []string{"\n", "\n\n", "y\n", "y", "make test\n\n"} {
		r := newRun(t, "FAKE_GROUP=998")
		out, err := r.typingEarly(t, early, "n\n")
		require.NoError(t, err, out)
		assert.Equal(t, 1, strings.Count(out, question), "%q", early)
		assert.Contains(t, r.saved(t), "MARMOT_SEES_DOCKER=\n", "%q", early)
	}

	// Where it cannot be thrown away nobody is asked, or no answer counts.
	for _, stty := range []string{"false", "[ \"$1\" = -g ] && echo saved"} {
		r := newRun(t, "FAKE_GROUP=998")
		// A function, as busybox takes its own stty over the one on the path.
		r.script = "stty() { " + stty + "; }\n" + r.script
		out, err := r.typingEarly(t, "y\n", "y\n")
		require.NoError(t, err, out)
		assert.Empty(t, r.saved(t))
		assert.Contains(t, out, link)
		assert.Equal(t, strings.Contains(stty, "saved"), strings.Contains(out, question))
	}
}

func TestUpTakesNoKeyHeldDownForAnAnswer(t *testing.T) {
	r := newRun(t, "FAKE_GROUP=998")
	r.held = 1200 * time.Millisecond
	out, err := r.typing(t, "n\n")
	require.NoError(t, err, out)
	assert.Contains(t, r.saved(t), "MARMOT_SEES_DOCKER=\n")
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
	assert.Contains(t, r.saved(t), "MARMOT_SEES_DOCKER=1\n")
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
	require.NoError(t, os.WriteFile(filepath.Join(r.home, "marmot", ".env"), []byte("MARMOT_SEES_DOCKER=1\n"), 0o600))
	r.env = append(r.env, "FAKE_PROXY=a-proxy")
	out, err = r.typing(t, "")
	require.NoError(t, err, out)
	assert.NotContains(t, r.asked(t), " rm -sf")
}

func TestUpTakesTheFilterAwayWithoutAYes(t *testing.T) {
	// Answered with no, and not answered at all: the line gone from .env, Ctrl-D and no terminal.
	for name, play := range map[string]func(r *run) (string, error){
		"no":          func(r *run) (string, error) { return r.typing(t, "n\n") },
		"Ctrl-D":      func(r *run) (string, error) { return r.typing(t, "\x04") },
		"no terminal": func(r *run) (string, error) { return r.play(t) },
		"taken back": func(r *run) (string, error) {
			require.NoError(t, os.WriteFile(filepath.Join(r.home, "marmot", ".env"), []byte("MARMOT_SEES_DOCKER=1\nMARMOT_SEES_DOCKER=\n"), 0o600))
			return r.typing(t, "")
		},
	} {
		r := newRun(t, "FAKE_GROUP=998")
		_, err := r.play(t)
		require.NoError(t, err)
		r.env = append(r.env, "FAKE_STATE=running healthy 0", "FAKE_PROXY=a-proxy", "MARMOT_SEES_DOCKER=1")
		out, err := play(r)
		require.NoError(t, err, out)
		assert.Regexp(t, `(?s) rm -sf init marmot\n[^\n]* rm -sf docker-proxy\n[^\n]* up -d --wait\n`, r.asked(t), name)
		assert.NotContains(t, out, "can still see", name)

		require.NoError(t, os.Remove(r.calls+".gone"))
		r.env = append(r.env, "FAKE_STUCK=yes")
		out, err = play(r)
		require.NoError(t, err, out)
		assert.Contains(t, out, "Marmot can still see what runs in Docker", name)
		assert.Contains(t, out, "docker rm -f a-proxy", name)
		assert.Contains(t, out, link, name)
	}
}

func TestUpCountsOnlyAOneAsAYes(t *testing.T) {
	for stored, says := range map[string]bool{"0": true, "no": true, "\"0\"": true, "0 # mine": true, "\nMARMOT_DOCKER_GID=998": false} {
		r := newRun(t, "FAKE_GROUP=998")
		_, err := r.play(t)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(r.home, "marmot", ".env"), []byte("MARMOT_SEES_DOCKER="+stored), 0o600))
		r.env = append(r.env, "FAKE_STATE=running healthy 0", "FAKE_PROXY=a-proxy", "FAKE_STUCK=yes")
		out, err := r.typing(t, "")
		require.NoError(t, err, out)
		assert.True(t, strings.HasSuffix(r.saved(t), "\nMARMOT_DOCKER_GID=\n"), stored)
		assert.Equal(t, says, strings.Contains(r.saved(t), "\nMARMOT_SEES_DOCKER=\n"), stored)
		assert.Contains(t, r.asked(t), " rm -sf docker-proxy\n", stored)
		assert.Contains(t, out, "Marmot can still see what runs in Docker", stored)
		assert.Equal(t, says, strings.Contains(out, "counts as no"), stored)
	}
	r := newRun(t, "FAKE_GROUP=998")
	_, err := r.play(t)
	require.NoError(t, err)
	// The answer's line is gone and the group is still there.
	require.NoError(t, os.WriteFile(filepath.Join(r.home, "marmot", ".env"), []byte("MARMOT_DOCKER_GID=998\n"), 0o600))
	out, err := r.typing(t, "\n")
	require.NoError(t, err, out)
	assert.Contains(t, out, question)
	assert.Contains(t, r.saved(t), "MARMOT_SEES_DOCKER=1\n")

	// Every form of a yes that Compose reads.
	for _, yes := range []string{"MARMOT_SEES_DOCKER=\"1\"", "export MARMOT_SEES_DOCKER=1", "MARMOT_SEES_DOCKER = 1", " MARMOT_SEES_DOCKER=1\t", "MARMOT_SEES_DOCKER=1 # mine"} {
		yes += "\nMARMOT_DOCKER_GID=998\n"
		require.NoError(t, os.WriteFile(filepath.Join(r.home, "marmot", ".env"), []byte(yes), 0o600))
		out, err = r.typing(t, "")
		require.NoError(t, err, out)
		assert.Equal(t, yes, r.saved(t))
		assert.NotContains(t, out, question, yes)
	}
}

func TestUpWritesDownOnlyAPlainSocketPath(t *testing.T) {
	for _, path := range []string{"/run/$HOME/docker.sock", "/run/a b/docker.sock", "/run/\"x\"", "/run/x#y", "/run/ü", "/run/docker.sock\nMARMOT_PORT=1", "/run/docker.sock\n\n."} {
		r := newRun(t, "FAKE_GROUP=0", "FAKE_ROOTLESS= name=rootless", "FAKE_SOCKET="+path)
		out, err := r.typing(t, "\n")
		require.NoError(t, err, out)
		assert.Empty(t, r.saved(t), path)
		assert.Contains(t, out, "the path of Docker's socket has characters other than", path)
		assert.NotContains(t, r.asked(t), " run ", path)
		assert.Contains(t, out, link)
	}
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
	assert.Contains(t, r.saved(t), "MARMOT_DOCKER_GID=0\nMARMOT_DOCKER_SOCKET=/run/user/1000/docker.sock\n")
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
