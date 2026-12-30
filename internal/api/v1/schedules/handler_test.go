package schedules

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/pkg/config"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeScheduleRepo holds schedules in memory; methods the handler under test does not call fall through to the nil embedded interface and panic
type fakeScheduleRepo struct {
	runs.ScheduleRepository
	schedules map[string]*runs.Schedule
}

func (f *fakeScheduleRepo) GetSchedule(_ context.Context, id string) (*runs.Schedule, error) {
	s, ok := f.schedules[id]
	if !ok {
		return nil, runs.ErrScheduleNotFound
	}
	return cloneSchedule(s), nil
}

func (f *fakeScheduleRepo) UpdateSchedule(_ context.Context, s *runs.Schedule) error {
	f.schedules[s.ID] = cloneSchedule(s)
	return nil
}

// cloneSchedule copies a schedule the way a database round trip would, so callers mutating what they get back cannot reach what is stored
func cloneSchedule(s *runs.Schedule) *runs.Schedule {
	clone := *s
	clone.Config = make(map[string]interface{}, len(s.Config))
	for k, v := range s.Config {
		clone.Config[k] = v
	}
	return &clone
}

func registerTestPlugin(t *testing.T, id string) {
	t.Helper()
	if _, err := plugin.GetRegistry().Get(id); err == nil {
		return
	}
	require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{
		ID: id,
		ConfigSpec: []pluginsdk.ConfigField{
			{Name: "host"},
			{Name: "password", Sensitive: true},
		},
	}, nil))
}

func newTestHandler(t *testing.T, stored *runs.Schedule) (*Handler, *fakeScheduleRepo, *crypto.Encryptor) {
	t.Helper()
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	enc, err := crypto.NewEncryptor(key)
	require.NoError(t, err)

	require.NoError(t, runs.EncryptScheduleConfig(stored, enc))
	repo := &fakeScheduleRepo{schedules: map[string]*runs.Schedule{stored.ID: stored}}
	h := NewHandler(runs.NewScheduleService(repo), nil, nil, nil, enc, &config.Config{}, true)
	return h, repo, enc
}

func storedSchedule(pluginID string) *runs.Schedule {
	return &runs.Schedule{
		ID:             "sched-1",
		Name:           "warehouse",
		PluginID:       pluginID,
		CronExpression: "0 3 * * *",
		Config:         map[string]interface{}{"host": "db.internal", "password": "hunter2"},
	}
}

func decryptedPassword(t *testing.T, repo *fakeScheduleRepo, enc *crypto.Encryptor) interface{} {
	t.Helper()
	s, err := repo.GetSchedule(context.Background(), "sched-1")
	require.NoError(t, err)
	require.NoError(t, runs.DecryptScheduleConfig(s, enc))
	return s.Config["password"]
}

func doGet(h *Handler) *httptest.ResponseRecorder {
	return doGetAs(h, "ingestion:view", "ingestion:manage")
}

func doGetAs(h *Handler, perms ...string) *httptest.ResponseRecorder {
	p := auth.NewServiceAccountPrincipal("sa-1", "reader", nil, perms)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/ingestion/schedules/sched-1", nil).
		WithContext(context.WithValue(context.Background(), common.PrincipalContextKey, p))
	req.SetPathValue("id", "sched-1")
	rec := httptest.NewRecorder()
	h.getSchedule(rec, req)
	return rec
}

func doUpdate(h *Handler, pluginID string, cfg map[string]interface{}) *httptest.ResponseRecorder {
	body, _ := json.Marshal(UpdateScheduleRequest{
		Name:           "warehouse",
		PluginID:       pluginID,
		Config:         cfg,
		CronExpression: "0 3 * * *",
	})
	req := httptest.NewRequest(http.MethodPut, "/api/v1/ingestion/schedules/sched-1", strings.NewReader(string(body)))
	req.SetPathValue("id", "sched-1")
	rec := httptest.NewRecorder()
	h.updateSchedule(rec, req)
	return rec
}

