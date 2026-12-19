package sandbox

import (
	"os"
	"testing"
)

// TestWriteSeatbeltProfile writes the profile a plugin would run under to MARMOT_SANDBOX_PROFILE_OUT, for the binary and scratch directory named by MARMOT_SANDBOX_PROFILE_BINARY and MARMOT_SANDBOX_PROFILE_SCRATCH. The macOS workflow runs a small program under it to find which layer of the profile stops a program from starting; it asserts nothing and skips unless asked.
func TestWriteSeatbeltProfile(t *testing.T) {
	out := os.Getenv("MARMOT_SANDBOX_PROFILE_OUT")
	if out == "" {
		t.Skip("MARMOT_SANDBOX_PROFILE_OUT is not set")
	}
	profile := seatbeltProfile(os.Getenv("MARMOT_SANDBOX_PROFILE_BINARY"), os.Getenv("MARMOT_SANDBOX_PROFILE_SCRATCH"), nil)
	if err := os.WriteFile(out, []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}
}
