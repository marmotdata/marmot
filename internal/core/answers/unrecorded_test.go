package answers

import (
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

// code is what the Go files of a plugin say, without its tests.
func code(t *testing.T, plugin string) string {
	t.Helper()
	var b strings.Builder
	files := os.DirFS(plugin)
	require.NoError(t, fs.WalkDir(files, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		text, err := fs.ReadFile(files, path)
		b.Write(text)
		return err
	}))
	return b.String()
}

// What the table says a plugin leaves out, its code leaves out: a plugin that starts to send one of these fails here until the table is right again.
func TestWhatPluginsLeaveOut(t *testing.T) {
	plugins, err := filepath.Glob("../../../plugins/*/go.mod")
	require.NoError(t, err)
	require.NotEmpty(t, plugins)
	var (
		names   = regexp.MustCompile(`(?:[pP]rovider(?:Name)?\s*=\s*|Providers:\s*\[\]string\{)"([^"]+)"`)
		uses    = regexp.MustCompile(`"(FEEDS|PRODUCES|CONSUMES)"`)
		holds   = regexp.MustCompile(`"(Table|Topic|Queue|Bucket|Collection|Stream)"`)
		pointer = regexp.MustCompile(`pluginsdk\.Relation(Watches|ReachedAt|DeployedFrom|BuiltFrom)\b`)
		found   = map[string]bool{}
	)
	for _, mod := range plugins {
		plugin := filepath.Dir(mod)
		text := code(t, plugin)
		assert.NotRegexp(t, pointer, text, "%s says what watches, leads to or is deployed from something, which the table has as left out", filepath.Base(plugin))
		for _, m := range names.FindAllStringSubmatch(text, -1) {
			if !slices.Contains(Unrecorded([]string{m[1]}, "Table"), UsedBy) {
				continue
			}
			found[m[1]] = true
			// Another plugin may name a store that it reads or writes, which is how a store's users are known
			if !uses.MatchString(text) || !holds.MatchString(text) {
				continue
			}
			assert.NotEqual(t, strings.ToLower(strings.ReplaceAll(m[1], " ", "")), filepath.Base(plugin), "its plugin says who reads or writes it")
		}
	}
	for _, s := range stores {
		assert.True(t, found[s], "no plugin has the provider %s", s)
	}
}

func TestUnrecorded(t *testing.T) {
	assert.Equal(t, []string{WatchedBy, ReachedAt, CalledBy}, Unrecorded([]string{"Kubernetes"}, "namespace"))
	assert.Equal(t, []string{WatchedBy}, Unrecorded([]string{"Kubernetes"}, "CronJob"))
	assert.Empty(t, Unrecorded([]string{"Kubernetes"}, "HelmRelease"))
	assert.Equal(t, []string{UsedBy}, Unrecorded([]string{"Kafka"}, "Topic"))
	assert.Empty(t, Unrecorded([]string{"Snowflake"}, "Table"), "its query history says who uses a table")
	assert.Empty(t, Unrecorded(nil, "Table"))
}
