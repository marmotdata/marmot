package plugin

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/crypto"
)

var nestedSpec = []pluginsdk.ConfigField{
	{Name: "host", Type: pluginsdk.FieldTypeString},
	{Name: "password", Type: pluginsdk.FieldTypeString, Sensitive: true},
	{Name: "authentication", Type: pluginsdk.FieldTypeObject, Fields: []pluginsdk.ConfigField{
		{Name: "username", Type: pluginsdk.FieldTypeString},
		{Name: "password", Type: pluginsdk.FieldTypeString, Sensitive: true},
	}},
}

func newTestEncryptor(t *testing.T) *crypto.Encryptor {
	t.Helper()
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	enc, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	return enc
}

func nestedConfig() map[string]interface{} {
	return map[string]interface{}{
		"host":     "kafka:9092",
		"password": "top-secret",
		"authentication": map[string]interface{}{
			"username": "marmot",
			"password": "nested-secret",
		},
	}
}

func TestEncryptConfigEncryptsNestedFields(t *testing.T) {
	enc := newTestEncryptor(t)
	config := nestedConfig()

	require.NoError(t, EncryptConfig(config, nestedSpec, enc))

	auth := config["authentication"].(map[string]interface{})
	assert.NotEqual(t, "top-secret", config["password"])
	assert.NotEqual(t, "nested-secret", auth["password"])
	assert.True(t, crypto.LooksEncrypted(auth["password"].(string)))
	assert.Equal(t, "marmot", auth["username"], "non-sensitive nested fields stay readable")
	assert.Equal(t, "kafka:9092", config["host"])

	require.NoError(t, DecryptConfig(config, nestedSpec, enc))
	assert.Equal(t, nestedConfig(), config)
}

func TestDecryptConfigDoesNotMutateShallowCopySource(t *testing.T) {
	enc := newTestEncryptor(t)
	stored := nestedConfig()
	require.NoError(t, EncryptConfig(stored, nestedSpec, enc))
	storedNested := stored["authentication"].(map[string]interface{})["password"]

	copied := make(map[string]interface{}, len(stored))
	for k, v := range stored {
		copied[k] = v
	}
	require.NoError(t, DecryptConfig(copied, nestedSpec, enc))

	assert.Equal(t, "nested-secret", copied["authentication"].(map[string]interface{})["password"])
	assert.Equal(t, storedNested, stored["authentication"].(map[string]interface{})["password"], "decrypting a shallow copy must leave the stored ciphertext alone")
}

func TestDecryptConfigFailsClosedOnPlaintext(t *testing.T) {
	enc := newTestEncryptor(t)
	err := DecryptConfig(nestedConfig(), nestedSpec, enc)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "top-secret", "errors must not echo secret values")
	assert.NotContains(t, err.Error(), "nested-secret")
}

func TestDecryptConfigRejectsOtherKey(t *testing.T) {
	config := nestedConfig()
	require.NoError(t, EncryptConfig(config, nestedSpec, newTestEncryptor(t)))
	assert.Error(t, DecryptConfig(config, nestedSpec, newTestEncryptor(t)))
}

func TestEncryptPlaintextFields(t *testing.T) {
	enc := newTestEncryptor(t)

	t.Run("encrypts legacy nested plaintext only", func(t *testing.T) {
		config := nestedConfig()
		topCipher, err := enc.EncryptString("top-secret")
		require.NoError(t, err)
		config["password"] = topCipher

		changed, err := EncryptPlaintextFields(config, nestedSpec, enc)
		require.NoError(t, err)
		assert.True(t, changed)
		assert.Equal(t, topCipher, config["password"], "existing ciphertext is not re-encrypted")

		require.NoError(t, DecryptConfig(config, nestedSpec, enc))
		assert.Equal(t, nestedConfig(), config)
	})

	t.Run("is a no-op on encrypted config", func(t *testing.T) {
		config := nestedConfig()
		require.NoError(t, EncryptConfig(config, nestedSpec, enc))
		changed, err := EncryptPlaintextFields(config, nestedSpec, enc)
		require.NoError(t, err)
		assert.False(t, changed)
	})

	t.Run("never wraps ciphertext from another key", func(t *testing.T) {
		config := nestedConfig()
		require.NoError(t, EncryptConfig(config, nestedSpec, newTestEncryptor(t)))
		before := config["authentication"].(map[string]interface{})["password"]

		changed, err := EncryptPlaintextFields(config, nestedSpec, enc)
		require.NoError(t, err)
		assert.False(t, changed)
		assert.Equal(t, before, config["authentication"].(map[string]interface{})["password"])
	})

	t.Run("leaves masks alone", func(t *testing.T) {
		config := map[string]interface{}{"password": SensitiveMask}
		changed, err := EncryptPlaintextFields(config, nestedSpec, enc)
		require.NoError(t, err)
		assert.False(t, changed)
		assert.Equal(t, SensitiveMask, config["password"])
	})
}

func TestMaskSensitiveFieldsFromSpecDoesNotMutateSource(t *testing.T) {
	config := nestedConfig()

	masked := MaskSensitiveFieldsFromSpec(config, nestedSpec)

	assert.Equal(t, SensitiveMask, masked["password"])
	assert.Equal(t, SensitiveMask, masked["authentication"].(map[string]interface{})["password"])
	assert.Equal(t, nestedConfig(), map[string]interface{}(config), "masking must not change the caller's nested maps")
}

