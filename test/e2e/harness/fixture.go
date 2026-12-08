//go:build e2e

package harness

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Fixture is the services a plugin test seeds and points its plugin at, declared in the compose.yml beside the test. Each plugin gets its own compose project so plugins never share state.
type Fixture struct {
	Dir     string
	Project string

	once sync.Once
	err  error
}

// NewFixture returns the fixture for the plugin directory the calling test lives in.
func NewFixture(plugin string) *Fixture {
	return &Fixture{
		Dir:     filepath.Join(Root(), "plugins", plugin),
		Project: "e2e-" + plugin,
	}
}

func (f *Fixture) compose(args ...string) *exec.Cmd {
	full := append([]string{"compose", "-p", f.Project, "-f", filepath.Join(f.Dir, "compose.yml")}, args...)
	cmd := exec.Command("docker", full...)
	cmd.Dir = f.Dir
	return cmd
}

// Up starts the services and waits for their health checks, once per test binary. When they cannot start the test is skipped as SKIP-INFRA with the compose output, never failed.
func (f *Fixture) Up(t testing.TB) {
	t.Helper()
	f.once.Do(func() {
		cmd := f.compose("up", "-d", "--wait", "--wait-timeout", "300", "--quiet-pull")
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		start := time.Now()
		if err := cmd.Run(); err != nil {
			logs, _ := f.compose("logs", "--tail", "40").CombinedOutput()
			f.err = fmt.Errorf("compose up for %s failed after %s: %v\n%s\n%s", f.Project, time.Since(start).Round(time.Second), err, out.String(), logs)
		}
	})
	if f.err != nil {
		t.Skipf("%s %v", InfraPrefix, f.err)
	}
}

// Down removes the services and their volumes. Set E2E_KEEP_FIXTURES=1 to leave them up for debugging.
func (f *Fixture) Down() {
	if os.Getenv("E2E_KEEP_FIXTURES") == "1" {
		return
	}
	_ = f.compose("down", "-v", "--remove-orphans", "--timeout", "5").Run()
}

// Port returns the host port published for a service's container port, as host:port's port half.
func (f *Fixture) Port(t testing.TB, service string, containerPort int) string {
	t.Helper()
	out, err := f.compose("port", service, fmt.Sprint(containerPort)).Output()
	if err != nil {
		t.Fatalf("finding the published port of %s:%d: %v", service, containerPort, err)
	}
	addr := strings.TrimSpace(string(out))
	i := strings.LastIndex(addr, ":")
	if i < 0 {
		t.Fatalf("unexpected port output %q", addr)
	}
	return addr[i+1:]
}

// Exec runs a command in a service container with stdin, failing the test on error.
func (f *Fixture) Exec(t testing.TB, service string, stdin []byte, cmdline ...string) string {
	t.Helper()
	args := append([]string{"exec", "-T", service}, cmdline...)
	cmd := f.compose(args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("exec %v in %s: %v\n%s", cmdline, service, err, out)
	}
	return string(out)
}

// File reads a file from the plugin directory.
func (f *Fixture) File(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.Dir, name))
	if err != nil {
		t.Fatalf("reading %s: %v", name, err)
	}
	return b
}

// Path returns the absolute path of a file in the plugin directory.
func (f *Fixture) Path(name string) string { return filepath.Join(f.Dir, name) }

// Breaking reports whether this run should apply the fixture's break step before running, to prove the test fails when the fixture changes. The runner sets E2E_BREAK_FIXTURE=1 for that check.
func Breaking() bool { return os.Getenv("E2E_BREAK_FIXTURE") == "1" }

// RequireLocal skips a test that needs Marmot to reach fixtures on this machine when the target is remote.
func RequireLocal(t testing.TB, tg *Target) {
	t.Helper()
	if !tg.Local {
		t.Skipf("%s the target is not local, so its plugins cannot reach fixtures on 127.0.0.1", InfraPrefix)
	}
}

// UniqueName returns a name unique to this test run, for pipelines and other objects tests create in a shared Marmot.
func UniqueName(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
}
