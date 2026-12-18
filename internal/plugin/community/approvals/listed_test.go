package approvals

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin/sandbox"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

func listedEntry(namespace, name, repositoryID string, versions ...string) RegistryEntry {
	e := RegistryEntry{Namespace: namespace, Name: name}
	e.Repository.ID = json.Number(repositoryID)
	for _, v := range versions {
		e.Versions = append(e.Versions, RegistryVersion{Version: v})
	}
	return e
}

func TestListedPluginsNamesOnlyPluginsTheListingNames(t *testing.T) {
	listing := []RegistryEntry{
		listedEntry("kelp-data", "warehouse", "812345", "0.1.0", "0.2.0"),
		listedEntry("kelp-data", "lakehouse", "812346", "1.0.0"),
		listedEntry("tern", "queue", "900001", "0.3.0"),
	}
	records := []Record{
		{ID: "kelp-data/warehouse", Version: "0.2.0", RepositoryID: "812345", Enabled: true},
		// Approved from an image the listing does not name.
		{ID: "someone/internal-billing", Version: "1.0.0", RepositoryID: "700001", Enabled: true},
		// The listed name, but built in another repository.
		{ID: "kelp-data/lakehouse", Version: "1.0.0", RepositoryID: "999999", Enabled: true},
		// Listed, but its running version is not one the listing offers.
		{ID: "tern/queue", Version: "0.4.0-internal", RepositoryID: "900001", Enabled: true},
	}
	disabled := Record{ID: "kelp-data/warehouse", Version: "0.2.0", RepositoryID: "812345", Enabled: false}

	assert.Equal(t, []ListedPlugin{
		{ID: "kelp-data/warehouse", Version: "0.2.0"},
		{ID: "tern/queue"},
	}, listedPlugins(records, listing))
	assert.Empty(t, listedPlugins([]Record{disabled}, listing))
	assert.Empty(t, listedPlugins(records, nil))
}

// registryServer serves a listing naming kelp-data/warehouse and counts the reads of it.
func registryServer(t *testing.T, reads *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/community.json" {
			http.NotFound(w, r)
			return
		}
		reads.Add(1)
		_ = json.NewEncoder(w).Encode([]RegistryEntry{listedEntry("kelp-data", "warehouse", "812345", "0.2.0")})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func listedManager(t *testing.T, registryURL, publicURL string) *Manager {
	t.Helper()
	db := pgtest.TempDB(t)
	settings := config.CommunityPluginsConfig{Enabled: true, RegistryURL: registryURL}
	settings.Sandbox.Minimum = "restricted"
	m := New(Config{
		DB:                db,
		Settings:          settings,
		PublicRegistryURL: publicURL,
		Probe:             func() sandbox.Status { return sandbox.Status{Level: sandbox.LevelRestricted} },
	})
	ctx := context.Background()
	for _, r := range []Record{
		{ID: "kelp-data/warehouse", Version: "0.2.0", Digest: "sha256:aa", RepositoryID: "812345", Enabled: true, ApprovedBy: "admin"},
		{ID: "someone/internal-billing", Version: "1.0.0", Digest: "sha256:bb", RepositoryID: "700001", Enabled: true, ApprovedBy: "admin"},
	} {
		ok, err := m.store.put(ctx, r, Event{PluginID: r.ID, Action: "approve", Actor: "admin"}, "")
		require.NoError(t, err)
		require.True(t, ok)
	}
	return m
}

func TestListedPluginsReadsThePublicListingOnceADay(t *testing.T) {
	var reads atomic.Int32
	srv := registryServer(t, &reads)
	m := listedManager(t, srv.URL, srv.URL+"/")
	ctx := context.Background()

	assert.Equal(t, []ListedPlugin{{ID: "kelp-data/warehouse", Version: "0.2.0"}}, m.ListedPlugins(ctx))
	assert.Equal(t, []ListedPlugin{{ID: "kelp-data/warehouse", Version: "0.2.0"}}, m.ListedPlugins(ctx))
	assert.Equal(t, int32(1), reads.Load())
}

func TestListedPluginsNamesNothingFromAnotherRegistry(t *testing.T) {
	var reads atomic.Int32
	srv := registryServer(t, &reads)
	m := listedManager(t, srv.URL, "https://plugins.example.com")
	ctx := context.Background()

	// The console reading the operator's own registry must not make its listing count as public.
	_, err := m.Listing(ctx)
	require.NoError(t, err)
	assert.Empty(t, m.ListedPlugins(ctx))
	assert.Equal(t, int32(1), reads.Load())
}
