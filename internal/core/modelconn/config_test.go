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

	"github.com/marmotdata/marmot/internal/core/llm"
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

const fakeIdentity = "eyJmYWtl.eyJzdWIiOiJtYXJtb3QifQ.bm90LWEtc2lnbmF0dXJl"

func federated(t *testing.T) config.ModelConfig {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(path, []byte(fakeIdentity+"\n"), 0o600))
	return config.ModelConfig{
		Name: "Claude", Protocol: "anthropic", Model: "claude-opus-5-6", ContextTokens: 200000, IdentityTokenPath: path,
		FederationRuleID: "fdrl_01abc", OrganizationID: "9b43825e-0000-0000-0000-000000000000",
	}
}

func TestAConfiguredModelSignsInWithAWorkloadIdentity(t *testing.T) {
	s := newService(t, false)
	ctx := context.Background()
	m := federated(t)
	m.BaseURL, m.ServiceAccountID, m.WorkspaceID = "https://api.anthropic.com/", "svac_01abc", "wrkspc_01abc"
	use(t, s, config.ModelsConfig{ModelConfig: m})

	on, err := s.Resolve(ctx, PurposeChat, "")
	require.NoError(t, err, "a model without a key is ready")
	c := on.Connection
	assert.False(t, c.HasAPIKey)
	assert.Nil(t, c.APIKeySource)
	assert.Equal(t, &WorkloadIdentity{FederationRuleID: "fdrl_01abc", OrganizationID: m.OrganizationID, ServiceAccountID: "svac_01abc", WorkspaceID: "wrkspc_01abc", IdentityTokenPath: m.IdentityTokenPath}, c.WorkloadIdentity)

	assert.Equal(t, LocationExternal, c.LocationSuggested, "no key does not make it a local model")
	assert.Empty(t, c.Location, "it is not declared, so it gets no sensitive data")
	require.NotNil(t, c.DefaultPrices)
	assert.Equal(t, PriceList, c.DefaultPrices.Source)

	seen := c.ForViewer()
	assert.Empty(t, seen.WorkloadIdentity.IdentityTokenPath)
	assert.Equal(t, "fdrl_01abc", seen.WorkloadIdentity.FederationRuleID)
	again, err := s.Get(ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, m.IdentityTokenPath, again.WorkloadIdentity.IdentityTokenPath, "hiding the path from one reader leaves it for the others")

	// The file is read for each sign-in, so without it nothing is sent
	require.NoError(t, os.Remove(m.IdentityTokenPath))
	res, err := s.Test(ctx, c.ID, "")
	require.NoError(t, err)
	assert.False(t, res.OK)
	assert.Contains(t, res.Message, "the file named by identity_token_path could not be read")
	assert.NotContains(t, res.Message, m.IdentityTokenPath, "everyone who sees the model sees its last test")
}

func TestABadWorkloadIdentityIsNamed(t *testing.T) {
	notAToken := filepath.Join(t.TempDir(), "key")
	require.NoError(t, os.WriteFile(notAToken, []byte(fakeKey), 0o600))
	t.Setenv("HOSTED_MODEL_KEY", fakeKey)
	for name, c := range map[string]struct {
		set  func(m *config.ModelConfig)
		want string
	}{
		"a key too":             {func(m *config.ModelConfig) { m.APIKey = fakeKey }, "api_key: set either"},
		"a key variable too":    {func(m *config.ModelConfig) { m.APIKeyEnv = "HOSTED_MODEL_KEY" }, "api_key_env: set either"},
		"a key file too":        {func(m *config.ModelConfig) { m.APIKeyPath = notAToken }, "api_key_path: set either"},
		"no rule":               {func(m *config.ModelConfig) { m.FederationRuleID = "" }, "federation_rule_id: a workload identity needs it"},
		"no organization":       {func(m *config.ModelConfig) { m.OrganizationID = "" }, "organization_id: a workload identity needs it"},
		"no file":               {func(m *config.ModelConfig) { m.IdentityTokenPath = "" }, "identity_token_path: a workload identity needs"},
		"only a workspace":      {func(m *config.ModelConfig) { *m = configured("Claude"); m.WorkspaceID = "wrkspc_01abc" }, "federation_rule_id: a workload identity needs it"},
		"a secret as an id":     {func(m *config.ModelConfig) { m.OrganizationID = fakeKey }, "organization_id: use the id"},
		"a secret as a rule":    {func(m *config.ModelConfig) { m.FederationRuleID = fakeKey }, "federation_rule_id: use the id"},
		"a token as an account": {func(m *config.ModelConfig) { m.ServiceAccountID = fakeIdentity }, "service_account_id: use the id"},
		"a wrong workspace":     {func(m *config.ModelConfig) { m.WorkspaceID = fakeIdentity }, "workspace_id: use the id"},
		"a missing file":        {func(m *config.ModelConfig) { m.IdentityTokenPath = "/does/not/exist" }, "identity_token_path: the file could not be read"},
		"the token as a path":   {func(m *config.ModelConfig) { m.IdentityTokenPath = fakeIdentity }, "identity_token_path: the file could not be read"},
		"another secret's file": {func(m *config.ModelConfig) { m.IdentityTokenPath = notAToken }, "identity_token_path: the file does not hold an OIDC token"},
		"the openai protocol":   {func(m *config.ModelConfig) { m.Protocol, m.BaseURL = "openai", "https://api.anthropic.com" }, "protocol: a workload identity signs in to Anthropic only"},
		"a gateway":             {func(m *config.ModelConfig) { m.BaseURL = "https://gateway.example.com" }, "base_url: leave it out"},
		"plain HTTP":            {func(m *config.ModelConfig) { m.BaseURL = "http://api.anthropic.com" }, "base_url: leave it out"},
		"a similar name":        {func(m *config.ModelConfig) { m.BaseURL = "https://api.anthropic.com.example.com" }, "base_url: leave it out"},
	} {
		m := federated(t)
		c.set(&m)
		_, err := FromConfig(modelsConfig(configured("Local"), m))
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "models.connections[1] (Claude): "+c.want, name)
		assert.NotContains(t, err.Error(), fakeKey, name)
		assert.NotContains(t, err.Error(), fakeIdentity, name)
	}
}

