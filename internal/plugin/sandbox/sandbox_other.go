//go:build !darwin && !(linux && (amd64 || arm64))

package sandbox

import (
	"os"
	"os/exec"
	"runtime"
)

// Probe reports that this platform has no sandbox.
func Probe() Status {
	return Status{Level: LevelUnavailable, Reason: UnsupportedPlatformError(runtime.GOOS).Error()}
}

// Prepare refuses: without a sandbox no community plugin runs. The error says what to run instead.
func Prepare(Spec) (*Launch, error) {
	return nil, UnsupportedPlatformError(runtime.GOOS)
}

// IsLauncher reports false: there is no launcher on this platform.
func IsLauncher([]string) bool { return false }

// RunLauncher does nothing on this platform.
func RunLauncher() {}

func killGroup(*exec.Cmd) {}

func groupSize(*exec.Cmd) int { return 0 }

func groupMemory(*exec.Cmd) uint64 { return 0 }

func groupTasks(*exec.Cmd) int { return 0 }

// reapGroup does nothing here: the system's first process collects the plugin's dead processes.
func reapGroup(*exec.Cmd) {}

func groupHeldFiles(*exec.Cmd, string, []fileKey) heldFiles { return heldFiles{} }

func scratchUsage(string) (int64, bool) { return 0, false }

func removeAll(dir string) {
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
}
