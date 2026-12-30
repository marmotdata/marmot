package webaddresses

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The assets every end-to-end suite expects of its plugin, which is what the server gets of each without any of their services. None may look as if it pointed at a place by what is only its own address, and no plugin has so many pointers at one place that a company would be told of it.
func TestThePluginsOwnAddressesAreNoPointers(t *testing.T) {
	files, err := filepath.Glob("../../../test/e2e/plugins/*/expected.json")
	require.NoError(t, err)
	r := &Reader{hasher: testHasher(t)}
	read, pages := 0, 0
	for _, file := range files {
		plugin := filepath.Base(filepath.Dir(file))
		raw, err := os.ReadFile(file) //nolint:gosec // G304: a file of this repository
		require.NoError(t, err)
		var expected struct {
			Assets []struct {
				MRN         string         `json:"mrn"`
				Name        string         `json:"name"`
				Description string         `json:"description"`
				Metadata    map[string]any `json:"metadata"`
			} `json:"assets"`
		}
		require.NoError(t, json.Unmarshal(placeholder.ReplaceAll(raw, []byte(`": 1`)), &expected), plugin)
		read++
		things := map[string]map[string]bool{}
		for _, a := range expected.Assets {
			page, _ := a.Metadata["url"].(string)
			// The suites compare no links. A plugin that has the url of a thing sends it as a link too
			found := &texts{found: map[int64]pointer{}, own: r.own(a.MRN, a.Name, page, nil, nil)}
			if len(found.own) > 0 && slices.Contains(keys(found.own), true) {
				pages++
			}
			metadata, err := json.Marshal(a.Metadata)
			require.NoError(t, err)
			r.look(found, a.Description)
			r.look(found, string(metadata))
			for _, p := range found.found {
				if things[p.host] == nil {
					things[p.host] = map[string]bool{}
				}
				things[p.host][a.MRN] = true
			}
		}
		for host, of := range things {
			t.Logf("%s: %d at %s", plugin, len(of), host)
			assert.Less(t, len(of), 25, "%s at %s", plugin, host)
		}
	}
	t.Logf("%d plugins, %d things at an address of their own", read, pages)
	assert.Greater(t, read, 100)
	assert.Greater(t, pages, 100)
}

// placeholder stands for a number that a suite knows only once it runs.
var placeholder = regexp.MustCompile(`":\s*\$\{[^}]+\}`)

func keys(m map[int64]bool) []bool {
	out := []bool{}
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// The texts the fakes of the suites answer with, which hold what people write in tickets and pages.
func TestTheFixturesOfThePluginsAreRead(t *testing.T) {
	r := &Reader{hasher: testHasher(t)}
	n, addresses := 0, 0
	require.NoError(t, filepath.WalkDir("../../../test/e2e/plugins", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.Contains(path, "/fixture") {
			return err
		}
		raw, err := os.ReadFile(path) //nolint:gosec // G304: a file of this repository
		if err != nil || len(raw) > maxText {
			return err
		}
		n++
		addressesIn(string(raw), func(a string) bool {
			if p, ok := r.pointer(a); ok {
				addresses++
				assert.NotContains(t, p.host, "@", path)
				assert.Equal(t, strings.ToLower(p.host), p.host, path)
			}
			return true
		})
		return nil
	}))
	t.Logf("%d files, %d addresses", n, addresses)
	assert.Greater(t, addresses, 500)
}
