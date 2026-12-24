package runs

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

func stringPtr(s string) *string { return &s }

// A viewer sees only the shared settings of a run's config, so the run's error must not spell out the connection settings that were held back.
func TestRedactJobRunConfig_TakesConnectionDetailOutOfTheError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		config  map[string]interface{}
		message string
		hidden  []string
		kept    []string
	}{
		{
			name:    "address and account from the config",
			config:  map[string]interface{}{"host": "192.0.2.44", "port": float64(3306), "user": "app_reader", "database": "sales_db", "password": plugin.SensitiveMask, "tags": []interface{}{"mysql"}},
			message: "Plugin discovery failed: connecting to sales_db as app_reader: dial tcp 192.0.2.44:3306: i/o timeout",
			hidden:  []string{"192.0.2.44", "3306", "app_reader", "sales_db"},
			kept:    []string{"Plugin discovery failed", "i/o timeout"},
		},
		{
			name:    "address the host name resolved to",
			config:  map[string]interface{}{"host": "db.internal.example"},
			message: "Plugin discovery failed: dial tcp 192.0.2.7:5432: connect: connection refused",
			hidden:  []string{"192.0.2.7", "5432"},
			kept:    []string{"connection refused"},
		},
		{
			name:    "host name without a dot",
			config:  map[string]interface{}{"brokers": []interface{}{"kafka:9092"}},
			message: "Plugin discovery failed: kafka: client has run out of available brokers to talk to: dial tcp broker1:9092: lookup broker1: no such host",
			hidden:  []string{"broker1:9092", "kafka:9092"},
			kept:    []string{"no such host"},
		},
		{
			name:    "url and nested setting",
			config:  map[string]interface{}{"schema_registry": map[string]interface{}{"url": "https://registry.corp.example:8081"}},
			message: `Plugin discovery failed: Get "https://registry.corp.example:8081/subjects": EOF`,
			hidden:  []string{"registry.corp.example", "8081"},
			kept:    []string{"EOF"},
		},
		{
			name:    "user and database inside a connection string",
			config:  map[string]interface{}{"dsn": "postgres://etl:pw@db.internal/analytics?sslmode=require"},
			message: "Plugin discovery failed: failed to connect to `host=db.internal user=etl database=analytics`: hostname resolving error",
			hidden:  []string{"db.internal", "etl", "analytics"},
			kept:    []string{"hostname resolving error"},
		},
		{
			name:    "key value connection string",
			config:  map[string]interface{}{"connection_string": "Server=sql01.corp.example;Database=Billing;User Id=svc_billing;"},
			message: "Plugin discovery failed: login for svc_billing to Billing on sql01.corp.example failed",
			hidden:  []string{"sql01.corp.example", "Billing", "svc_billing"},
			kept:    []string{"failed"},
		},
		{
			name:    "unbracketed ipv6 address and zone",
			config:  map[string]interface{}{"host": "db6"},
			message: "Plugin discovery failed: connect to 2001:db8::7 failed; then dial tcp [fe80::1%eth0]:5432: refused at 11:37:51",
			hidden:  []string{"2001:db8::7", "fe80::1", "eth0", "5432"},
			kept:    []string{"failed", "refused", "11:37:51"},
		},
		{
			name:    "bare port",
			config:  map[string]interface{}{"host": "db.internal", "port": float64(5433)},
			message: "Plugin discovery failed: no server listening on port 5433, tried 5433 twice",
			hidden:  []string{"5433"},
			kept:    []string{"no server listening"},
		},
		{
			name:    "name the configured domain resolved to",
			config:  map[string]interface{}{"host": "db.internal"},
			message: "Plugin discovery failed: lookup replica-7.db.internal: no such host",
			hidden:  []string{"replica-7", "db.internal"},
			kept:    []string{"no such host"},
		},
		{
			name:    "ipv6 address",
			config:  map[string]interface{}{"host": "db6"},
			message: "Plugin discovery failed: dial tcp [2001:db8::7]:5432: i/o timeout",
			hidden:  []string{"2001:db8::7", "5432"},
			kept:    []string{"i/o timeout"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			run := &JobRun{Config: tc.config, ErrorMessage: stringPtr(tc.message), Log: stringPtr(tc.message)}

			RedactJobRunConfig(run)

			require.NotNil(t, run.ErrorMessage)
			require.NotNil(t, run.Log)
			for _, h := range tc.hidden {
				assert.NotContains(t, *run.ErrorMessage, h)
				assert.NotContains(t, *run.Log, h)
			}
			for _, k := range tc.kept {
				assert.Contains(t, *run.ErrorMessage, k)
			}
		})
	}
}

func TestRedactJobRunConfig_LeavesAnErrorWithoutConnectionDetailAlone(t *testing.T) {
	t.Parallel()
	const message = "Failed to validate plugin config: database is required"
	run := &JobRun{Config: map[string]interface{}{"host": "db.internal", "tags": []interface{}{"pg"}}, ErrorMessage: stringPtr(message)}

	RedactJobRunConfig(run)

	assert.Equal(t, message, *run.ErrorMessage)
	assert.Equal(t, map[string]interface{}{"tags": []interface{}{"pg"}}, run.Config)
}

