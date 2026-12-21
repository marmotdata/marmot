//go:build amd64 || arm64

package sandbox

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSelfCheckAtEachLevel(t *testing.T) {
	status := Probe()
	t.Logf("probe: level=%s landlock=%d reason=%q", status.Level, status.LandlockABI, status.Reason)
	if status.Level == LevelUnavailable {
		t.Skipf("no sandbox on this kernel: %s", status.Reason)
	}
	if err := selfCheck(LevelRestricted); err != nil {
		t.Errorf("restricted self-check: %v", err)
	}
	if status.Level == LevelNamespaces {
		if err := selfCheck(LevelNamespaces); err != nil {
			t.Errorf("namespaces self-check: %v", err)
		}
	}
}

// The cap is twice the limit with room for what a Go program maps without using, so it never comes before the memory limit, however small.
func TestTheDataSegmentCapNeverComesBeforeTheMemoryLimit(t *testing.T) {
	assert.Equal(t, uint64(16<<30+512<<20), dataLimit(8<<30))
	assert.Equal(t, uint64(128<<20+512<<20), dataLimit(64<<20))
	assert.Equal(t, ^uint64(0), dataLimit(^uint64(0)-1))
	assert.Equal(t, ^uint64(0), dataLimit(^uint64(0)/2))
}

// Probe always says how resources are held, and why not by a cgroup when they are not.
func TestProbeReportsTheResourceControl(t *testing.T) {
	status := Probe()
	if status.Level == LevelUnavailable {
		t.Skipf("no sandbox here: %s", status.Reason)
	}
	switch status.Resources {
	case ResourcesCgroup:
		assert.Empty(t, status.ResourcesReason)
	case ResourcesWatchdog:
		assert.Regexp(t, `Delegate=yes|writable-cgroups=true`, status.ResourcesReason, "the reason says what gives Marmot a cgroup")
		assert.True(t, status.BestEffort())
		assert.Contains(t, status.LimitsNote(), status.ResourcesReason)
	default:
		t.Fatalf("Probe reported no resource control: %+v", status)
	}
	t.Logf("resources held by %s: %s", status.Resources, status.ResourcesReason)
}

// Each plugin process gets a cgroup of its own with its limits, and the cgroup goes with the launch.
func TestAPluginsCgroupHoldsItsLimitsAndGoesWithIt(t *testing.T) {
	if Probe().Resources != ResourcesCgroup {
		t.Skip("no delegated cgroup here; run the test binary under systemd-run --user --scope -p Delegate=yes")
	}
	launch, err := prepare(Spec{Binary: "/proc/self/exe", Limits: Limits{MemoryBytes: 64 << 20, Processes: 32, CPUs: 0.5}}, Probe().Level, []string{checkArg})
	if err != nil {
		t.Fatal(err)
	}
	cg, ok := launch.kernel.(*pluginCgroup)
	if !ok {
		t.Fatalf("the launch has no cgroup: %#v", launch.kernel)
	}
	read := func(file string) string {
		data, err := os.ReadFile(filepath.Join(cg.dir, file))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(data))
	}
	assert.Equal(t, "67108864", read("memory.max"))
	assert.Equal(t, "32", read("pids.max"))
	assert.Equal(t, "50000 100000", read("cpu.max"))
	// Started straight into its cgroup, or, where clone3 is refused, told to move itself there with the cgroup's process list open for it.
	assert.Equal(t, !pluginCgroupsJoin, launch.Cmd.SysProcAttr.UseCgroupFD)
	assert.Equal(t, pluginCgroupsJoin, len(launch.Cmd.ExtraFiles) == 3)
	launch.Close()
	_, err = os.Stat(cg.dir)
	assert.True(t, os.IsNotExist(err), "the plugin's cgroup was left behind")
}

// Where a process cannot be started straight into a cgroup, as under Docker's default seccomp profile, the launcher moves itself into the plugin's cgroup before the plugin runs.
func TestALauncherJoinsItsCgroupWhereItCannotBeStartedInIt(t *testing.T) {
	if Probe().Resources != ResourcesCgroup {
		t.Skip("no delegated cgroup here; run the test binary under systemd-run --user --scope -p Delegate=yes")
	}
	saved := pluginCgroupsJoin
	pluginCgroupsJoin = true
	t.Cleanup(func() { pluginCgroupsJoin = saved })
	launch, err := prepare(Spec{Binary: "/proc/self/exe", Limits: Limits{Processes: 32}}, Probe().Level, []string{checkArg})
	require.NoError(t, err)
	defer launch.Close()
	cg, ok := launch.kernel.(*pluginCgroup)
	require.True(t, ok, "the launch has no cgroup")
	assert.False(t, launch.Cmd.SysProcAttr.UseCgroupFD)
	var stdout bytes.Buffer
	launch.Cmd.Stdout = &stdout
	require.NoError(t, launch.Cmd.Run())
	assert.Contains(t, stdout.String(), checkOK)
	peak, err := os.ReadFile(filepath.Join(cg.dir, "pids.peak"))
	if err != nil {
		t.Skipf("this kernel has no pids.peak to show the cgroup held the process: %v", err)
	}
	assert.NotEqual(t, "0", strings.TrimSpace(string(peak)), "nothing ran in the plugin's cgroup")
}