func TestAFailedSignInSaysWhatToCheck(t *testing.T) {
	c := Connection{Name: "Claude", Protocol: ProtocolAnthropic, WorkloadIdentity: &WorkloadIdentity{}}
	for want, err := range map[string]error{
		"The history on the Workload identity page":      &llm.FederationError{StatusCode: 401},
		"Check federation_rule_id, organization_id":      &llm.FederationError{StatusCode: 400},
		"answered with a redirect":                       &llm.FederationError{StatusCode: 307},
		"Something answered in place of Anthropic":       &llm.FederationError{StatusCode: 200},
		"Try again later":                                &llm.FederationError{StatusCode: 503},
		"identity_token_path is empty":                   &llm.FederationError{File: "is empty"},
		"no longer accepts the access token":             &llm.StatusError{StatusCode: 401},
		"scope is workspace:inference":                   &llm.StatusError{StatusCode: 403},
		"redirects to https://elsewhere.example.com":     &llm.RedirectError{To: "https://elsewhere.example.com"},
		"The server does not know this model or path. C": &llm.StatusError{StatusCode: 404},
	} {
		err = fmt.Errorf("messages api: %w", err)
		got := Explain(c, err, true)
		assert.Contains(t, got, want)
		assert.NotContains(t, got, "API key")
		assert.Contains(t, Explain(c, err, false), "Ask an administrator")
	}
	assert.False(t, spent(fmt.Errorf("messages api: %w", &llm.FederationError{StatusCode: 401})), "a refused sign-in costs nothing")
}

func TestIdentityTokensThatCannotWorkAreWarnedOf(t *testing.T) {
	m := federated(t)
	same, other := m, m
	same.Name, other.Name, other.WorkspaceID = "Same", "Other", "wrkspc_02def"
	cluster := federated(t)
	cluster.Name = "Cluster"
	cluster.IdentityTokenPath = filepath.Join(t.TempDir(), "secrets", "kubernetes.io", "serviceaccount", "token")
	require.NoError(t, os.MkdirAll(filepath.Dir(cluster.IdentityTokenPath), 0o750))
	require.NoError(t, os.WriteFile(cluster.IdentityTokenPath, []byte(fakeIdentity), 0o600))

	for name, c := range map[string]struct {
		models []config.ModelConfig
		warned string
	}{
		"the same settings":       {[]config.ModelConfig{m, same}, ""},
		"another workspace":       {[]config.ModelConfig{m, other}, "share an identity token file"},
		"the pod's own token":     {[]config.ModelConfig{cluster}, "token for the cluster's own API"},
		"a token file of its own": {[]config.ModelConfig{m}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var logged bytes.Buffer
			previous, level := log.Logger, zerolog.GlobalLevel()
			log.Logger = zerolog.New(&logged)
			zerolog.SetGlobalLevel(zerolog.DebugLevel)
			t.Cleanup(func() { log.Logger = previous; zerolog.SetGlobalLevel(level) })
			use(t, newService(t, false), config.ModelsConfig{Connections: c.models})
			if c.warned == "" {
				assert.NotContains(t, logged.String(), "identity token")
			} else {
				assert.Contains(t, logged.String(), c.warned)
			}
			assert.NotContains(t, logged.String(), fakeIdentity)
		})
	}
}