// collectionSpec has a free map of settings that may carry credentials, marked sensitive as a whole, and a list of objects each holding a secret
var collectionSpec = []pluginsdk.ConfigField{
	{Name: "host", Type: pluginsdk.FieldTypeString},
	{Name: "registry", Type: pluginsdk.FieldTypeObject, Fields: []pluginsdk.ConfigField{
		{Name: "url", Type: pluginsdk.FieldTypeString},
		{Name: "config", Type: pluginsdk.FieldTypePassword, Sensitive: true},
	}},
	{Name: "brokers", Type: pluginsdk.FieldTypeObject, IsArray: true, Fields: []pluginsdk.ConfigField{
		{Name: "address", Type: pluginsdk.FieldTypeString},
		{Name: "password", Type: pluginsdk.FieldTypeString, Sensitive: true},
	}},
}

func collectionConfig() map[string]interface{} {
	return map[string]interface{}{
		"host": "kafka:9092",
		"registry": map[string]interface{}{
			"url":    "https://registry.internal",
			"config": map[string]interface{}{"basic.auth.user.info": "sr-user:sr-secret", "request.timeout.ms": "5000"},
		},
		"brokers": []interface{}{
			map[string]interface{}{"address": "b1:9092", "password": "broker-one-secret"},
			map[string]interface{}{"address": "b2:9092", "password": "broker-two-secret"},
			map[string]interface{}{"address": "b3:9092"},
		},
	}
}

func registrySettings(config map[string]interface{}) map[string]interface{} {
	return config["registry"].(map[string]interface{})["config"].(map[string]interface{})
}

func broker(config map[string]interface{}, i int) map[string]interface{} {
	return config["brokers"].([]interface{})[i].(map[string]interface{})
}

func TestEncryptConfig_EncryptsEveryValueOfASensitiveMap(t *testing.T) {
	enc := newTestEncryptor(t)
	config := collectionConfig()

	require.NoError(t, EncryptConfig(config, collectionSpec, enc))

	settings := registrySettings(config)
	assert.Len(t, settings, 2, "the keys stay so the plugin still finds each setting")
	for key, value := range settings {
		assert.True(t, crypto.LooksEncrypted(value.(string)), key)
	}
	assert.Equal(t, "https://registry.internal", config["registry"].(map[string]interface{})["url"])

	require.NoError(t, DecryptConfig(config, collectionSpec, enc))
	assert.Equal(t, collectionConfig(), config)
}

func TestEncryptConfig_EncryptsSensitiveFieldsInsideAListOfObjects(t *testing.T) {
	enc := newTestEncryptor(t)
	stored := collectionConfig()
	copied := make(map[string]interface{}, len(stored))
	for k, v := range stored {
		copied[k] = v
	}

	require.NoError(t, EncryptConfig(copied, collectionSpec, enc))

	assert.True(t, crypto.LooksEncrypted(broker(copied, 0)["password"].(string)))
	assert.True(t, crypto.LooksEncrypted(broker(copied, 1)["password"].(string)))
	assert.Equal(t, "b1:9092", broker(copied, 0)["address"])
	assert.NotContains(t, broker(copied, 2), "password")
	assert.Equal(t, collectionConfig(), stored, "encrypting a shallow copy must leave the source's lists and maps alone")

	require.NoError(t, DecryptConfig(copied, collectionSpec, enc))
	assert.Equal(t, collectionConfig(), copied)
}

// A setting that becomes sensitive in a newer plugin was stored in plaintext, and the startup pass encrypts it
func TestEncryptPlaintextFields_EncryptsSensitiveMapsAndListsStoredInPlaintext(t *testing.T) {
	enc := newTestEncryptor(t)
	config := collectionConfig()

	changed, err := EncryptPlaintextFields(config, collectionSpec, enc)

	require.NoError(t, err)
	assert.True(t, changed)
	assert.True(t, crypto.LooksEncrypted(registrySettings(config)["basic.auth.user.info"].(string)))
	assert.True(t, crypto.LooksEncrypted(broker(config, 1)["password"].(string)))

	changed, err = EncryptPlaintextFields(config, collectionSpec, enc)
	require.NoError(t, err)
	assert.False(t, changed, "a second pass finds nothing left in plaintext")

	require.NoError(t, DecryptConfig(config, collectionSpec, enc))
	assert.Equal(t, collectionConfig(), config)
}

func TestMaskSensitiveFieldsFromSpec_MasksSensitiveMapsAndListsWithoutChangingTheSource(t *testing.T) {
	config := collectionConfig()

	masked := MaskSensitiveFieldsFromSpec(config, collectionSpec)

	assert.Equal(t, map[string]interface{}{"basic.auth.user.info": SensitiveMask, "request.timeout.ms": SensitiveMask}, registrySettings(masked))
	assert.Equal(t, SensitiveMask, broker(masked, 0)["password"])
	assert.Equal(t, SensitiveMask, broker(masked, 1)["password"])
	assert.Equal(t, "b2:9092", broker(masked, 1)["address"])
	assert.Equal(t, collectionConfig(), map[string]interface{}(config), "masking must not change the caller's maps or lists")
}
