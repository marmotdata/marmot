// Package sandbox runs a plugin binary Marmot does not trust: confined so it cannot read the host's files, see its environment or open a connection of its own, with every connection and name lookup going through a broker that holds the plugin to the permissions it declared.
package sandbox

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/go-hclog"
)

// Level is how strongly this machine can confine a plugin.
type Level string

const (
	// LevelNamespaces confines the plugin in user, mount, PID, network, IPC and UTS namespaces of its own, on top of everything LevelRestricted does. Linux only, and not inside a container that forbids new user namespaces.
	LevelNamespaces Level = "namespaces"
	// LevelRestricted confines the plugin with seccomp, Landlock, no_new_privs and an empty environment under the host's own user. It is what a default Docker or Kubernetes container allows.
	LevelRestricted Level = "restricted"
	// LevelSeatbelt confines the plugin with the macOS sandbox.
	LevelSeatbelt Level = "seatbelt"
	// LevelUnavailable means nothing here can confine a plugin, so none is run.
	LevelUnavailable Level = "unavailable"
)

// rank orders the levels by strength. Seatbelt counts as restricted: it shares the host's user and has no namespaces.
func (l Level) rank() int {
	switch l {
	case LevelNamespaces:
		return 2
	case LevelRestricted, LevelSeatbelt:
		return 1
	}
	return 0
}

// AtLeast reports whether l confines at least as strongly as minimum.
func (l Level) AtLeast(minimum Level) bool {
	return l.rank() >= minimum.rank() && l.rank() > 0
}

// Status is what Probe found.
type Status struct {
	Level Level
	// Reason says why the level is not higher, in words an operator can act on. It is empty at LevelNamespaces.
	Reason string
	// LandlockABI is the Landlock version of the kernel, or 0 where there is none.
	LandlockABI int
}

// ErrUnsupportedPlatform is returned on a platform with no sandbox. The error that wraps it says what to run instead.
var ErrUnsupportedPlatform = errors.New("community plugins are not supported on this platform")

// ErrUnavailable is returned when the platform has a sandbox but this machine cannot use it, or not at the level asked for.
var ErrUnavailable = errors.New("the plugin sandbox is not available")

// ErrBinaryChanged is returned when the plugin binary no longer has the checksum it was approved with.
var ErrBinaryChanged = errors.New("the plugin binary is not the one that was approved")

// DockerAdvice is the way to run community plugins where Marmot has no sandbox of its own.
const DockerAdvice = `run the pipeline in the Marmot container instead, which has one: docker run --rm -v "$PWD:/work" -w /work ghcr.io/marmotdata/marmot:latest ingest -c <pipeline-file>`

// UnsupportedPlatformError is the refusal for an operating system Marmot has no sandbox on. It wraps ErrUnsupportedPlatform and gives the command to run instead.
func UnsupportedPlatformError(goos string) error {
	return fmt.Errorf("%w (%s): Marmot can only confine plugins on Linux and macOS; %s", ErrUnsupportedPlatform, goos, DockerAdvice)
}

// FileGrant is one local path the plugin may open, already resolved to where it really is.
type FileGrant struct {
	Path  string `json:"path"`
	Write bool   `json:"write,omitempty"`
	Dir   bool   `json:"dir,omitempty"`
}

// Limits bound what one plugin process may use. A zero field takes its default.
type Limits struct {
	// ScratchBytes caps the plugin's scratch directory and the size of any one file it writes.
	ScratchBytes int64 `json:"scratch_bytes"`
	// OpenFiles caps its file descriptors.
	OpenFiles uint64 `json:"open_files"`
	// Processes caps the processes and threads it may have at once.
	Processes uint64 `json:"processes"`
	// MemoryBytes caps its address space. Zero leaves it uncapped, because a Go binary reserves far more address space than it uses.
	MemoryBytes uint64 `json:"memory_bytes,omitempty"`
}

// Default limits.
const (
	DefaultScratchBytes = 256 << 20
	DefaultOpenFiles    = 1024
	DefaultProcesses    = 256
)

