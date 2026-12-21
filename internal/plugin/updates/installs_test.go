package updates

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/index"
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// installPlugin is a pinned core plugin the install tests use; nothing else in this package touches it.
const installPlugin = "postgresql"

// replica is one Marmot replica's manager on a shared database, with installs faked: they register the plugin without downloading anything.
type replica struct {
	m        *Manager
	mu       sync.Mutex
	installs int
}

func newReplica(t *testing.T, db *pgxpool.Pool, keys []index.PublicKey, opts install.Options) *replica {
	t.Helper()
	if keys == nil {
		pub, _, err := ed25519.GenerateKey(rand.Reader)
		require.NoError(t, err)
		keys = []index.PublicKey{{ID: "test", Key: pub}}
	}
	m, err := New(Config{DB: db, Install: opts, Keys: keys})
	require.NoError(t, err)
	r := &replica{m: m}
	m.install = func(_ context.Context, name string, _ install.ManifestPlugin) error {
		r.mu.Lock()
		r.installs++
		r.mu.Unlock()
		plugin.GetRegistry().Replace(pluginsdk.Meta{ID: name, Name: name}, nil)
		return nil
	}
	require.NoError(t, m.Load(context.Background()))
	return r
}

func setupInstalls(t *testing.T) *pgxpool.Pool {
	t.Helper()
	t.Setenv(plugin.PluginsDirEnvVar, t.TempDir())
	plugin.SetHostVersion("0.15.0")
	t.Cleanup(func() { plugin.SetHostVersion("dev") })
	plugin.GetRegistry().RemoveCore(installPlugin)
	t.Cleanup(func() { plugin.GetRegistry().RemoveCore(installPlugin) })
	return pgtest.TempDB(t)
}

func installRows(t *testing.T, db *pgxpool.Pool, id string) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(context.Background(), `SELECT COUNT(*) FROM core_plugin_installs WHERE plugin_id = $1`, id).Scan(&n))
	return n
}

// Two replicas installing the same plugin at once both succeed, and the installed set holds it once.
func TestEnsureInstalledConcurrentReplicasRecordOneRow(t *testing.T) {
	db := setupInstalls(t)
	a := newReplica(t, db, nil, install.Options{})
	b := newReplica(t, db, nil, install.Options{})

	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := a
			if i%2 == 1 {
				r = b
			}
			errs[i] = r.m.EnsureInstalled(context.Background(), installPlugin, SourcePipeline, "test")
		}(i)
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	assert.Equal(t, 1, installRows(t, db, installPlugin))
	_, err := plugin.GetRegistry().Get(installPlugin)
	assert.NoError(t, err)

	// Once installed and loaded, installing again does nothing at all.
	before := a.installs
	require.NoError(t, a.m.EnsureInstalled(context.Background(), installPlugin, SourcePipeline, "test"))
	assert.Equal(t, before, a.installs)
	assert.True(t, a.m.Installed(installPlugin))
}

// With downloads off and nothing cached, installing fails saying so, and nothing is recorded for other replicas to retry.
func TestEnsureInstalledWithAutoinstallOffAndNothingCached(t *testing.T) {
	db := setupInstalls(t)
	m, err := New(Config{DB: db, Install: install.Options{Offline: true, CacheDir: t.TempDir(), Registry: "registry.invalid/plugins"}, Keys: []index.PublicKey{}})
	require.NoError(t, err)
	require.NoError(t, m.Load(context.Background()))

	err = m.EnsureInstalled(context.Background(), installPlugin, SourcePipeline, "test")
	require.ErrorIs(t, err, install.ErrNotCached)
	assert.Contains(t, err.Error(), installPlugin)
	assert.Equal(t, 0, installRows(t, db, installPlugin))
	assert.False(t, m.Installed(installPlugin))
}

// A plugin in the local plugins directory always counts as installed, and is never downloaded or recorded.
func TestEnsureInstalledLeavesLocalPluginsAlone(t *testing.T) {
	db := setupInstalls(t)
	r := newReplica(t, db, nil, install.Options{})
	require.NoError(t, os.WriteFile(plugin.PluginsDir()+"/marmot-plugin-"+installPlugin, []byte("#!/bin/sh\n"), 0o755)) //nolint:gosec // G306: a test plugin binary must be executable

	require.NoError(t, r.m.EnsureInstalled(context.Background(), installPlugin, SourcePipeline, "test"))
	assert.Zero(t, r.installs)
	assert.Equal(t, 0, installRows(t, db, installPlugin))
	assert.ErrorIs(t, r.m.Remove(context.Background(), installPlugin, "test"), ErrLocalOverride)
}

// compiledSource stands in for a plugin compiled into the Marmot binary.
type compiledSource struct{}

func (compiledSource) Validate(c plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	return c, nil
}

func (compiledSource) Discover(context.Context, plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	return &plugin.DiscoveryResult{}, nil
}

