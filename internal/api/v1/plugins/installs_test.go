package plugins

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/index"
	"github.com/marmotdata/marmot/internal/plugin/install"
	"github.com/marmotdata/marmot/internal/plugin/updates"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func listFrom(t *testing.T, h *Handler) map[string]PluginInfo {
	t.Helper()
	rec := httptest.NewRecorder()
	h.listPlugins(rec, httptest.NewRequest(http.MethodGet, "/api/v1/plugins", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	var resp ListPluginsResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	out := map[string]PluginInfo{}
	for _, p := range resp.Plugins {
		out[p.ID] = p
	}
	return out
}

func newManager(t *testing.T, opts install.Options) (*updates.Manager, *Handler) {
	t.Helper()
	db := pgtest.TempDB(t)
	m, err := updates.New(updates.Config{DB: db, Install: opts, Keys: []index.PublicKey{}})
	require.NoError(t, err)
	require.NoError(t, m.Load(context.Background()))
	return m, NewHandler(nil, nil, nil).WithVersions(m)
}

// The list holds every pinned plugin: the installed ones with their full metadata, the rest with their gallery summary and no settings.
func TestListPluginsShowsInstalledAndAvailable(t *testing.T) {
	t.Setenv(plugin.PluginsDirEnvVar, t.TempDir())
	plugin.GetRegistry().Replace(pluginsdk.Meta{ID: "postgresql", Name: "PostgreSQL", ConfigSpec: []pluginsdk.ConfigField{{Name: "host"}}}, nil)
	t.Cleanup(func() { plugin.GetRegistry().RemoveCore("postgresql") })
	plugin.GetRegistry().RemoveCore("kafka")
	_, h := newManager(t, install.Options{CacheDir: t.TempDir()})

	list := listFrom(t, h)
	pg := list["postgresql"]
	assert.Equal(t, StateInstalled, pg.State)
	assert.Equal(t, OriginCore, pg.Origin)
	assert.Len(t, pg.ConfigSpec, 1)

	kafka := list["kafka"]
	assert.Equal(t, StateAvailable, kafka.State)
	assert.Equal(t, OriginCore, kafka.Origin)
	assert.Equal(t, "Apache Kafka", kafka.Name, "from the summary pinned with the release")
	assert.NotEmpty(t, kafka.Category)
	assert.Empty(t, kafka.ConfigSpec, "settings come from the installed plugin only")
	assert.Len(t, list, len(install.CoreNames())+countNonCore(list))
}

func countNonCore(list map[string]PluginInfo) int {
	n := 0
	for _, p := range list {
		if p.Origin != OriginCore {
			n++
		}
	}
	return n
}

// With downloads off, a plugin that is neither local nor cached cannot be installed, and the list says why.
func TestListPluginsUnavailableWhenDownloadsAreOff(t *testing.T) {
	t.Setenv(plugin.PluginsDirEnvVar, t.TempDir())
	plugin.GetRegistry().RemoveCore("kafka")
	_, h := newManager(t, install.Options{CacheDir: t.TempDir(), Offline: true})

	kafka := listFrom(t, h)["kafka"]
	assert.Equal(t, StateUnavailable, kafka.State)
	assert.Contains(t, kafka.Error, "does not download plugins")
}

// A plugin a pipeline uses cannot be removed.
func TestRemovePluginConflictsWhileAPipelineUsesIt(t *testing.T) {
	t.Setenv(plugin.PluginsDirEnvVar, t.TempDir())
	db := pgtest.TempDB(t)
	m, err := updates.New(updates.Config{DB: db, Keys: []index.PublicKey{}})
	require.NoError(t, err)
	require.NoError(t, m.Load(context.Background()))
	h := NewHandler(nil, nil, nil).WithVersions(m)
	_, err = db.Exec(context.Background(), `INSERT INTO ingestion_schedules (name, plugin_id, cron_expression) VALUES ('orders', 'kafka', '')`)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/plugins/installs/kafka", nil)
	req.SetPathValue("id", "kafka")
	rec := httptest.NewRecorder()
	h.removePlugin(rec, req)
	assert.Equal(t, http.StatusConflict, rec.Code)

	req = httptest.NewRequest(http.MethodDelete, "/api/v1/plugins/installs/nope", nil)
	req.SetPathValue("id", "nope")
	rec = httptest.NewRecorder()
	h.removePlugin(rec, req)
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

// Installing with downloads off and nothing cached is a conflict that says why.
func TestInstallPluginWithDownloadsOff(t *testing.T) {
	t.Setenv(plugin.PluginsDirEnvVar, t.TempDir())
	plugin.GetRegistry().RemoveCore("kafka")
	_, h := newManager(t, install.Options{CacheDir: t.TempDir(), Offline: true, Registry: "registry.invalid/plugins"})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/plugins/installs/kafka", nil)
	req.SetPathValue("id", "kafka")
	rec := httptest.NewRecorder()
	h.installPlugin(rec, req)
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "autoinstall")
}

type compiledSource struct{}

func (compiledSource) Validate(c plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	return c, nil
}

func (compiledSource) Discover(context.Context, plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	return &plugin.DiscoveryResult{}, nil
}

// A plugin compiled into Marmot is listed as installed and local, and removing it is a conflict.
func TestCompiledInPluginIsInstalledAndCannotBeRemoved(t *testing.T) {
	t.Setenv(plugin.PluginsDirEnvVar, t.TempDir())
	const compiled = "compiled-tutorial"
	require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{ID: compiled, Name: "Tutorial"}, compiledSource{}))
	t.Cleanup(func() { plugin.GetRegistry().RemoveCore(compiled) })
	_, h := newManager(t, install.Options{CacheDir: t.TempDir()})

	p := listFrom(t, h)[compiled]
	assert.Equal(t, StateInstalled, p.State)
	assert.Equal(t, OriginLocal, p.Origin)

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/plugins/installs/"+compiled, nil)
	req.SetPathValue("id", compiled)
	rec := httptest.NewRecorder()
	h.removePlugin(rec, req)
	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "compiled into Marmot")
}

// A community plugin that was not approved to sign in with Marmot's identity cannot, so the list does not offer it.
func TestListPluginsOffersMarmotsIdentityOnlyWhereItWasApproved(t *testing.T) {
	t.Setenv(plugin.PluginsDirEnvVar, t.TempDir())
	_, h := newManager(t, install.Options{CacheDir: t.TempDir()})
	for id, allowed := range map[string][]pluginsdk.Capability{"acme/approved": {pluginsdk.CapabilityWorkloadIdentity}, "acme/not-approved": nil} {
		meta := pluginsdk.Meta{ID: id, SignIn: []pluginsdk.SignInMethod{{ID: "marmot", Identity: pluginsdk.SignInIdentityMarmot}, {ID: "token"}}}
		source := plugin.NewCommunitySource(plugin.Binary{}, meta, plugin.CommunityOptions{Permissions: pluginsdk.Permissions{Capabilities: allowed}})
		plugin.GetRegistry().Replace(meta, source)
		t.Cleanup(func() { plugin.GetRegistry().RemoveCommunity(id) })
	}

	list := listFrom(t, h)
	assert.Len(t, list["acme/approved"].SignIn, 2)
	require.Len(t, list["acme/not-approved"].SignIn, 1)
	assert.Equal(t, "token", list["acme/not-approved"].SignIn[0].ID)
}
