// Package sandbox runs a plugin binary Marmot does not trust: confined so it cannot read the host's files, see its environment or open a connection of its own, with every connection and name lookup going through a broker that holds the plugin to the permissions it declared.
package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/go-hclog"
	"github.com/marmotdata/marmot/internal/fault"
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
	// Resources is how a plugin's memory, processes and CPU are held to their limits, and ResourcesReason why it is not ResourcesCgroup and what gives Marmot a cgroup, in words an operator can act on.
	Resources       ResourceControl
	ResourcesReason string
}

// BestEffortDocs is where the docs say what best-effort limits mean and how to get exact ones.
const BestEffortDocs = "https://marmotdata.io/docs/Configure/install-community-plugins#best-effort-limits"

// BestEffort reports whether plugins' limits are best-effort here: no cgroup holds them, so Marmot stops a plugin only for the use it can measure.
func (s Status) BestEffort() bool {
	return s.Level != LevelUnavailable && s.Resources == ResourcesWatchdog
}

// LimitsNote is the one line to tell an operator when plugins' limits are best-effort here, with why and what gives exact ones, or "" when they are exact or no plugin can run.
func (s Status) LimitsNote() string {
	if !s.BestEffort() {
		return ""
	}
	return fmt.Sprintf("Plugin limits are best-effort on this host: %s. See %s", s.ResourcesReason, BestEffortDocs)
}

// ResourceControl is how a plugin's use of memory, processes and CPU is held to its limits.
type ResourceControl string

const (
	// ResourcesCgroup gives each plugin process a cgroup v2 of its own, below a cgroup delegated to Marmot: the kernel holds it to its memory, process and CPU limits exactly.
	ResourcesCgroup ResourceControl = "cgroup"
	// ResourcesWatchdog is the best-effort fallback: Marmot measures the plugin's memory and processes and stops it once what it measures is over, the kernel caps its data segment at twice the memory limit plus 512MiB, and CPU is not limited. Use Marmot cannot measure, such as a memory file the plugin holds only through a mapping where the kernel hides that from Marmot, does not stop the plugin.
	ResourcesWatchdog ResourceControl = "watchdog"
)

// The resources a LimitError names.
const (
	ResourceMemory    = "memory"
	ResourceProcesses = "processes"
	ResourceScratch   = "scratch"
)

// LimitError is the error of a plugin stopped, or refused what it asked for, because it reached one of its resource limits.
type LimitError struct {
	// Resource is ResourceMemory, ResourceProcesses or ResourceScratch.
	Resource string
	// Limit is the limit it reached, in bytes or processes.
	Limit uint64
	// By is what held it to the limit.
	By ResourceControl
	// Likely is set when the plugin crashed for want of memory without saying so, which is how a Go program may die at the data segment cap the watchdog sets at twice the memory limit plus 512MiB.
	Likely bool
	// TooDeep is set when the plugin was stopped for keeping directories in its scratch directory deeper than Marmot measures.
	TooDeep bool
}

func (e *LimitError) Error() string {
	switch {
	case e.Resource == ResourceMemory && e.Likely:
		return fmt.Sprintf("the plugin crashed, most likely because it needed far more than the %s of memory it may use", FormatBytes(e.Limit))
	case e.Resource == ResourceMemory:
		return fmt.Sprintf("the plugin was stopped because it needed more than the %s of memory it may use", FormatBytes(e.Limit))
	case e.Resource == ResourceProcesses:
		return fmt.Sprintf("the plugin reached the %d processes and threads it may run at once", e.Limit)
	case e.TooDeep:
		return fmt.Sprintf("the plugin was stopped because it made directories more than %d deep in its scratch directory, deeper than Marmot measures against the %s it may keep there", maxScratchDepth, FormatBytes(e.Limit))
	default:
		return fmt.Sprintf("the plugin was stopped because it wrote more than the %s a plugin may keep in its scratch directory", FormatBytes(e.Limit))
	}
}

