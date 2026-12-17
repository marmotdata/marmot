//go:build amd64 || arm64

package sandbox

import "testing"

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
