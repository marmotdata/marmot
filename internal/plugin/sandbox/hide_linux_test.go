package sandbox

import (
	"os/exec"
	"testing"
)

// TestAHiddenMarmotStillUsesNamespaces guards the strongest level: a launch the kernel refuses falls back to a weaker one without failing, so nothing else would show it.
func TestAHiddenMarmotStillUsesNamespaces(t *testing.T) {
	if out, err := exec.Command("unshare", "-U", "-r", "-m", "true").CombinedOutput(); err != nil {
		t.Skipf("no user namespaces here: %v %s", err, out)
	}
	if status := Probe(); status.Level != LevelNamespaces {
		t.Fatalf("level %s: %s", status.Level, status.Reason)
	}
}