// FormatBytes writes a size the way the limit settings take it, in the largest unit it is a whole number of, such as 8GiB or 1536KiB, and otherwise in bytes.
func FormatBytes(n uint64) string {
	for _, unit := range []struct {
		suffix string
		shift  uint
	}{{"TiB", 40}, {"GiB", 30}, {"MiB", 20}, {"KiB", 10}} {
		if n >= 1<<unit.shift && n%(1<<unit.shift) == 0 {
			return fmt.Sprintf("%d%s", n>>unit.shift, unit.suffix)
		}
	}
	return fmt.Sprintf("%dB", n)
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
	// MemoryBytes caps the memory it uses, not the address space it reserves; zero leaves it uncapped. The plugin's Go runtime is told to collect garbage harder as it nears the cap.
	MemoryBytes uint64 `json:"memory_bytes,omitempty"`
	// CPUs caps its CPU time, in CPUs; zero leaves it uncapped. Only a cgroup can hold a plugin to it.
	CPUs float64 `json:"cpus,omitempty"`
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

// checkFailure describes a self-test that did not pass: how the confined process ended and what it wrote to its standard error, cut short, so a failure on a machine nobody can log in to still says where the process stopped.
func checkFailure(err error, stderr string) error {
	ended := "it ended without reporting that the sandbox holds"
	if err != nil {
		ended = err.Error()
	}
	said := strings.Join(strings.Fields(strings.ReplaceAll(stderr, launcherPrefix, "")), " ")
	if said == "" {
		return fmt.Errorf("%s, with nothing on its standard error", ended)
	}
	if len(said) > maxCheckOutput {
		said = said[:maxCheckOutput] + "..."
	}
	return fmt.Errorf("%s: %s", ended, said)
}

// maxCheckOutput is how much of the self-test's standard error a failure carries.
const maxCheckOutput = 2000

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
	// control is how the limits are held, and kernel, when set, the cgroup that holds them.
	control ResourceControl
	kernel  kernelLimits
	// maxGroup, when positive, is the most processes the watchdog lets the plugin's process group hold.
	maxGroup int
	files    []*os.File
	// own are the host's own files the plugin holds, its binary and launch configuration, which the watchdog leaves out of what it measures as held files.
	own     []fileKey
	capture *lineCapture

	mu        sync.Mutex
	violation *LimitError
	stop      chan struct{}
	closeOnce sync.Once
	// started is Cmd once its process runs. The SDK starts it, so the watchdog may not look at Cmd itself before.
	started atomic.Pointer[exec.Cmd]
	// unwatched is set when the watchdog broke, after which the plugin may not run.
	unwatched atomic.Bool
}

// command makes a command that sets started when it is started, whoever does so.
func (l *Launch) command(name string, args ...string) *exec.Cmd {
	ctx := &startContext{Context: context.Background()}
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: this very binary, with fixed arguments
	ctx.begun = func() {
		if cmd.Process != nil {
			l.started.CompareAndSwap(nil, cmd)
			if l.unwatched.Load() {
				killGroup(cmd)
			}
		}
	}
	return cmd
}

// startContext never ends. Cmd.Start asks a command's context for its end once more after the process was made, on the goroutine that made it, which is the only word of a start that whoever hands a Cmd to others gets.
type startContext struct {
	context.Context
	begun func()
}

func (c *startContext) Done() <-chan struct{} {
	c.begun()
	return nil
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
	limit := l.LimitReached()
	if limit == nil && status.Code(err) == codes.Unavailable {
		// The connection drops as the process dies, which can be before its last words reach the host or the kernel's count of what it did is read, so they are given a moment.
		for deadline := time.Now().Add(exitSettle); limit == nil && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
			limit = l.LimitReached()
		}
	}
	if limit != nil {
		return fmt.Errorf("%w: %w", limit, err)
	}
	if l.unwatched.Load() {
		return fmt.Errorf("Marmot could no longer watch the plugin's limits, so it stopped the plugin: %w", err) //nolint:staticcheck // ST1005: a name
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
	if l.violation == nil {
		return ""
	}
	return l.violation.Error()
}