// The shared settings are shown to viewers anyway, so a value that is only a tag is not worth hiding.
func TestRedactJobRunConfig_KeepsSharedSettingValuesInTheError(t *testing.T) {
	t.Parallel()
	run := &JobRun{Config: map[string]interface{}{"host": "db.internal", "tags": []interface{}{"warehouse"}}, ErrorMessage: stringPtr("tagging warehouse assets failed")}

	RedactJobRunConfig(run)

	assert.Equal(t, "tagging warehouse assets failed", *run.ErrorMessage)
}

func TestRedactRunForViewer_TakesConnectionDetailOutOfTheError(t *testing.T) {
	t.Parallel()
	run := &plugin.Run{
		Config:       plugin.RawPluginConfig{"host": "warehouse.corp.example", "user": "etl_reader", "tags": []interface{}{"pg"}},
		ErrorMessage: "failed to connect to `user=etl_reader database=analytics`: warehouse.corp.example (10.0.4.2:5432): timeout",
	}

	RedactRunForViewer(run)

	for _, h := range []string{"warehouse.corp.example", "etl_reader", "10.0.4.2"} {
		assert.NotContains(t, run.ErrorMessage, h)
	}
	assert.Contains(t, run.ErrorMessage, "timeout")
	assert.Equal(t, plugin.RawPluginConfig{"tags": []interface{}{"pg"}}, run.Config)
}

// A plugin may quote a secret it was given in an error, and the stored error is shown to everyone who can see the run, so the worker sweeps the decrypted secrets out before storing it.
func TestSecretValues_ListsEverySensitiveValueOfTheConfig(t *testing.T) {
	const id = "runs-error-secrets"
	if _, err := plugin.GetRegistry().Get(id); err != nil {
		require.NoError(t, plugin.GetRegistry().Register(pluginsdk.Meta{
			ID: id,
			ConfigSpec: []pluginsdk.ConfigField{
				{Name: "host"},
				{Name: "password", Sensitive: true},
				{Name: "auth", Type: "object", Fields: []pluginsdk.ConfigField{{Name: "token", Sensitive: true}, {Name: "user"}}},
			},
		}, nil))
	}
	config := map[string]interface{}{"host": "db.internal", "password": "p@ss w0rd", "auth": map[string]interface{}{"token": "tok-123", "user": "svc"}}

	redact := redactor(secretValues(id, config))

	assert.Equal(t, "login with [redacted] and [redacted] as svc on db.internal failed", redact("login with p@ss w0rd and tok-123 as svc on db.internal failed"))
}

func TestRedactor_ReplacesAValueThatContainsAnotherWhole(t *testing.T) {
	t.Parallel()
	redact := redactor([]string{"secret", "user:secret"})

	assert.Equal(t, "auth [redacted] refused", redact("auth user:secret refused"))
}

// quotingSource is a plugin that quotes the password it was given in its errors, failing in Validate or in Discover.
type quotingSource struct{ failIn string }

func (s quotingSource) Validate(config plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	if s.failIn == "validate" {
		return nil, fmt.Errorf("login refused for password %v", config["password"])
	}
	return config, nil
}

func (s quotingSource) Discover(_ context.Context, config plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	return nil, fmt.Errorf("login refused for password %v", config["password"])
}

// The worker stores a failed run's error, which everyone who can see the run reads, so a password the plugin quotes is swept out first.
func TestWorker_SweepsAQuotedPasswordOutOfTheStoredError(t *testing.T) {
	for _, failIn := range []string{"validate", "discover"} {
		t.Run(failIn, func(t *testing.T) {
			repo, ctx := newPostgresRepo(t)
			svc := NewScheduleService(repo)
			pluginID := "test-quoting-" + uuid.NewString()[:8]
			plugin.GetRegistry().Replace(pluginsdk.Meta{ID: pluginID, ConfigSpec: []pluginsdk.ConfigField{{Name: "host"}, {Name: "password", Sensitive: true}}}, quotingSource{failIn: failIn})
			schedule, err := svc.CreateSchedule(ctx, "quoting-"+uuid.NewString()[:8], pluginID, map[string]interface{}{"host": "db", "password": "correct-horse-battery"}, "", true, false, false, nil)
			require.NoError(t, err)
			run, err := svc.CreateJobRun(ctx, &schedule.ID, "scheduler")
			require.NoError(t, err)

			w := newWorker(svc, &recordingRuns{}, nil, plugin.GetRegistry(), false)
			assert.Error(t, w.executeJob(ctx, run))

			got, err := svc.GetJobRun(ctx, run.ID)
			require.NoError(t, err)
			require.NotNil(t, got.ErrorMessage)
			assert.Contains(t, *got.ErrorMessage, "login refused for password [redacted]")
			assert.NotContains(t, *got.ErrorMessage, "correct-horse-battery")
		})
	}
}

// A secret a few characters long would turn every message into a puzzle that spells it out if it were replaced wherever it appears, so it is replaced only where it stands as a word of its own.
func TestRedactor_ReplacesAShortSecretOnlyAsAWholeWord(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "Plugin discovery failed: bad password [redacted]", redactor([]string{"a"})("Plugin discovery failed: bad password a"))
	assert.Equal(t, "table abandoned, token [redacted]", redactor([]string{"ab"})("table abandoned, token ab"))
	assert.Equal(t, "value [redacted] refused", redactor([]string{"pw!"})("value pw! refused"))
	assert.Equal(t, "a long secret is swept even inside x[redacted]y", redactor([]string{"long-secret-value"})("a long secret is swept even inside xlong-secret-valuey"))
}