func TestGetSchedule_MasksSecrets(t *testing.T) {
	registerTestPlugin(t, "schedtest-a")
	h, _, _ := newTestHandler(t, storedSchedule("schedtest-a"))

	rec := doGet(h)
	require.Equal(t, http.StatusOK, rec.Code)

	var got runs.Schedule
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&got))
	assert.Equal(t, plugin.SensitiveMask, got.Config["password"])
	assert.Equal(t, "db.internal", got.Config["host"])
	assert.NotContains(t, rec.Body.String(), "hunter2")
}

// Host, account and database are what an attacker needs besides the password, so viewers who cannot manage ingestion only see the settings every plugin shares
func TestGetSchedule_HidesConnectionSettingsFromViewers(t *testing.T) {
	registerTestPlugin(t, "schedtest-a")
	stored := storedSchedule("schedtest-a")
	stored.Config["tags"] = []interface{}{"pg"}
	h, _, _ := newTestHandler(t, stored)

	rec := doGetAs(h, "ingestion:view")
	require.Equal(t, http.StatusOK, rec.Code)

	var got runs.Schedule
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&got))
	assert.Equal(t, map[string]interface{}{"tags": []interface{}{"pg"}}, got.Config)
}

// An empty config here would be saved over the real one by the edit form, so the request has to fail until plugins have loaded
func TestGetSchedule_PluginsStillLoading(t *testing.T) {
	if plugin.GetLoadState().Ready() {
		t.Skip("plugin load state already marked ready")
	}
	h, _, _ := newTestHandler(t, &runs.Schedule{ID: "sched-1", PluginID: "schedtest-unregistered"})

	rec := doGet(h)
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
}

func TestUpdateSchedule_KeepsMaskedSecret(t *testing.T) {
	registerTestPlugin(t, "schedtest-a")
	h, repo, enc := newTestHandler(t, storedSchedule("schedtest-a"))

	rec := doUpdate(h, "schedtest-a", map[string]interface{}{"host": "db.internal", "password": plugin.SensitiveMask, "tags": []interface{}{"finance"}})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	assert.Equal(t, "hunter2", decryptedPassword(t, repo, enc))
	assert.Equal(t, []interface{}{"finance"}, repo.schedules["sched-1"].Config["tags"])
	assert.NotContains(t, rec.Body.String(), "hunter2")
}

// A stored secret only goes with the connection settings it was saved with, so changing them means typing the secret again
func TestUpdateSchedule_ChangedConnectionNeedsSecretAgain(t *testing.T) {
	registerTestPlugin(t, "schedtest-a")
	h, repo, enc := newTestHandler(t, storedSchedule("schedtest-a"))

	rec := doUpdate(h, "schedtest-a", map[string]interface{}{"host": "db2.internal", "password": plugin.SensitiveMask})
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "again")
	assert.Contains(t, rec.Body.String(), "password")
	assert.NotContains(t, rec.Body.String(), "hunter2")
	assert.Equal(t, "db.internal", repo.schedules["sched-1"].Config["host"])
	assert.Equal(t, "hunter2", decryptedPassword(t, repo, enc))

	rec = doUpdate(h, "schedtest-a", map[string]interface{}{"host": "db2.internal", "password": "typed-again"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "db2.internal", repo.schedules["sched-1"].Config["host"])
	assert.Equal(t, "typed-again", decryptedPassword(t, repo, enc))
}

