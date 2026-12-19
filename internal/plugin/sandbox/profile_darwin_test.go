package sandbox

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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

// TestSeatbeltProfileLeavesOnlyThePluginsOwnPathsOutOfThePrivateDenies checks the denies of private files: a later allow does not win over them, so they must leave out the plugin's binary, the two directories that lead to it, its scratch directory and its grants, and nothing else of its base directory.
func TestSeatbeltProfileLeavesOnlyThePluginsOwnPathsOutOfThePrivateDenies(t *testing.T) {
	base := "/private/var/folders/xy/abc/T/marmot-plugin-1"
	profile := seatbeltProfile(base+"/bin/mp-0123456789ab", base+"/s", []FileGrant{{Path: "/Users/someone/data", Dir: true}, {Path: "/private/var/folders/xy/abc/T/one.csv"}})
	var denies []string
	for _, line := range strings.Split(profile, "\n") {
		if strings.HasPrefix(line, "(deny file-read-data") {
			denies = append(denies, line)
		}
	}
	require.Len(t, denies, len(privateReadPaths))
	for i, deny := range denies {
		assert.Contains(t, deny, "(subpath "+sbplString(privateReadPaths[i])+")")
		for _, own := range []string{
			`(require-not (literal "` + base + `/bin/mp-0123456789ab"))`,
			`(require-not (literal "` + base + `/bin"))`,
			`(require-not (literal "` + base + `"))`,
			`(require-not (subpath "` + base + `/s"))`,
			`(require-not (subpath "/Users/someone/data"))`,
			`(require-not (literal "/private/var/folders/xy/abc/T/one.csv"))`,
		} {
			assert.Contains(t, deny, own)
		}
		assert.NotContains(t, deny, `(subpath "`+base+`")`, "the whole base directory, launch.json with it, was left out of a deny")
		assert.NotContains(t, deny, "launch.json")
	}
	assert.Contains(t, profile, `(allow file-read-data (literal "`+base+`"))`)
	assert.Contains(t, profile, `(allow file-read-data (literal "`+base+`/bin"))`)
	assert.NotContains(t, profile, `(allow file-read* (subpath "`+base+`"))`)
}