// LimitReached returns the resource limit the plugin reached, if it reached one: the one the watchdog stopped it for, the one its cgroup held it to, or the one its own runtime reported running out of.
func (l *Launch) LimitReached() *LimitError {
	l.mu.Lock()
	violation := l.violation
	l.mu.Unlock()
	if violation != nil {
		return violation
	}
	resource := ""
	if l.kernel != nil {
		resource = l.kernel.exceeded()
	}
	if resource == "" {
		resource = l.capture.exhausted()
	}
	if resource == "" && l.kernel == nil && l.limits.MemoryBytes > 0 && l.capture.crashedInRuntime() {
		return &LimitError{Resource: ResourceMemory, Limit: l.limits.MemoryBytes, By: l.control, Likely: true}
	}
	switch resource {
	case ResourceMemory:
		if l.limits.MemoryBytes > 0 {
			return &LimitError{Resource: ResourceMemory, Limit: l.limits.MemoryBytes, By: l.control}
		}
	case ResourceProcesses:
		return &LimitError{Resource: ResourceProcesses, Limit: l.limits.Processes, By: l.control}
	}
	return nil
}

// kernelLimits is a cgroup holding one plugin process to its limits.
type kernelLimits interface {
	// exceeded names the resource the kernel held the plugin to, or is "".
	exceeded() string
	remove()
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
		if l.kernel != nil {
			l.kernel.remove()
		}
		removeAll(l.base)
	})
}

// giveUp stops the plugin, now or as soon as it is started: begun stores the command before it reads unwatched, so one of the two always sees the other.
func (l *Launch) giveUp() {
	l.unwatched.Store(true)
	killGroup(l.started.Load())
}

// watch stops the plugin when its scratch directory outgrows its cap or is deeper than the host measures, when it runs more processes than it may where the kernel cannot hold it to an exact number, or when it uses more memory than it may where no cgroup holds it. The per-file limit bounds a single write; this bounds the sum, deleted files the plugin still holds open included. It is best-effort: what the host cannot measure, such as a directory it may not list or a file held only through a mapping the kernel hides from it, is left out of the sum and never stops the plugin.
func (l *Launch) watch() {
	// Nothing holds a plugin to its limits once this has ended
	defer fault.Caught(nil, "Watching a plugin's limits failed, so the plugin was stopped", l.giveUp)
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	var held heldFiles
	for tick := 0; ; tick++ {
		select {
		case <-l.stop:
			return
		case <-ticker.C:
		}
		cmd := l.started.Load()
		if tick%memoryEvery == 0 {
			held = groupHeldFiles(cmd, l.Scratch, l.own)
		}
		var violation *LimitError
		used, tooDeep := scratchUsage(l.Scratch)
		switch {
		case tooDeep || used+held.scratch > l.limits.ScratchBytes:
			violation = &LimitError{Resource: ResourceScratch, Limit: uint64(l.limits.ScratchBytes), By: ResourcesWatchdog, TooDeep: tooDeep} //nolint:gosec // G115: withDefaults makes it positive
		case l.maxGroup > 0 && groupTasks(cmd) > l.maxGroup:
			violation = &LimitError{Resource: ResourceProcesses, Limit: uint64(l.maxGroup), By: ResourcesWatchdog} //nolint:gosec // G115: a small positive count
		case l.kernel == nil && l.limits.MemoryBytes > 0 && tick%memoryEvery == 0 && max(groupMemory(cmd), held.mapped)-held.mapped+held.memory > l.limits.MemoryBytes:
			violation = &LimitError{Resource: ResourceMemory, Limit: l.limits.MemoryBytes, By: ResourcesWatchdog}
		}
		if violation != nil {
			l.mu.Lock()
			l.violation = violation
			l.mu.Unlock()
			killGroup(cmd)
			return
		}
	}
}

// processSlack is the room left above the plugin's own allowance where the kernel counts processes per user and not per sandbox: other programs of the same user must be able to grow by this much while the plugin runs without starving it of threads.
const processSlack = 768