// A plugin compiled into Marmot always counts as installed: it is never downloaded or recorded, a pipeline that used it before is not kept in the installed set, and it cannot be removed.
func TestEnsureInstalledLeavesCompiledInPluginsAlone(t *testing.T) {
	db := setupInstalls(t)
	ctx := context.Background()
	const compiled = "compiled-tutorial"
	require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{ID: compiled, Name: compiled}, compiledSource{}))
	t.Cleanup(func() { plugin.GetRegistry().RemoveCore(compiled) })
	_, err := db.Exec(ctx, `INSERT INTO core_plugin_installs (plugin_id, source, installed_by) VALUES ($1, 'pipeline', 'migration')`, compiled)
	require.NoError(t, err)
	r := newReplica(t, db, nil, install.Options{})

	require.NoError(t, r.m.EnsureInstalled(ctx, compiled, SourcePipeline, "test"))
	assert.Zero(t, r.installs)
	assert.NotContains(t, r.m.InstalledNames(), compiled)
	assert.ErrorIs(t, r.m.Remove(ctx, compiled, "test"), ErrCompiledIn)
	_, err = plugin.GetRegistry().Get(compiled)
	assert.NoError(t, err, "still registered")
}

func TestEnsureInstalledRefusesUnknownAndCommunityPlugins(t *testing.T) {
	db := setupInstalls(t)
	r := newReplica(t, db, nil, install.Options{})
	for _, id := range []string{"not-a-plugin", "acme/widgets", "../etc"} {
		assert.ErrorIs(t, r.m.EnsureInstalled(context.Background(), id, SourcePipeline, "test"), ErrUnknownPlugin, id)
	}
	assert.Zero(t, r.installs)
}

// plugins.preinstall: all puts every pinned plugin in the installed set.
func TestPreinstallAll(t *testing.T) {
	db := setupInstalls(t)
	r := newReplica(t, db, nil, install.Options{})

	require.NoError(t, r.m.Preinstall(context.Background(), []string{PreinstallAll}))
	assert.Equal(t, install.CoreNames(), r.m.InstalledNames())

	// Another replica starting later reads the same set.
	other := newReplica(t, db, nil, install.Options{})
	assert.Equal(t, install.CoreNames(), other.m.InstalledNames())
}

func TestPreinstallNamesAndRejectsUnknown(t *testing.T) {
	db := setupInstalls(t)
	r := newReplica(t, db, nil, install.Options{})

	err := r.m.Preinstall(context.Background(), []string{installPlugin, "not-a-plugin"})
	require.ErrorIs(t, err, ErrUnknownPlugin)
	assert.Equal(t, []string{installPlugin}, r.m.InstalledNames())
}

// A plugin a pipeline uses cannot be removed; once no pipeline uses it, removing it unloads it here and on the other replicas.
func TestRemoveRefusedWhileAPipelineUsesIt(t *testing.T) {
	db := setupInstalls(t)
	ctx := context.Background()
	a := newReplica(t, db, nil, install.Options{CacheDir: t.TempDir()})
	b := newReplica(t, db, nil, install.Options{CacheDir: t.TempDir()})
	require.NoError(t, a.m.EnsureInstalled(ctx, installPlugin, SourcePipeline, "test"))
	require.NoError(t, b.m.EnsureInstalled(ctx, installPlugin, SourcePipeline, "test"))

	_, err := db.Exec(ctx, `INSERT INTO ingestion_schedules (name, plugin_id, cron_expression) VALUES ('orders', $1, '')`, installPlugin)
	require.NoError(t, err)
	assert.ErrorIs(t, a.m.Remove(ctx, installPlugin, "test"), ErrInUse)
	assert.Equal(t, 1, installRows(t, db, installPlugin))

	_, err = db.Exec(ctx, `DELETE FROM ingestion_schedules WHERE name = 'orders'`)
	require.NoError(t, err)
	require.NoError(t, a.m.Remove(ctx, installPlugin, "test"))
	assert.Equal(t, 0, installRows(t, db, installPlugin))
	assert.False(t, a.m.Installed(installPlugin))
	_, err = plugin.GetRegistry().Get(installPlugin)
	assert.Error(t, err, "removed from the registry")

	// The other replica hears of it on its next reconcile and drops what it loaded.
	plugin.GetRegistry().Replace(pluginsdk.Meta{ID: installPlugin, Name: installPlugin}, nil)
	b.m.Reconcile(ctx)
	assert.False(t, b.m.Installed(installPlugin))
	_, err = plugin.GetRegistry().Get(installPlugin)
	assert.Error(t, err)
	b.m.mu.RLock()
	_, loaded := b.m.loaded[installPlugin]
	b.m.mu.RUnlock()
	assert.False(t, loaded)
}

// Reconciling installs on this replica a plugin another replica installed.
func TestReconcileInstallsWhatAnotherReplicaInstalled(t *testing.T) {
	db := setupInstalls(t)
	ctx := context.Background()
	a := newReplica(t, db, nil, install.Options{})
	b := newReplica(t, db, nil, install.Options{})
	require.NoError(t, a.m.EnsureInstalled(ctx, installPlugin, SourceManual, "admin"))

	b.m.Reconcile(ctx)
	assert.Equal(t, 1, b.installs)
	assert.True(t, b.m.Installed(installPlugin))
}

