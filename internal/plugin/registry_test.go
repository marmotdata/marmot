package plugin

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestRegistry() *Registry {
	return &Registry{plugins: map[string]*RegistryEntry{}, sources: map[string]Source{}}
}

// settingsV1 is a plugin whose free map of settings is not yet sensitive; settingsV2 is its next version, which marks the map sensitive
var (
	settingsV1 = pluginsdk.Meta{ID: "settings-plugin", ConfigSpec: []pluginsdk.ConfigField{
		{Name: "host"},
		{Name: "password", Sensitive: true},
		{Name: "settings"},
	}}
	settingsV2 = pluginsdk.Meta{ID: "settings-plugin", ConfigSpec: []pluginsdk.ConfigField{
		{Name: "host"},
		{Name: "password", Sensitive: true},
		{Name: "settings", Type: pluginsdk.FieldTypePassword, Sensitive: true},
	}}
)

// A config saved under the version before is still in plaintext where the new version marks a field sensitive, until the stored configs are re-encrypted, and a run in that window must still read it
func TestReplace_ReadsAFieldThatJustBecameSensitiveAsPlaintextUntilSettled(t *testing.T) {
	enc := newTestEncryptor(t)
	reg := newTestRegistry()
	require.NoError(t, reg.Register(settingsV1, nil))
	stored := func() map[string]interface{} {
		password, err := enc.EncryptString("db-password")
		require.NoError(t, err)
		return map[string]interface{}{"host": "db", "password": password, "settings": map[string]interface{}{"auth": "user:secret"}}
	}

	reg.Replace(settingsV2, nil)

	config := stored()
	require.NoError(t, reg.DecryptConfig("settings-plugin", config, enc))
	assert.Equal(t, map[string]interface{}{"auth": "user:secret"}, config["settings"])
	assert.Equal(t, "db-password", config["password"])

	encrypted := stored()
	changed, err := EncryptPlaintextFields(encrypted, settingsV2.ConfigSpec, enc)
	require.NoError(t, err)
	require.True(t, changed)
	require.NoError(t, reg.DecryptConfig("settings-plugin", encrypted, enc), "a value already re-encrypted decrypts as usual")
	assert.Equal(t, map[string]interface{}{"auth": "user:secret"}, encrypted["settings"])

	plaintextPassword := stored()
	plaintextPassword["password"] = "db-password"
	assert.Error(t, reg.DecryptConfig("settings-plugin", plaintextPassword, enc), "a field that was already sensitive still fails closed on plaintext")

	entry, err := reg.Get("settings-plugin")
	require.NoError(t, err)
	reg.Settle(entry)
	assert.Error(t, reg.DecryptConfig("settings-plugin", stored(), enc), "once settled, plaintext fails closed again")
}

func TestReplace_TellsObserversAboutTheNewVersion(t *testing.T) {
	reg := newTestRegistry()
	require.NoError(t, reg.Register(settingsV1, nil))
	var seen []*RegistryEntry
	reg.OnReplace(func(entry *RegistryEntry) { seen = append(seen, entry) })

	reg.Replace(settingsV2, nil)

	current, err := reg.Get("settings-plugin")
	require.NoError(t, err)
	require.Len(t, seen, 1)
	assert.Same(t, current, seen[0])
}

// Settling a version that has since been replaced again must not settle the newer one, whose own new sensitive fields may still be in plaintext
func TestSettle_IgnoresAVersionThatWasReplacedAgain(t *testing.T) {
	enc := newTestEncryptor(t)
	reg := newTestRegistry()
	require.NoError(t, reg.Register(settingsV1, nil))
	reg.Replace(settingsV2, nil)
	older, err := reg.Get("settings-plugin")
	require.NoError(t, err)
	reg.Replace(settingsV1, nil)
	reg.Replace(settingsV2, nil)

	reg.Settle(older)

	config := map[string]interface{}{"settings": map[string]interface{}{"auth": "user:secret"}}
	assert.NoError(t, reg.DecryptConfig("settings-plugin", config, enc))
}