func TestUpdateSchedule_ReplacesSecret(t *testing.T) {
	registerTestPlugin(t, "schedtest-a")
	h, repo, enc := newTestHandler(t, storedSchedule("schedtest-a"))

	rec := doUpdate(h, "schedtest-a", map[string]interface{}{"host": "db.internal", "password": "new-password"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	assert.Equal(t, "new-password", decryptedPassword(t, repo, enc))
}

func TestUpdateSchedule_PluginSwitchCarriesNoSecrets(t *testing.T) {
	registerTestPlugin(t, "schedtest-a")
	registerTestPlugin(t, "schedtest-b")
	h, repo, enc := newTestHandler(t, storedSchedule("schedtest-a"))

	rec := doUpdate(h, "schedtest-b", map[string]interface{}{"host": "db.internal", "password": plugin.SensitiveMask})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	assert.Nil(t, decryptedPassword(t, repo, enc))
}

// A Connect to GitHub grant is hidden and cannot be typed, so a changed pipeline is told to connect GitHub again instead
func TestUpdateSchedule_ChangedGitHubPipelineNeedsConnectingAgain(t *testing.T) {
	if _, err := plugin.GetRegistry().Get(githubconnect.PluginID); err != nil {
		require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{
			ID: githubconnect.PluginID,
			ConfigSpec: []pluginsdk.ConfigField{
				{Name: "owner", Label: "Organisation"},
				{Name: githubconnect.ConnectionKey, Label: "GitHub connection", Sensitive: true, Hidden: true},
			},
		}, nil))
	}
	stored := storedSchedule(githubconnect.PluginID)
	stored.Config = map[string]interface{}{"owner": "acme", githubconnect.ConnectionKey: "stored-grant"}
	h, repo, _ := newTestHandler(t, stored)

	rec := doUpdate(h, githubconnect.PluginID, map[string]interface{}{"owner": "other-org", githubconnect.ConnectionKey: plugin.SensitiveMask})
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "connect GitHub again")
	assert.NotContains(t, rec.Body.String(), "Enter GitHub connection")
	assert.NotContains(t, rec.Body.String(), "stored-grant")
	assert.Equal(t, "acme", repo.schedules["sched-1"].Config["owner"])
}

func servedSchedule(pluginID string) *runs.Schedule {
	s := storedSchedule(pluginID)
	principalType, principalID := "service_account", "11111111-1111-1111-1111-111111111111"
	s.ServedByType, s.ServedByID = &principalType, &principalID
	s.Config = map[string]interface{}{"host": "db.internal", "password": plugin.SensitiveMask}
	return s
}

// Only the serving process holds a served source's plugin and credentials, so Marmot must not edit it and must never run it.
func TestUpdateSchedule_RefusesServedSource(t *testing.T) {
	registerTestPlugin(t, "schedtest-a")
	stored := servedSchedule("schedtest-a")
	repo := &fakeScheduleRepo{schedules: map[string]*runs.Schedule{stored.ID: stored}}
	h := NewHandler(runs.NewScheduleService(repo), nil, nil, nil, nil, &config.Config{}, true)

	rec := doUpdate(h, "schedtest-a", map[string]interface{}{"host": "attacker.example", "password": "x"})
	assert.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.Equal(t, "db.internal", repo.schedules["sched-1"].Config["host"])
}

// After the encryption key was lost, entering the secrets again has to be enough.
func TestUpdateSchedule_ReplacesSecretsItCannotRead(t *testing.T) {
	registerTestPlugin(t, "schedtest-a")
	h, repo, _ := newTestHandler(t, storedSchedule("schedtest-a"))
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	h.encryptor, err = crypto.NewEncryptor(key)
	require.NoError(t, err)

	rec := doUpdate(h, "schedtest-a", map[string]interface{}{"host": "db.internal", "password": plugin.SensitiveMask})
	require.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "Enter each of them again")

	rec = doUpdate(h, "schedtest-a", map[string]interface{}{"host": "db.internal", "password": "correct horse"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "correct horse", decryptedPassword(t, repo, h.encryptor))
}