// A plugin released after this Marmot, which the signed index lists for it, installs at the newest version the index offers and is kept like any chosen version.
func TestEnsureInstalledNewerPluginFromIndex(t *testing.T) {
	db := setupInstalls(t)
	ctx := context.Background()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	keys := []index.PublicKey{{ID: "test", Key: pub}}
	r := newReplica(t, db, keys, install.Options{})
	r.m.cfg.IndexEnabled = true
	const newer = "newdb"
	t.Cleanup(func() { plugin.GetRegistry().RemoveCore(newer) })

	assert.ErrorIs(t, r.m.EnsureInstalled(ctx, newer, SourceManual, "admin"), ErrUnknownPlugin, "unknown until the index lists it")

	body, err := json.Marshal(index.Index{
		Version: 1,
		Expires: time.Now().Add(time.Hour),
		Plugins: map[string]index.Plugin{newer: {Versions: []index.Version{
			{Version: "0.1.0", Digest: "sha256:one"},
			{Version: "0.2.0", Digest: "sha256:two"},
			{Version: "0.3.0", Digest: "sha256:three", MarmotVersion: ">=9.0.0"},
		}}},
	})
	require.NoError(t, err)
	sig, err := index.Sign(body, "test", priv)
	require.NoError(t, err)
	_, err = r.m.accept(ctx, body, sig)
	require.NoError(t, err)

	require.NoError(t, r.m.EnsureInstalled(ctx, newer, SourceManual, "admin"))
	pin, ok := r.m.Pin(newer)
	require.True(t, ok)
	assert.Equal(t, "0.2.0", pin.Version, "the newest version for this Marmot")
	assert.Equal(t, "sha256:two", pin.Digest)
	assert.Contains(t, r.m.InstalledNames(), newer)
}

// The migration keeps every core plugin an existing pipeline uses installed, and leaves community plugins to their approvals.
func TestInstallsMigrationSeedsFromPipelines(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	data, err := os.ReadFile("../../store/postgres/migrations/000107_core_plugin_installs.sql")
	require.NoError(t, err)
	up, _, ok := strings.Cut(string(data), "---- create above / drop below ----")
	require.True(t, ok)

	_, err = db.Exec(ctx, `DROP TABLE core_plugin_installs`)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `INSERT INTO ingestion_schedules (name, plugin_id, cron_expression) VALUES
		('a', 'postgresql', ''), ('b', 'postgresql', ''), ('c', 'kafka', ''), ('d', 'acme/widgets', '')`)
	require.NoError(t, err)
	_, err = db.Exec(ctx, up)
	require.NoError(t, err)

	got, err := (&store{db: db}).installs(ctx)
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"postgresql": true, "kafka": true}, got)

	// Running it again changes nothing.
	_, err = db.Exec(ctx, up)
	require.NoError(t, err)
	got, err = (&store{db: db}).installs(ctx)
	require.NoError(t, err)
	assert.Len(t, got, 2)
}

// The catalog lists a plugin released after this Marmot once the signed index lists it for this Marmot, with the summary read from that release's metadata by the digest the index gives.
func TestCatalogListsNewerPluginsFromTheIndex(t *testing.T) {
	db := setupInstalls(t)
	ctx := context.Background()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	r := newReplica(t, db, []index.PublicKey{{ID: "test", Key: pub}}, install.Options{})
	asked := make(chan string, 1)
	r.m.readSummary = func(_ context.Context, _ install.Options, name, digest string) (install.Summary, error) {
		asked <- name + "@" + digest
		return install.Summary{Name: "New DB", Category: "database"}, nil
	}
	body, err := json.Marshal(index.Index{
		Version: 1,
		Expires: time.Now().Add(time.Hour),
		Plugins: map[string]index.Plugin{
			"newdb":   {Versions: []index.Version{{Version: "0.1.0", Digest: "sha256:one"}}},
			"too-new": {Versions: []index.Version{{Version: "0.1.0", Digest: "sha256:x", MarmotVersion: ">=9.0.0"}}},
		},
	})
	require.NoError(t, err)
	sig, err := index.Sign(body, "test", priv)
	require.NoError(t, err)
	_, err = r.m.accept(ctx, body, sig)
	require.NoError(t, err)

	find := func() *CatalogEntry {
		entries, err := r.m.Catalog(ctx)
		require.NoError(t, err)
		var found *CatalogEntry
		for i, e := range entries {
			assert.NotEqual(t, "too-new", e.ID, "a version this Marmot cannot run is not offered")
			if e.ID == "newdb" {
				found = &entries[i]
			}
		}
		return found
	}
	first := find()
	require.NotNil(t, first)
	assert.Equal(t, CatalogIndex, first.Source)
	assert.Equal(t, "newdb@sha256:one", <-asked)
	require.Eventually(t, func() bool {
		e := find()
		return e != nil && e.Summary != nil && e.Summary.Name == "New DB"
	}, 5*time.Second, 10*time.Millisecond)
	assert.Len(t, install.CoreNames(), len(func() []CatalogEntry { e, _ := r.m.Catalog(ctx); return e }())-1)
}
