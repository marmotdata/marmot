package cmd

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/install"
)

func TestSourceNamesListsEverySourceOfThePipeline(t *testing.T) {
	config := plugin.Config{Runs: []plugin.SourceRun{
		{"postgresql": {}},
		{"kafka": {}, "acme/widgets": {}},
		{"postgresql": {}},
	}}
	names := sourceNames(config)
	assert.ElementsMatch(t, []string{"postgresql", "kafka", "acme/widgets", "postgresql"}, names)
}

func TestCorePluginsAmongSkipsCommunityAndDuplicates(t *testing.T) {
	assert.Equal(t, []string{"kafka", "postgresql"}, corePluginsAmong([]string{"acme/widgets", "kafka", "postgresql", "postgresql"}))
}

// The CLI downloads the plugins its pipeline names and no others, so a fresh machine pulls one or two binaries rather than every core plugin.
func TestLoadPluginsDownloadsOnlyTheConfiguredSources(t *testing.T) {
	t.Setenv(plugin.PluginsDirEnvVar, t.TempDir())

	var mu sync.Mutex
	var repos []string
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path, ok := strings.CutPrefix(r.URL.Path, "/v2/plugins/"); ok {
			repo, _, _ := strings.Cut(path, "/")
			mu.Lock()
			repos = append(repos, repo)
			mu.Unlock()
		}
		http.NotFound(w, r)
	}))
	defer registry.Close()

	opts := install.Options{
		Registry:  strings.TrimPrefix(registry.URL, "http://") + "/plugins",
		PlainHTTP: true,
		CacheDir:  t.TempDir(),
	}
	config := plugin.Config{Runs: []plugin.SourceRun{{"postgresql": {}}, {"acme/widgets": {}}}}

	err := loadPlugins(context.Background(), opts, sourceNames(config))
	require.Error(t, err, "the registry has nothing to serve")
	assert.Contains(t, err.Error(), "postgresql")

	mu.Lock()
	defer mu.Unlock()
	require.NotEmpty(t, repos)
	for _, repo := range repos {
		assert.Equal(t, "postgresql", repo)
	}
}

// With automatic installs off, a plugin that is neither in the plugins directory nor cached is an error that says why, and nothing is downloaded.
func TestLoadPluginsWithAutoinstallOffAndNothingCached(t *testing.T) {
	t.Setenv(plugin.PluginsDirEnvVar, t.TempDir())
	t.Setenv("MARMOT_PLUGINS_AUTOINSTALL", "false")

	opts := pluginInstallOptions()
	opts.CacheDir = t.TempDir()
	// Anything reaching for the network would fail differently: this registry does not resolve.
	opts.Registry = "registry.invalid/plugins"

	err := loadPlugins(context.Background(), opts, []string{"postgresql"})
	require.Error(t, err)
	assert.True(t, errors.Is(err, install.ErrNotCached), "got %v", err)
	assert.Contains(t, err.Error(), "postgresql")
}
