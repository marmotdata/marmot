package modelconn

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/pkg/config"
)

const fakeKey = "sk-not-a-real-key-93ab"

func configured(name string) config.ModelConfig {
	return config.ModelConfig{Name: name, Protocol: "openai", BaseURL: "http://localhost:11434/v1", Model: "gpt-oss:20b", ContextTokens: 32768}
}

func modelsConfig(models ...config.ModelConfig) config.ModelsConfig {
	return config.ModelsConfig{Connections: models}
}

func use(t *testing.T, s *Service, cfg config.ModelsConfig) {
	t.Helper()
	c, err := FromConfig(cfg)
	require.NoError(t, err)
	require.NoError(t, s.UseConfig(context.Background(), c))
}

// echoKey answers like an OpenAI-compatible server and records the Authorization header it was sent.
func echoKey(t *testing.T) (string, *string) {
	t.Helper()
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		auth = r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{"model":"gpt-oss:20b","choices":[{"message":{"content":"OK"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1", &auth
}

func TestConfigKeyComesFromAValueAFileOrAVariable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	require.NoError(t, os.WriteFile(path, []byte(fakeKey+"\n"), 0o600))
	t.Setenv("HOSTED_MODEL_KEY", fakeKey)

	for name, c := range map[string]struct {
		set    func(m *config.ModelConfig)
		source APIKeySource
	}{
		"value":    {func(m *config.ModelConfig) { m.APIKey = fakeKey }, APIKeySource{Type: "value"}},
		"file":     {func(m *config.ModelConfig) { m.APIKeyPath = path }, APIKeySource{Type: "file", Name: path}},
		"variable": {func(m *config.ModelConfig) { m.APIKeyEnv = "HOSTED_MODEL_KEY" }, APIKeySource{Type: "env", Name: "HOSTED_MODEL_KEY"}},
	} {
		set, source := c.set, c.source
		t.Run(name, func(t *testing.T) {
			s := newService(t, false)
			ctx := context.Background()
			base, auth := echoKey(t)
			m := configured("Hosted")
			m.BaseURL = base
			set(&m)
			use(t, s, modelsConfig(m))

			c, err := s.Get(ctx, "config:hosted")
			require.NoError(t, err, "no encryption key is needed")
			assert.True(t, c.HasAPIKey)
			assert.True(t, c.ReadOnly)
			assert.Equal(t, &source, c.APIKeySource)

			res, err := s.Test(ctx, c.ID, "")
			require.NoError(t, err)
			assert.True(t, res.OK, res.Message)
			assert.Equal(t, "Bearer "+fakeKey, *auth)

			c, err = s.Get(ctx, c.ID)
			require.NoError(t, err)
			require.NotNil(t, c.LastTestOK, "the result shows until the next restart")
			assert.True(t, *c.LastTestOK)
		})
	}
}

func TestABadConfigEntryIsNamedWithoutItsKey(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "empty")
	require.NoError(t, os.WriteFile(empty, []byte("\n"), 0o600))
	t.Setenv("HOSTED_MODEL_KEY", fakeKey)

	cases := map[string]struct {
		set  func(m *config.ModelConfig)
		want string
	}{
		"two keys":           {func(m *config.ModelConfig) { m.APIKey, m.APIKeyEnv = fakeKey, "HOSTED_MODEL_KEY" }, "api_key: set only one"},
		"key and file":       {func(m *config.ModelConfig) { m.APIKey, m.APIKeyPath = fakeKey, empty }, "api_key: set only one"},
		"file and variable":  {func(m *config.ModelConfig) { m.APIKeyPath, m.APIKeyEnv = empty, "HOSTED_MODEL_KEY" }, "api_key: set only one"},
		"empty file":         {func(m *config.ModelConfig) { m.APIKeyPath = empty }, "api_key_path: the file is empty"},
		"key as a file name": {func(m *config.ModelConfig) { m.APIKeyPath = fakeKey }, "api_key_path: the file could not be read"},
		"key as a variable":  {func(m *config.ModelConfig) { m.APIKeyEnv = fakeKey }, "api_key_env: the environment variable it names is not set"},
		"key with a newline": {func(m *config.ModelConfig) { m.APIKey = fakeKey + "\nx" }, "api_key: that does not look like an API key"},
		"key in the url":     {func(m *config.ModelConfig) { m.BaseURL = "https://user:" + fakeKey + "@models.example.com/v1" }, "base_url: put credentials"},
		"no url":             {func(m *config.ModelConfig) { m.APIKey, m.BaseURL = fakeKey, "" }, "base_url: give the API's base URL"},
		"metadata address":   {func(m *config.ModelConfig) { m.APIKey, m.BaseURL = fakeKey, "http://169.254.169.254/v1" }, "base_url: this is a link-local or cloud metadata address"},
		"small context":      {func(m *config.ModelConfig) { m.APIKey, m.ContextTokens = fakeKey, 8192 }, "context_tokens: Marmot needs"},
		"unknown protocol":   {func(m *config.ModelConfig) { m.APIKey, m.Protocol = fakeKey, "gemini" }, "protocol: choose openai or anthropic"},
		"no model":           {func(m *config.ModelConfig) { m.APIKey, m.Model = fakeKey, "" }, "model: give the model's name"},
	}
	for name, c := range cases {
		m := configured("Hosted")
		c.set(&m)
		_, err := FromConfig(modelsConfig(configured("Local"), m))
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "models.connections[1] (Hosted): "+c.want, name)
		assert.NotContains(t, err.Error(), fakeKey, name)
	}

	_, err := FromConfig(modelsConfig(config.ModelConfig{APIKey: fakeKey}))
	assert.ErrorContains(t, err, "models.connections[0]: name: ")
	_, err = FromConfig(config.ModelsConfig{ModelConfig: config.ModelConfig{APIKey: fakeKey}})
	assert.ErrorContains(t, err, "models: name: ", "a key alone in the environment is not ignored")
	_, err = FromConfig(modelsConfig(configured("Local GPU"), configured("local gpu")))
	assert.ErrorContains(t, err, "models.connections[1] (local gpu): name: ")
	_, err = FromConfig(modelsConfig(configured("Local GPU"), configured("Local-GPU")))
	assert.ErrorContains(t, err, "too close to the name", "both would have the same id")

	cfg := modelsConfig(configured("Local"))
	cfg.Defaults.Agents = "Claude"
	_, err = FromConfig(cfg)
	assert.ErrorContains(t, err, `models.defaults.agents: no model in the configuration is named "Claude"`)
}

func TestTheEnvironmentModelAndTheListAreBothConnected(t *testing.T) {
	t.Setenv("MARMOT_MODELS_API_KEY", fakeKey)
	s := newService(t, false)
	cfg := modelsConfig(configured("Local"))
	cfg.ModelConfig = configured("Hosted")
	cfg.APIKey = fakeKey
	use(t, s, cfg)
	all, err := s.List(context.Background())
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.Equal(t, "Hosted", all[0].Name)
	assert.Equal(t, &APIKeySource{Type: "env", Name: "MARMOT_MODELS_API_KEY"}, all[0].APIKeySource)
	assert.Equal(t, "Local", all[1].Name)
	assert.Nil(t, all[1].APIKeySource)
}

func TestConfigDefaultsWin(t *testing.T) {
	s := newService(t, true)
	ctx := context.Background()
	stored, err := s.Create(ctx, ollamaInput("Stored"), "admin")
	require.NoError(t, err)
	other, err := s.Create(ctx, ollamaInput("Other"), "admin")
	require.NoError(t, err)
	_, err = s.SetDefaults(ctx, Defaults{ChatModelID: stored.ID, TasksModelID: stored.ID}, "")
	require.NoError(t, err)

	cfg := modelsConfig(configured("Gateway"))
	cfg.Defaults.Chat = " gateway "
	use(t, s, cfg)

	st, err := s.DefaultsState(ctx)
	require.NoError(t, err)
	assert.Equal(t, DefaultsState{Defaults: Defaults{ChatModelID: "config:gateway", TasksModelID: stored.ID}, ChatFromConfig: true, ChatInUseID: "config:gateway", TasksInUseID: stored.ID}, st)
	r, err := s.Resolve(ctx, PurposeChat, "")
	require.NoError(t, err)
	assert.Equal(t, "Gateway", r.Connection.Name)
	r, err = s.Resolve(ctx, PurposeTasks, "")
	require.NoError(t, err)
	assert.Equal(t, "Stored", r.Connection.Name)

	var fixed *FixedDefaultError
	for _, id := range []string{stored.ID, ""} {
		_, err = s.SetDefaults(ctx, Defaults{ChatModelID: id, TasksModelID: stored.ID}, "")
		require.ErrorAs(t, err, &fixed)
		assert.Equal(t, "models.defaults.chat", fixed.Setting)
	}
	_, err = s.SetDefaults(ctx, Defaults{ChatModelID: "config:gateway", TasksModelID: other.ID}, "")
	require.NoError(t, err, "the default the configuration leaves open can still be chosen")

	// The same database once the configuration sets no default
	without := NewService(s.db, s.settings, nil)
	use(t, without, modelsConfig(configured("Gateway")))
	st, err = without.DefaultsState(ctx)
	require.NoError(t, err)
	assert.Equal(t, DefaultsState{Defaults: Defaults{ChatModelID: stored.ID, TasksModelID: other.ID}, ChatInUseID: stored.ID, TasksInUseID: other.ID}, st, "the earlier choice for chat applies again")
}

func TestARemovedConfigModelIsNoLongerTheDefault(t *testing.T) {
	s := newService(t, true)
	ctx := context.Background()
	use(t, s, modelsConfig(configured("Gateway"), configured("Local")))
	_, err := s.SetDefaults(ctx, Defaults{ChatModelID: "config:gateway", TasksModelID: "config:local"}, "")
	require.NoError(t, err)

	after := NewService(s.db, s.settings, nil)
	use(t, after, modelsConfig(configured("Local")))
	st, err := after.DefaultsState(ctx)
	require.NoError(t, err)
	assert.Equal(t, DefaultsState{Defaults: Defaults{TasksModelID: "config:local"}, ChatRemoved: true, TasksInUseID: "config:local"}, st)
	_, err = after.Resolve(ctx, PurposeChat, "")
	assert.ErrorIs(t, err, ErrNoDefault, "the only model left is not picked, because nobody chose it for chat")

	_, err = after.Create(ctx, ollamaInput("Stored"), "admin")
	require.NoError(t, err)
	_, err = after.Resolve(ctx, PurposeChat, "")
	assert.ErrorIs(t, err, ErrNoDefault, "adding a model does not choose it either")
}

func TestTheConfigurationTakesANameAStoredModelHas(t *testing.T) {
	s := newService(t, true)
	ctx := context.Background()
	stored, err := s.Create(ctx, ollamaInput("Local"), "admin")
	require.NoError(t, err)
	assert.False(t, stored.NameConflict)
	_, err = s.SetDefaults(ctx, Defaults{ChatModelID: stored.ID}, "")
	require.NoError(t, err)

	var logged bytes.Buffer
	previous, level := log.Logger, zerolog.GlobalLevel()
	log.Logger = zerolog.New(&logged)
	zerolog.SetGlobalLevel(zerolog.DebugLevel)
	t.Cleanup(func() { log.Logger = previous; zerolog.SetGlobalLevel(level) })

	m := configured("LOCAL")
	m.APIKey = fakeKey
	use(t, s, modelsConfig(m))
	assert.Contains(t, logged.String(), stored.ID, "startup goes on and the log says which model to rename")
	assert.NotContains(t, logged.String(), fakeKey)

	all, err := s.List(ctx)
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.Equal(t, "LOCAL", all[0].Name)
	assert.False(t, all[0].NameConflict)
	assert.Equal(t, "Local", all[1].Name)
	assert.True(t, all[1].NameConflict)
	r, err := s.Resolve(ctx, PurposeChat, "")
	require.NoError(t, err)
	assert.Equal(t, stored.ID, r.Connection.ID, "the default still means the model it was chosen as")

	_, err = s.Create(ctx, ollamaInput("local"), "admin")
	assert.ErrorIs(t, err, ErrNameTaken)
	edited := ollamaInput("Local")
	edited.Model = "gpt-oss:120b"
	c, err := s.Update(ctx, stored.ID, edited)
	require.NoError(t, err, "the stored model can be edited without renaming it")
	assert.True(t, c.NameConflict)

	c, err = s.Update(ctx, stored.ID, ollamaInput("Local GPU"))
	require.NoError(t, err)
	assert.False(t, c.NameConflict)
	_, err = s.Update(ctx, stored.ID, ollamaInput("local"))
	assert.ErrorIs(t, err, ErrNameTaken)
}

// Whatever sets the defaults, the model reported in use is the one that answers, and a default that is shown is in use.
func TestTheReportedDefaultIsTheModelThatAnswers(t *testing.T) {
	ctx := context.Background()
	for storedModels := range 3 {
		base := newService(t, false)
		var storedID string
		for i := range storedModels {
			c, err := base.Create(ctx, ollamaInput(fmt.Sprintf("Stored %d", i)), "")
			require.NoError(t, err)
			storedID = c.ID
		}
		for _, configModels := range [][]string{nil, {"Gateway"}, {"Gateway", "Second"}} {
			for _, configDefault := range []string{"", "Gateway"} {
				if configDefault != "" && configModels == nil {
					continue
				}
				for _, choice := range []string{"", "stored", "config:gateway", "config:gone"} {
					if choice == "stored" && storedModels == 0 {
						continue
					}
					name := fmt.Sprintf("config=%v default=%q stored=%d choice=%q", configModels, configDefault, storedModels, choice)
					t.Run(name, func(t *testing.T) {
						s := NewService(base.db, base.settings, nil)
						id := choice
						if choice == "stored" {
							id = storedID
						}
						require.NoError(t, s.settings.Set(ctx, SettingsKey, Defaults{ChatModelID: id, TasksModelID: id}, ""))
						var cfg config.ModelsConfig
						for _, m := range configModels {
							cfg.Connections = append(cfg.Connections, configured(m))
						}
						cfg.Defaults.Chat, cfg.Defaults.Agents = configDefault, configDefault
						use(t, s, cfg)

						st, err := s.DefaultsState(ctx)
						require.NoError(t, err)
						for purpose, d := range map[Purpose]struct {
							shown, inUse string
							removed      bool
						}{
							PurposeChat:  {st.ChatModelID, st.ChatInUseID, st.ChatRemoved},
							PurposeTasks: {st.TasksModelID, st.TasksInUseID, st.TasksRemoved},
						} {
							r, err := s.Resolve(ctx, purpose, "")
							if d.inUse == "" {
								want := ErrNoDefault
								if len(configModels)+storedModels == 0 {
									want = ErrNoModel
								}
								assert.ErrorIs(t, err, want)
							} else {
								require.NoError(t, err)
								assert.Equal(t, d.inUse, r.Connection.ID)
							}
							if d.shown != "" {
								assert.Equal(t, d.shown, d.inUse)
							}
							known := id == "" || choice == "stored" || (id == "config:gateway" && configModels != nil)
							assert.Equal(t, configDefault == "" && !known, d.removed)
							switch {
							case configDefault != "":
								assert.Equal(t, "config:gateway", d.shown)
							case known:
								assert.Equal(t, id, d.shown)
								if id == "" && len(configModels)+storedModels == 1 {
									assert.NotEmpty(t, d.inUse, "the only model answers")
								}
							default:
								assert.Empty(t, d.inUse, "nothing replaces a chosen model that is gone")
							}
						}
					})
				}
			}
		}
	}
}

// The configuration lives only in memory: the database never holds a model, a key or a default of its.
func TestTheConfigurationIsNeverCopiedToTheDatabase(t *testing.T) {
	s := newService(t, true)
	ctx := context.Background()
	stored, err := s.Create(ctx, ollamaInput("Stored"), "admin")
	require.NoError(t, err)
	m := configured("Gateway")
	m.APIKey = fakeKey
	cfg := modelsConfig(m)
	cfg.Defaults.Chat = "Gateway"
	use(t, s, cfg)
	_, err = s.SetDefaults(ctx, Defaults{ChatModelID: "config:gateway", TasksModelID: stored.ID}, "")
	require.NoError(t, err)

	var rows int
	require.NoError(t, s.db.QueryRow(ctx, `SELECT count(*) FROM model_connections`).Scan(&rows))
	assert.Equal(t, 1, rows)
	d, err := s.storedDefaults(ctx)
	require.NoError(t, err)
	assert.Equal(t, Defaults{ChatModelID: stored.ID, TasksModelID: stored.ID}, d, "the choice under the configuration's default is kept")

	m.Model, m.ContextTokens = "gpt-oss:120b", 131072
	restarted := NewService(s.db, s.settings, nil)
	use(t, restarted, modelsConfig(m))
	c, err := restarted.Get(ctx, "config:gateway")
	require.NoError(t, err)
	assert.Equal(t, "gpt-oss:120b", c.Model)
	assert.Equal(t, 131072, c.ContextTokens)
	st, err := restarted.DefaultsState(ctx)
	require.NoError(t, err)
	assert.False(t, st.ChatFromConfig)
	assert.Equal(t, stored.ID, st.ChatModelID)
}

func TestAddingAModelKeepsTheOneThatAnswers(t *testing.T) {
	ctx := context.Background()
	answers := func(t *testing.T, s *Service, want string) {
		t.Helper()
		st, err := s.DefaultsState(ctx)
		require.NoError(t, err)
		assert.Equal(t, DefaultsState{Defaults: Defaults{ChatModelID: want, TasksModelID: want}, ChatInUseID: want, TasksInUseID: want}, st)
		for _, purpose := range []Purpose{PurposeChat, PurposeTasks} {
			r, err := s.Resolve(ctx, purpose, "")
			require.NoError(t, err)
			assert.Equal(t, want, r.Connection.ID)
		}
	}

	t.Run("one stored to two", func(t *testing.T) {
		s := newService(t, false)
		first, err := s.Create(ctx, ollamaInput("First"), "")
		require.NoError(t, err)
		answers(t, s, first.ID)
		_, err = s.Create(ctx, ollamaInput("Second"), "")
		require.NoError(t, err)
		answers(t, s, first.ID)

		restarted := NewService(s.db, s.settings, nil)
		use(t, restarted, modelsConfig(configured("Gateway")))
		answers(t, restarted, first.ID)
	})
	t.Run("one stored, then a configured one", func(t *testing.T) {
		s := newService(t, false)
		first, err := s.Create(ctx, ollamaInput("First"), "")
		require.NoError(t, err)
		restarted := NewService(s.db, s.settings, nil)
		use(t, restarted, modelsConfig(configured("Gateway")))
		answers(t, restarted, first.ID)
	})
	t.Run("one configured, then a stored one", func(t *testing.T) {
		s := newService(t, false)
		use(t, s, modelsConfig(configured("Gateway")))
		_, err := s.Create(ctx, ollamaInput("First"), "")
		require.NoError(t, err)
		answers(t, s, "config:gateway")
		var rows int
		require.NoError(t, s.db.QueryRow(ctx, `SELECT count(*) FROM model_connections`).Scan(&rows))
		assert.Equal(t, 1, rows, "only the configured model's id is stored")
	})
	t.Run("a default that is set is kept", func(t *testing.T) {
		s := newService(t, false)
		_, err := s.Create(ctx, ollamaInput("First"), "")
		require.NoError(t, err)
		second, err := s.Create(ctx, ollamaInput("Second"), "")
		require.NoError(t, err)
		_, err = s.SetDefaults(ctx, Defaults{ChatModelID: second.ID}, "")
		require.NoError(t, err)
		_, err = s.Create(ctx, ollamaInput("Third"), "")
		require.NoError(t, err)
		d, err := s.Defaults(ctx)
		require.NoError(t, err)
		assert.Equal(t, Defaults{ChatModelID: second.ID}, d, "with two models before and none chosen for agents, none is picked")
	})
	t.Run("two configured", func(t *testing.T) {
		s := newService(t, false)
		use(t, s, modelsConfig(configured("Gateway"), configured("Local")))
		_, err := s.Resolve(ctx, PurposeChat, "")
		assert.ErrorIs(t, err, ErrNoDefault)
		assert.NotErrorIs(t, err, ErrNoModel)
	})
	t.Run("deleting the default", func(t *testing.T) {
		s := newService(t, false)
		var ids []string
		for _, name := range []string{"First", "Second", "Third"} {
			c, err := s.Create(ctx, ollamaInput(name), "")
			require.NoError(t, err)
			ids = append(ids, c.ID)
		}
		require.NoError(t, s.Delete(ctx, ids[0], ""))
		_, err := s.Resolve(ctx, PurposeChat, "")
		assert.ErrorIs(t, err, ErrNoDefault)
		require.NoError(t, s.Delete(ctx, ids[1], ""))
		_, err = s.Resolve(ctx, PurposeChat, "")
		assert.ErrorIs(t, err, ErrNoDefault, "the only model left is not picked, because nobody chose it")
		_, err = s.SetDefaults(ctx, Defaults{TasksModelID: ids[2]}, "")
		require.NoError(t, err)
		st, err := s.DefaultsState(ctx)
		require.NoError(t, err)
		assert.Equal(t, DefaultsState{Defaults: Defaults{TasksModelID: ids[2]}, ChatRemoved: true, TasksInUseID: ids[2]}, st, "choosing one default does not settle the other")
		_, err = s.SetDefaults(ctx, Defaults{ChatModelID: ids[2], TasksModelID: ids[2]}, "")
		require.NoError(t, err)
		answers(t, s, ids[2])

		require.NoError(t, s.Delete(ctx, ids[2], ""))
		_, err = s.Resolve(ctx, PurposeChat, "")
		assert.ErrorIs(t, err, ErrNoModel)
		last, err := s.Create(ctx, ollamaInput("Fourth"), "")
		require.NoError(t, err)
		answers(t, s, last.ID)
	})
	t.Run("adds at once", func(t *testing.T) {
		s := newService(t, false)
		use(t, s, modelsConfig(configured("Gateway")))
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Go(func() {
				_, err := s.Create(ctx, ollamaInput(fmt.Sprintf("Model %d", i)), "")
				assert.NoError(t, err)
			})
		}
		wg.Wait()
		answers(t, s, "config:gateway")

		empty := newService(t, false)
		for i := range 8 {
			wg.Go(func() {
				_, err := empty.Create(ctx, ollamaInput(fmt.Sprintf("Model %d", i)), "")
				assert.NoError(t, err)
			})
		}
		wg.Wait()
		d, err := empty.Defaults(ctx)
		require.NoError(t, err)
		assert.NotEmpty(t, d.ChatModelID)
		answers(t, empty, d.ChatModelID)
	})
}