func (l Limits) withDefaults() Limits {
	if l.ScratchBytes <= 0 {
		l.ScratchBytes = DefaultScratchBytes
	}
	if l.OpenFiles == 0 {
		l.OpenFiles = DefaultOpenFiles
	}
	if l.Processes == 0 {
		l.Processes = DefaultProcesses
	}
	return l
}

// Spec describes one plugin process to start.
type Spec struct {
	// Binary is the path of the plugin binary and SHA256 the checksum it was approved with. The bytes that run are the bytes that were hashed.
	Binary string
	SHA256 []byte
	// Files are the local paths the plugin may open, from ResolveFiles.
	Files []FileGrant
	// Limits bound the process.
	Limits Limits
	// Minimum is the weakest level to accept; empty means LevelRestricted.
	Minimum Level
	// Force runs at this level although a stronger one is available. It never weakens below Minimum.
	Force Level
}

// LauncherArg is the hidden first argument that turns the Marmot binary into the launcher of a confined plugin.
const LauncherArg = "__plugin-sandbox"

// checkArg makes the binary report, from inside the sandbox, whether the sandbox holds. Probe uses it.
const checkArg = "__plugin-sandbox-check"

// checkOK is what the check prints when the sandbox holds.
const checkOK = "marmot-sandbox-check: ok"

// launcherPrefix starts every line the launcher writes to its standard error, so the host can tell its failures from the plugin's own output.
const launcherPrefix = "marmot-sandbox: "

// Launch is a prepared plugin process: the command to hand to the plugin SDK, and everything that must be undone afterwards.
type Launch struct {
	// Cmd starts the launcher, which confines itself and then becomes the plugin.
	Cmd *exec.Cmd
	// Level is the level the process runs at.
	Level Level
	// Scratch is the plugin's private directory, its HOME and the parent of its TMPDIR.
	Scratch string

	base   string
	limits Limits
	// maxGroup, when positive, is the most processes the watchdog lets the plugin's process group hold.
	maxGroup int
	files    []*os.File
	capture  *lineCapture

	mu        sync.Mutex
	violation string
	stop      chan struct{}
	closeOnce sync.Once
}

// Logger returns the logger to pass to the plugin SDK. It keeps what the launcher says, so a failure to start can be explained.
func (l *Launch) Logger() hclog.Logger {
	return hclog.New(&hclog.LoggerOptions{Name: "plugin", Level: hclog.Debug, Output: l.capture})
}

// Explain adds to err what the launcher or the watchdog know about why the process failed, if anything.
func (l *Launch) Explain(err error) error {
	if err == nil {
		return nil
	}
	l.mu.Lock()
	violation := l.violation
	l.mu.Unlock()
	if violation != "" {
		return fmt.Errorf("%s: %w", violation, err)
	}
	if said := l.capture.launcher(); said != "" {
		// What the plugin protocol says about a process that never spoke adds nothing to the launcher's own words.
		return fmt.Errorf("the plugin sandbox could not start: %s", said)
	}
	return err
}

// Violation returns why the watchdog stopped the plugin, or "".
func (l *Launch) Violation() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.violation
}

// Close stops whatever is left of the plugin and removes its scratch directory. Call it after the SDK has killed the process, and also when the process was never started.
func (l *Launch) Close() {
	l.closeOnce.Do(func() {
		close(l.stop)
		killGroup(l.Cmd)
		reapGroup(l.Cmd)
		for _, f := range l.files {
			_ = f.Close()
		}
		removeAll(l.base)
	})
}

// watch stops the plugin when its scratch directory outgrows its cap, or when it runs more processes than it may where the kernel cannot hold it to an exact number. The per-file limit bounds a single write; this bounds the sum.
func (l *Launch) watch() {
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-l.stop:
			return
		case <-ticker.C:
		}
		var violation string
		if used := dirSize(l.Scratch); used > l.limits.ScratchBytes {
			violation = fmt.Sprintf("the plugin was stopped because it wrote more than the %d MiB a plugin may keep in its scratch directory", l.limits.ScratchBytes>>20)
		} else if l.maxGroup > 0 && groupSize(l.Cmd) > l.maxGroup {
			violation = fmt.Sprintf("the plugin was stopped because it ran more than the %d processes a plugin may run at once", l.maxGroup)
		}
		if violation != "" {
			l.mu.Lock()
			l.violation = violation
			l.mu.Unlock()
			killGroup(l.Cmd)
			return
		}
	}
}

