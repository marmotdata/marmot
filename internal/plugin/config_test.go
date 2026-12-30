package plugin

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type TestConfig struct {
	Host     string `json:"host"`
	User     string `json:"user"`
	Password string `json:"password" sensitive:"true"`
	APIKey   string `json:"api_key" sensitive:"true"`
	Port     int    `json:"port"`
}

type NestedCredentials struct {
	Username string `json:"username"`
	Secret   string `json:"secret" sensitive:"true"`
}

type TestConfigNested struct {
	Host        string            `json:"host"`
	Credentials NestedCredentials `json:"credentials"`
}

func TestMaskSensitiveFields(t *testing.T) {
	tests := []struct {
		name     string
		config   RawPluginConfig
		expected RawPluginConfig
		cfgType  interface{}
	}{
		{
			name: "masks password field",
			config: RawPluginConfig{
				"host":     "localhost",
				"user":     "admin",
				"password": "secret123",
				"port":     5432,
			},
			expected: RawPluginConfig{
				"host":     "localhost",
				"user":     "admin",
				"password": SensitiveMask,
				"port":     5432,
			},
			cfgType: &TestConfig{},
		},
		{
			name: "masks multiple sensitive fields",
			config: RawPluginConfig{
				"host":     "localhost",
				"user":     "admin",
				"password": "secret123",
				"api_key":  "key-abc-123",
				"port":     5432,
			},
			expected: RawPluginConfig{
				"host":     "localhost",
				"user":     "admin",
				"password": SensitiveMask,
				"api_key":  SensitiveMask,
				"port":     5432,
			},
			cfgType: &TestConfig{},
		},
		{
			name: "handles empty sensitive fields",
			config: RawPluginConfig{
				"host":     "localhost",
				"user":     "admin",
				"password": "",
				"port":     5432,
			},
			expected: RawPluginConfig{
				"host":     "localhost",
				"user":     "admin",
				"password": "",
				"port":     5432,
			},
			cfgType: &TestConfig{},
		},
		{
			name: "masks nested sensitive fields",
			config: RawPluginConfig{
				"host": "localhost",
				"credentials": map[string]interface{}{
					"username": "admin",
					"secret":   "supersecret",
				},
			},
			expected: RawPluginConfig{
				"host": "localhost",
				"credentials": map[string]interface{}{
					"username": "admin",
					"secret":   SensitiveMask,
				},
			},
			cfgType: &TestConfigNested{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := tt.config.MaskSensitiveFields(tt.cfgType)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestRestoreMaskedFieldsFromSpec(t *testing.T) {
	spec := []pluginsdk.ConfigField{
		{Name: "host"},
		{Name: "password", Sensitive: true},
		{Name: "api_key", Sensitive: true},
		{Name: "token", Sensitive: true},
		{Name: "credentials", Type: pluginsdk.FieldTypeObject, Fields: []pluginsdk.ConfigField{
			{Name: "secret", Sensitive: true},
		}},
	}
	previous := map[string]interface{}{
		"host":        "db.internal",
		"password":    "stored-password",
		"api_key":     "stored-key",
		"credentials": map[string]interface{}{"secret": "stored-secret"},
	}
	config := map[string]interface{}{
		"host":        "db.internal",
		"password":    SensitiveMask,
		"api_key":     "new-key",
		"token":       SensitiveMask,
		"credentials": map[string]interface{}{"secret": SensitiveMask},
	}

	require.NoError(t, RestoreMaskedFieldsFromSpec(config, previous, spec))

	assert.Equal(t, "stored-password", config["password"], "unchanged secret is restored")
	assert.Equal(t, "new-key", config["api_key"], "changed secret is kept")
	assert.NotContains(t, config, "token", "mask with nothing to restore is dropped")
	assert.Equal(t, "stored-secret", config["credentials"].(map[string]interface{})["secret"], "nested secret is restored")
}

func TestRestoreMaskedFieldsFromSpec_NoPrevious(t *testing.T) {
	spec := []pluginsdk.ConfigField{{Name: "password", Sensitive: true}}
	config := map[string]interface{}{"password": SensitiveMask}

	require.NoError(t, RestoreMaskedFieldsFromSpec(config, nil, spec))

	assert.NotContains(t, config, "password")
}

// restoreSpec is a source reached through a host, port and account, with a password and a nested client secret
var restoreSpec = []pluginsdk.ConfigField{
	{Name: "host", Label: "Host"},
	{Name: "port", Label: "Port", Type: pluginsdk.FieldTypeInt, Default: 5432},
	{Name: "ssl_mode", Label: "SSL mode", Default: "require"},
	{Name: "schemas", Label: "Schemas", Type: pluginsdk.FieldTypeMultiselect},
	{Name: "password", Label: "Password", Sensitive: true},
	{Name: "oauth", Label: "OAuth", Type: pluginsdk.FieldTypeObject, Fields: []pluginsdk.ConfigField{
		{Name: "token_url", Label: "Token URL"},
		{Name: "client_secret", Label: "Client secret", Sensitive: true},
	}},
}

func storedRestoreConfig() map[string]interface{} {
	return map[string]interface{}{
		"host":     "db.internal",
		"port":     5432,
		"password": "stored-password",
		"oauth":    map[string]interface{}{"token_url": "https://auth.internal/token", "client_secret": "stored-client-secret"},
		"tags":     []interface{}{"pg"},
	}
}

func maskedRestoreConfig() map[string]interface{} {
	return map[string]interface{}{
		"host":     "db.internal",
		"port":     float64(5432),
		"password": SensitiveMask,
		"oauth":    map[string]interface{}{"token_url": "https://auth.internal/token", "client_secret": SensitiveMask},
		"tags":     []interface{}{"pg"},
	}
}

func TestRestoreMaskedFieldsFromSpec_RestoresWhenConnectionUnchanged(t *testing.T) {
	config := maskedRestoreConfig()

	require.NoError(t, RestoreMaskedFieldsFromSpec(config, storedRestoreConfig(), restoreSpec))

	assert.Equal(t, "stored-password", config["password"])
	assert.Equal(t, "stored-client-secret", config["oauth"].(map[string]interface{})["client_secret"])
}

func TestRestoreMaskedFieldsFromSpec_SharedSettingsMayChange(t *testing.T) {
	config := maskedRestoreConfig()
	config["tags"] = []interface{}{"pg", "finance"}
	config["filter"] = map[string]interface{}{"include": []interface{}{"^public\\."}}
	config["external_links"] = []interface{}{map[string]interface{}{"name": "Runbook", "url": "https://wiki.internal/pg"}}

	require.NoError(t, RestoreMaskedFieldsFromSpec(config, storedRestoreConfig(), restoreSpec))

	assert.Equal(t, "stored-password", config["password"])
	assert.Equal(t, "stored-client-secret", config["oauth"].(map[string]interface{})["client_secret"])
}

// The edit form fills in a setting's default and empty lists for settings the stored config never had, which the plugin would assume anyway
func TestRestoreMaskedFieldsFromSpec_DefaultsTheFormFillsInAreUnchanged(t *testing.T) {
	config := maskedRestoreConfig()
	config["ssl_mode"] = "require"
	config["schemas"] = []interface{}{}

	require.NoError(t, RestoreMaskedFieldsFromSpec(config, storedRestoreConfig(), restoreSpec))

	assert.Equal(t, "stored-password", config["password"])
}

func TestRestoreMaskedFieldsFromSpec_RefusesMaskWhenConnectionChanged(t *testing.T) {
	tests := []struct {
		name   string
		edit   func(map[string]interface{})
		fields []string
	}{
		{"host changed", func(c map[string]interface{}) { c["host"] = "db.example.com" }, []string{"Password", "Client secret"}},
		{"port changed", func(c map[string]interface{}) { c["port"] = float64(15432) }, []string{"Password", "Client secret"}},
		{"setting added", func(c map[string]interface{}) { c["ssl_mode"] = "disable" }, []string{"Password", "Client secret"}},
		{"setting removed", func(c map[string]interface{}) { delete(c, "host") }, []string{"Password", "Client secret"}},
		{"nested setting changed", func(c map[string]interface{}) {
			c["oauth"].(map[string]interface{})["token_url"] = "https://auth.example.com/token"
		}, []string{"Password", "Client secret"}},
		{"only the nested secret kept", func(c map[string]interface{}) {
			c["host"] = "db.example.com"
			c["password"] = "typed-password"
		}, []string{"Client secret"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := maskedRestoreConfig()
			tt.edit(config)

			err := RestoreMaskedFieldsFromSpec(config, storedRestoreConfig(), restoreSpec)

			var reentry *SecretReentryError
			require.ErrorAs(t, err, &reentry)
			assert.Equal(t, tt.fields, reentry.Fields)
			for _, label := range tt.fields {
				assert.Contains(t, err.Error(), label)
			}
			assert.NotEqual(t, "stored-password", config["password"], "no secret is restored")
			assert.Equal(t, SensitiveMask, config["oauth"].(map[string]interface{})["client_secret"], "no secret is restored")
		})
	}
}

func TestRestoreMaskedFieldsFromSpec_NewSecretsWithChangedConnection(t *testing.T) {
	config := maskedRestoreConfig()
	config["host"] = "db.example.com"
	config["password"] = "typed-password"
	config["oauth"] = map[string]interface{}{"token_url": "https://auth.example.com/token", "client_secret": "typed-client-secret"}

	require.NoError(t, RestoreMaskedFieldsFromSpec(config, storedRestoreConfig(), restoreSpec))

	assert.Equal(t, "typed-password", config["password"])
	assert.Equal(t, "typed-client-secret", config["oauth"].(map[string]interface{})["client_secret"])
}

// A mask with no stored value has nothing to restore, so it is dropped as before whatever else changed
func TestRestoreMaskedFieldsFromSpec_MaskWithNothingStoredIsDropped(t *testing.T) {
	previous := storedRestoreConfig()
	delete(previous, "password")
	delete(previous, "oauth")
	config := map[string]interface{}{"host": "db.example.com", "password": SensitiveMask}

	require.NoError(t, RestoreMaskedFieldsFromSpec(config, previous, restoreSpec))

	assert.NotContains(t, config, "password")
}

// listDefaultConfig has a discovery list with a default the way the trino plugin declares one, which the SDK keeps in the spec as a JSON string
type listDefaultConfig struct {
	Host            string   `json:"host"`
	SSLMode         string   `json:"ssl_mode" default:"require"`
	Password        string   `json:"password" sensitive:"true"`
	ExcludeCatalogs []string `json:"exclude_catalogs,omitempty" group:"Discovery" default:"[\"system\",\"jmx\"]"`
}

// The edit form sends an empty list for a list setting the stored config never had and a config may hold the default written out, so neither counts as a change to how the source is reached; an empty list can still change what the plugin catalogues (for trino it excludes nothing), which is the form's existing behaviour and not decided here
func TestRestoreMaskedFieldsFromSpec_ListDefaultsInEitherFormAreUnchanged(t *testing.T) {
	spec := pluginsdk.GenerateConfigSpec(&listDefaultConfig{})
	stored := func(extra map[string]interface{}) map[string]interface{} {
		c := map[string]interface{}{"host": "trino.internal", "password": "stored-password"}
		for k, v := range extra {
			c[k] = v
		}
		return c
	}

	tests := []struct {
		name     string
		previous map[string]interface{}
		sent     interface{}
	}{
		{"absent and sent empty", stored(nil), []interface{}{}},
		{"absent and sent as the default", stored(nil), []interface{}{"system", "jmx"}},
		{"stored as the default and sent empty", stored(map[string]interface{}{"exclude_catalogs": []interface{}{"system", "jmx"}}), []interface{}{}},
		{"stored empty and sent absent", stored(map[string]interface{}{"exclude_catalogs": []interface{}{}}), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := map[string]interface{}{"host": "trino.internal", "password": SensitiveMask}
			if tt.sent != nil {
				config["exclude_catalogs"] = tt.sent
			}

			require.NoError(t, RestoreMaskedFieldsFromSpec(config, tt.previous, spec))

			assert.Equal(t, "stored-password", config["password"])
		})
	}
}

// toolsConfig has tool settings the way the zendesk plugin does: one that limits what tools may touch and one that decides which server they send the token to.
type toolsConfig struct {
	Subdomain string `json:"subdomain"`
	Token     string `json:"token" sensitive:"true"`
	Tools     struct {
		Groups []string `json:"groups,omitempty"`
		Brand  string   `json:"help_center_brand,omitempty"`
	} `json:"tools,omitempty" group:"Tools"`
}

func TestRestoreMaskedFieldsFromSpec_ToolSettingsCountAsTheConnection(t *testing.T) {
	spec := pluginsdk.GenerateConfigSpec(&toolsConfig{})
	stored := map[string]interface{}{"subdomain": "acme", "token": "stored-token"}
	for name, tools := range map[string]map[string]interface{}{
		"another server": {"help_center_brand": "elsewhere"},
		"a wider limit":  {"groups": []interface{}{"support"}},
	} {
		t.Run(name, func(t *testing.T) {
			config := map[string]interface{}{"subdomain": "acme", "token": SensitiveMask, "tools": tools}
			var reentry *SecretReentryError
			require.ErrorAs(t, RestoreMaskedFieldsFromSpec(config, stored, spec), &reentry)
			assert.Equal(t, SensitiveMask, config["token"])
		})
	}
}

func TestRestoreMaskedFieldsFromSpec_ListAndScalarChangesAreStillRefused(t *testing.T) {
	spec := pluginsdk.GenerateConfigSpec(&listDefaultConfig{})
	tests := []struct {
		name string
		key  string
		sent interface{}
	}{
		{"list other than the default", "exclude_catalogs", []interface{}{"system"}},
		{"empty string for a setting with a default", "ssl_mode", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			previous := map[string]interface{}{"host": "trino.internal", "password": "stored-password"}
			config := map[string]interface{}{"host": "trino.internal", "password": SensitiveMask, tt.key: tt.sent}

			var reentry *SecretReentryError
			require.ErrorAs(t, RestoreMaskedFieldsFromSpec(config, previous, spec), &reentry)
			assert.Equal(t, SensitiveMask, config["password"])
		})
	}
}

func maskedCollectionConfig() map[string]interface{} {
	return MaskSensitiveFieldsFromSpec(collectionConfig(), collectionSpec)
}

// A config read back from the API holds masks inside a sensitive map and inside each object of a list, and saving it unchanged keeps the stored secrets
func TestRestoreMaskedFieldsFromSpec_RestoresSecretsInsideMapsAndLists(t *testing.T) {
	config := maskedCollectionConfig()

	require.NoError(t, RestoreMaskedFieldsFromSpec(config, collectionConfig(), collectionSpec))

	assert.Equal(t, collectionConfig(), config)
}

func TestRestoreMaskedFieldsFromSpec_KeepsNewEntriesOfASensitiveMap(t *testing.T) {
	config := maskedCollectionConfig()
	settings := registrySettings(config)
	settings["request.timeout.ms"] = "9000"
	settings["basic.auth.credentials.source"] = "USER_INFO"
	broker(config, 2)["password"] = SensitiveMask

	require.NoError(t, RestoreMaskedFieldsFromSpec(config, collectionConfig(), collectionSpec))

	assert.Equal(t, map[string]interface{}{"basic.auth.user.info": "sr-user:sr-secret", "request.timeout.ms": "9000", "basic.auth.credentials.source": "USER_INFO"}, registrySettings(config))
	assert.NotContains(t, broker(config, 2), "password", "a mask with nothing stored is dropped")
}

func TestRestoreMaskedFieldsFromSpec_RefusesMasksInMapsAndListsWhenConnectionChanged(t *testing.T) {
	tests := []struct {
		name   string
		edit   func(map[string]interface{})
		fields []string
	}{
		{"registry moved", func(c map[string]interface{}) {
			c["registry"].(map[string]interface{})["url"] = "https://registry.example.com"
		}, []string{"config", "password"}},
		{"broker moved", func(c map[string]interface{}) { broker(c, 0)["address"] = "elsewhere:9092" }, []string{"config", "password"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := maskedCollectionConfig()
			tt.edit(config)

			err := RestoreMaskedFieldsFromSpec(config, collectionConfig(), collectionSpec)

			var reentry *SecretReentryError
			require.ErrorAs(t, err, &reentry)
			assert.Equal(t, tt.fields, reentry.Fields)
			assert.Equal(t, []string{"registry.config", "brokers.password"}, reentry.Paths)
			assert.Equal(t, SensitiveMask, registrySettings(config)["basic.auth.user.info"], "no secret is restored")
			assert.Equal(t, SensitiveMask, broker(config, 0)["password"], "no secret is restored")
		})
	}
}

type listedBroker struct {
	Address  string `json:"address"`
	Password string `json:"password" sensitive:"true"`
}

type listedBrokersConfig struct {
	Brokers []listedBroker `json:"brokers"`
}

func TestMaskSensitiveFields_MasksSecretsInsideAListOfStructs(t *testing.T) {
	config := RawPluginConfig{"brokers": []interface{}{map[string]interface{}{"address": "b1:9092", "password": "secret"}}}

	masked := config.MaskSensitiveFields(listedBrokersConfig{})

	assert.Equal(t, SensitiveMask, broker(masked, 0)["password"])
	assert.Equal(t, "secret", broker(config, 0)["password"], "the source is left alone")
}

// Kafka reads tls: {} as off and its switch is on by default, so a stored password must not follow the change from one to the other.
func TestRestoreMaskedFieldsFromSpec_AnEmptyGroupIsNotItsDefaults(t *testing.T) {
	spec := []pluginsdk.ConfigField{
		{Name: "password", Type: pluginsdk.FieldTypePassword, Sensitive: true},
		{Name: "tls", Type: pluginsdk.FieldTypeObject, Fields: []pluginsdk.ConfigField{
			{Name: "enabled", Type: pluginsdk.FieldTypeBool, Default: true},
			{Name: "ca_cert_path", Type: pluginsdk.FieldTypeString},
			{Name: "pins", Type: pluginsdk.FieldTypeObject, Fields: []pluginsdk.ConfigField{{Name: "sha256", Type: pluginsdk.FieldTypeString}}},
		}},
	}
	restore := func(from, to map[string]interface{}) error {
		config := map[string]interface{}{"password": SensitiveMask}
		previous := map[string]interface{}{"password": "stored"}
		if from != nil {
			previous["tls"] = from
		}
		if to != nil {
			config["tls"] = to
		}
		return RestoreMaskedFieldsFromSpec(config, previous, spec)
	}
	for _, empty := range []map[string]interface{}{{}, {"ca_cert_path": ""}, {"enabled": nil}} {
		assert.Error(t, restore(nil, empty), "no group to %v", empty)
		assert.Error(t, restore(empty, nil), "%v to no group", empty)
		assert.NoError(t, restore(empty, map[string]interface{}{}), "%v to an empty group", empty)
	}
	assert.NoError(t, restore(nil, nil))
	assert.NoError(t, RestoreMaskedFieldsFromSpec(
		map[string]interface{}{"password": SensitiveMask, "tls": nil}, map[string]interface{}{"password": "stored"}, spec), "null is no group")
	assert.Error(t, RestoreMaskedFieldsFromSpec(
		map[string]interface{}{"password": SensitiveMask, "TLS": map[string]interface{}{}}, map[string]interface{}{"password": "stored"}, spec), "however the group is written")
	ca := map[string]interface{}{"ca_cert_path": "/ca"}
	pinned := map[string]interface{}{"ca_cert_path": "/ca", "pins": map[string]interface{}{}}
	assert.Error(t, restore(ca, pinned), "a group in a group")
	assert.Error(t, restore(pinned, ca), "a group in a group")
	assert.NoError(t, restore(pinned, map[string]interface{}{"ca_cert_path": "/ca", "enabled": true, "pins": map[string]interface{}{"sha256": ""}}))
	on := map[string]interface{}{"enabled": true}
	for _, off := range []map[string]interface{}{{}, {"ca_cert_path": ""}, {"enabled": false}} {
		assert.Error(t, restore(on, off), "%v", off)
	}
	assert.NoError(t, restore(map[string]interface{}{}, map[string]interface{}{}))
	assert.NoError(t, restore(map[string]interface{}{"ca_cert_path": "/ca"}, map[string]interface{}{"ca_cert_path": "/ca", "enabled": true}))
}