// maxScratchDepth is how many directories deep the host measures a scratch directory. Anything deeper stops the plugin, since walking it would cost the host a descriptor for every level.
const maxScratchDepth = 64

// heldFiles is what the plugin's processes hold open that no directory shows: memory files, which hold memory, and deleted files of the scratch directory's filesystem, which hold disk space.
type heldFiles struct {
	memory  uint64
	scratch int64
	// mapped is the part of memory that groupMemory also sees, in the pages of those memory files the plugin has mapped.
	mapped uint64
}

// fileKey names a file by its device and inode.
type fileKey [2]uint64

// exitSettle is how long Explain waits, for a plugin whose connection dropped, to learn whether it reached a limit.
const exitSettle = 500 * time.Millisecond

// watchInterval is how often the scratch directory is measured, and memoryEvery how many of those go by between two measures of memory, which costs more.
const (
	watchInterval = 100 * time.Millisecond
	memoryEvery   = 3
)

// debugOutput, when set, also receives everything a plugin process writes to its standard error. Tests set it.
var debugOutput io.Writer

// lineCapture keeps the launcher's own lines out of everything the plugin process writes to its standard error.
type lineCapture struct {
	mu    sync.Mutex
	lines []string
	// ran is the resource the plugin's own runtime said it ran out of, if any, and runtimeCrash whether the runtime itself crashed, as Go's may when memory is refused it.
	ran          string
	runtimeCrash bool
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
		if c.ran == "" {
			c.ran = runtimeExhausted(line)
		}
		if bytes.Contains(line, []byte("SIGSEGV: segmentation violation")) || bytes.Contains(line, []byte("unexpected fault address")) {
			c.runtimeCrash = true
		}
	}
	return len(p), nil
}

// runtimeExhausted names the resource a line of a Go program's dying words says it ran out of, or is "".
func runtimeExhausted(line []byte) string {
	switch {
	case bytes.Contains(line, []byte("runtime: out of memory")), bytes.Contains(line, []byte("fatal error: out of memory")), bytes.Contains(line, []byte("fatal error: runtime: cannot allocate memory")):
		return ResourceMemory
	case bytes.Contains(line, []byte("failed to create new OS thread")), bytes.Contains(line, []byte("pthread_create failed")):
		return ResourceProcesses
	}
	return ""
}

func (c *lineCapture) crashedInRuntime() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runtimeCrash
}

func (c *lineCapture) exhausted() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ran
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
	// JoinCgroup tells the launcher to move itself into its cgroup through cgroupFD before anything else, where it could not be started there.
	JoinCgroup bool `json:"join_cgroup,omitempty"`
	// UID and GID are the user and group the launcher maps into its user namespace.
	UID int `json:"uid,omitempty"`
	GID int `json:"gid,omitempty"`
}

// Descriptors the launcher is started with, after the three standard ones.
const (
	binaryFD = 3
	configFD = 4
)

// pluginEnv is the whole environment of a confined plugin, besides the handshake variables the SDK adds. With a memory limit the plugin's Go runtime is given a soft limit below it, so it collects garbage harder before it reaches the hard one.
func pluginEnv(scratch string, limits Limits) []string {
	env := []string{"HOME=" + scratch, "TMPDIR=" + scratch + "/tmp"}
	if limits.MemoryBytes > 0 {
		env = append(env, "GOMEMLIMIT="+strconv.FormatUint(limits.MemoryBytes/10*9, 10))
	}
	return env
}

// keepEnv reports whether the launcher passes a variable on to the plugin: its home and temporary directory, the go-plugin handshake and the marker that tells the SDK its network is brokered. Nothing of the host's own environment is on the list.
func keepEnv(kv string) bool {
	for _, prefix := range []string{"HOME=", "TMPDIR=", "GOMEMLIMIT=", "PLUGIN_", "MARMOT_PLUGIN=", "MARMOT_PLUGIN_NET="} {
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