func TestOnlyTheConfigurationAddsManagedModels(t *testing.T) {
	s := newService(t, true)
	ctx := t.Context()
	stored, err := s.Create(ctx, ollamaInput("Added here"), "")
	require.NoError(t, err)
	assert.False(t, s.Managed())
	cfg := modelsConfig(configured("Claude"))
	cfg.Managed = true
	use(t, s, cfg)
	assert.True(t, s.Managed())

	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	t.Cleanup(srv.Close)
	in := ollamaInput("Another")
	in.BaseURL = srv.URL
	_, err = s.Create(ctx, in, "")
	require.ErrorIs(t, err, ErrManaged)
	_, err = s.TestInput(ctx, in, "", "")
	require.ErrorIs(t, err, ErrManaged)
	assert.False(t, called, "nothing is sent to an address typed in Marmot")
	all, err := s.List(ctx)
	require.NoError(t, err)
	require.Len(t, all, 2)
	for _, c := range all {
		_, err = s.Update(ctx, c.ID, in)
		require.ErrorIs(t, err, ErrManaged, c.Name)
		require.ErrorIs(t, s.Delete(ctx, c.ID, ""), ErrManaged, c.Name)
	}
	after, err := s.List(ctx)
	require.NoError(t, err)
	assert.Equal(t, all, after)

	// Those connected still answer, and choosing among them stays open
	for _, id := range []string{stored.ID, all[0].ID} {
		_, err = s.SetDefaults(ctx, Defaults{ChatModelID: id, TasksModelID: id}, "")
		require.NoError(t, err)
		r, err := s.Resolve(ctx, PurposeChat, "")
		require.NoError(t, err)
		assert.Equal(t, id, r.Connection.ID)
	}
}

// Whatever starts the server may decide that models are managed, before or after it reads a configuration that does not say so.
func TestAConfigurationDoesNotClearManaged(t *testing.T) {
	s := newService(t, false)
	s.SetManaged(true)
	use(t, s, modelsConfig(configured("Claude")))
	_, err := s.Create(t.Context(), ollamaInput("Another"), "")
	require.ErrorIs(t, err, ErrManaged)
	s.SetManaged(false)
	_, err = s.Create(t.Context(), ollamaInput("Another"), "")
	require.NoError(t, err)
}