// watchInterval is how often the scratch directory is measured.
const watchInterval = 100 * time.Millisecond

// debugOutput, when set, also receives everything a plugin process writes to its standard error. Tests set it.
var debugOutput io.Writer

// lineCapture keeps the launcher's own lines out of everything the plugin process writes to its standard error.
type lineCapture struct {
	mu    sync.Mutex
	lines []string
}

func (c *lineCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if debugOutput != nil {
		_, _ = debugOutput.Write(p)
	}
	for _, line := range bytes.Split(p, []byte("\n")) {
		if i := bytes.Index(line, []byte(launcherPrefix)); i >= 0 && len(c.lines) < 8 {
			c.lines = append(c.lines, strings.TrimSpace(string(line[i+len(launcherPrefix):])))
		}
	}
	return len(p), nil
}

func (c *lineCapture) launcher() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.lines, "; ")
}

// launcherConfig is what the host tells the launcher, as JSON on a file descriptor.
type launcherConfig struct {
	Level   Level       `json:"level"`
	Name    string      `json:"name"`
	Args    []string    `json:"args,omitempty"`
	Scratch string      `json:"scratch"`
	Root    string      `json:"root,omitempty"`
	Binary  string      `json:"binary,omitempty"`
	Files   []FileGrant `json:"files,omitempty"`
	Limits  Limits      `json:"limits"`
	Profile string      `json:"profile,omitempty"`
	Check   bool        `json:"check,omitempty"`
}

// Descriptors the launcher is started with, after the three standard ones.
const (
	binaryFD = 3
	configFD = 4
)

// pluginEnv is the whole environment of a confined plugin, besides the handshake variables the SDK adds.
func pluginEnv(scratch string) []string {
	return []string{"HOME=" + scratch, "TMPDIR=" + scratch + "/tmp"}
}

// keepEnv reports whether the launcher passes a variable on to the plugin: its home and temporary directory, the go-plugin handshake and the marker that tells the SDK its network is brokered. Nothing of the host's own environment is on the list.
func keepEnv(kv string) bool {
	for _, prefix := range []string{"HOME=", "TMPDIR=", "PLUGIN_", "MARMOT_PLUGIN=", "MARMOT_PLUGIN_NET="} {
		if strings.HasPrefix(kv, prefix) {
			return true
		}
	}
	return false
}

func filterEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if keepEnv(kv) {
			out = append(out, kv)
		}
	}
	return out
}

// dirSize adds up the files under dir. Errors are skipped: a file that vanishes mid-walk is the normal case.
func dirSize(dir string) int64 {
	var total int64
	var walk func(string, int)
	walk = func(path string, depth int) {
		entries, err := os.ReadDir(path)
		if err != nil || depth > 64 {
			return
		}
		for _, entry := range entries {
			if entry.IsDir() {
				walk(path+"/"+entry.Name(), depth+1)
				continue
			}
			if info, err := entry.Info(); err == nil && info.Mode().IsRegular() {
				total += info.Size()
			}
		}
	}
	walk(dir, 0)
	return total
}

// removeAll removes a scratch tree the plugin may have left unreadable.
func removeAll(dir string) {
	if dir == "" {
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		makeWritable(dir)
		_ = os.RemoveAll(dir)
	}
}

func makeWritable(dir string) {
	entries, _ := os.ReadDir(dir)
	_ = os.Chmod(dir, 0o700) //nolint:gosec // G302: a directory needs its execute bit, and this one is the host's own scratch tree
	for _, entry := range entries {
		if entry.IsDir() {
			makeWritable(dir + "/" + entry.Name())
		}
	}
}

// copyHashed copies src to dst and returns the sha256 of what it copied.
func copyHashed(dst io.Writer, src io.Reader, sum interface {
	io.Writer
	Sum([]byte) []byte
}) ([]byte, error) {
	if _, err := io.Copy(io.MultiWriter(dst, sum), src); err != nil {
		return nil, err
	}
	return sum.Sum(nil), nil
}