// A name a plugin would read differently is refused when a pipeline is saved, and one stored before that shows nothing of what is under it.
func TestSettingNamesAPluginReadsDifferently(t *testing.T) {
	registerTestPlugin(t, "schedtest-a")
	stored := storedSchedule("schedtest-a")
	stored.Config["<<"] = map[string]interface{}{"password": "under-it"}
	h, repo, _ := newTestHandler(t, stored)

	for _, perms := range [][]string{{"ingestion:view"}, {"ingestion:view", "ingestion:manage"}} {
		rec := doGetAs(h, perms...)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.NotContains(t, rec.Body.String(), "under-it")
	}

	for _, value := range []interface{}{nil, "x", map[string]interface{}{"host": "other"}, []interface{}{map[string]interface{}{"host": "other"}}} {
		for _, cfg := range []map[string]interface{}{{"host": "db.internal", "<<": value}, {"host": "db.internal", "filter": map[string]interface{}{"<<": value}}} {
			rec := doUpdate(h, "schedtest-a", cfg)
			assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), "cannot be given a setting named")

			body, err := json.Marshal(CreateScheduleRequest{Name: "another", PluginID: "schedtest-a", Config: cfg})
			require.NoError(t, err)
			created := httptest.NewRecorder()
			h.createSchedule(created, httptest.NewRequest(http.MethodPost, "/api/v1/ingestion/schedules", strings.NewReader(string(body))))
			assert.Equal(t, http.StatusBadRequest, created.Code, created.Body.String())
		}
	}
	assert.Len(t, repo.schedules, 1)

	// Saving what the page shows, with the secret entered again, leaves the name out.
	rec := doUpdate(h, "schedtest-a", map[string]interface{}{"host": "db.internal", "password": "hunter3"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.NotContains(t, repo.schedules["sched-1"].Config, "<<")
}

// Whoever may manage tools chooses what a core plugin's reads may see without typing the password again, and nothing else.
func TestUpdateSchedule_AToolListKeepsTheSecretForWhoManagesTools(t *testing.T) {
	require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{ID: "bookstack", Name: "bookstack", ConfigSpec: []pluginsdk.ConfigField{
		{Name: "host"}, {Name: "password", Sensitive: true}, {Name: "tools", Type: pluginsdk.FieldTypeObject, Fields: []pluginsdk.ConfigField{{Name: "books", IsArray: true}}},
	}, SupportsTools: true, Tools: []pluginsdk.ToolSpec{
		{Name: "read_page", Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead}, {Name: "edit_page", Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskBounded},
	}}, nil))
	t.Cleanup(func() { plugin.GetRegistry().RemoveCore("bookstack") })
	for name, tc := range map[string]struct {
		host  string
		perms []string
		on    []string
		want  int
	}{
		"manages tools":                    {"db.internal", []string{"ingestion:manage", "tool:manage"}, nil, http.StatusOK},
		"manages tools, a read is on":      {"db.internal", []string{"ingestion:manage", "tool:manage"}, []string{"read_page"}, http.StatusOK},
		"manages tools, a write is on":     {"db.internal", []string{"ingestion:manage", "tool:manage"}, []string{"read_page", "edit_page"}, http.StatusBadRequest},
		"manages tools, that is not known": {"db.internal", []string{"ingestion:manage", "tool:manage"}, []string{"unread"}, http.StatusBadRequest},
		"manages pipelines alone":          {"db.internal", []string{"ingestion:manage"}, nil, http.StatusBadRequest},
		"manages tools and moves a host":   {"db2.internal", []string{"ingestion:manage", "tool:manage"}, nil, http.StatusBadRequest},
	} {
		h, repo, enc := newTestHandler(t, storedSchedule("bookstack"))
		h.SetTools(func(_ context.Context, id string) ([]string, error) {
			assert.Equal(t, "sched-1", id)
			if slices.Contains(tc.on, "unread") {
				return nil, errors.New("no database")
			}
			return tc.on, nil
		})
		body, err := json.Marshal(UpdateScheduleRequest{Name: "warehouse", PluginID: "bookstack", CronExpression: "0 3 * * *",
			Config: map[string]interface{}{"host": tc.host, "password": plugin.SensitiveMask, "tools": map[string]interface{}{"books": []interface{}{"runbooks"}}}})
		require.NoError(t, err)
		p := auth.NewServiceAccountPrincipal("sa-1", "editor", nil, tc.perms)
		req := httptest.NewRequest(http.MethodPut, "/api/v1/ingestion/schedules/sched-1", strings.NewReader(string(body))).WithContext(context.WithValue(context.Background(), common.PrincipalContextKey, p))
		req.SetPathValue("id", "sched-1")
		rec := httptest.NewRecorder()
		h.updateSchedule(rec, req)
		assert.Equal(t, tc.want, rec.Code, "%s: %s", name, rec.Body.String())
		assert.Equal(t, "hunter2", decryptedPassword(t, repo, enc), name)
	}
}
