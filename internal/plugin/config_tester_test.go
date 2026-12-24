package plugin

import (
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testerSpec() []pluginsdk.ConfigField {
	text := func(name string) pluginsdk.ConfigField {
		return pluginsdk.ConfigField{Name: name, Type: pluginsdk.FieldTypeString}
	}
	secret := func(name string) pluginsdk.ConfigField {
		return pluginsdk.ConfigField{Name: name, Type: pluginsdk.FieldTypePassword, Sensitive: true}
	}
	object := func(name string, fields ...pluginsdk.ConfigField) pluginsdk.ConfigField {
		return pluginsdk.ConfigField{Name: name, Type: pluginsdk.FieldTypeObject, Fields: fields}
	}
	brokers := object("brokers", text("host"), secret("password"), object("tls", text("ca")))
	brokers.IsArray = true
	return []pluginsdk.ConfigField{
		text("host"), secret("password"),
		{Name: "secure", Type: pluginsdk.FieldTypeBool, Default: true},
		object("tls", pluginsdk.ConfigField{Name: "enabled", Type: pluginsdk.FieldTypeBool, Default: true}, text("ca_cert_path")),
		object("sign_in", text("user"), secret("token"), object("proxy", text("host"), secret("key"))),
		brokers,
		{Name: "properties", Type: pluginsdk.FieldTypeObject},
	}
}

func testerSave(t *testing.T, from, to string) error {
	t.Helper()
	var stored, config map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(from), &stored))
	require.NoError(t, json.Unmarshal([]byte(to), &config))
	return RestoreMaskedFieldsFromSpec(config, stored, testerSpec())
}

func TestTesterAChangedConnectionAsksForTheSecret(t *testing.T) {
	for name, c := range map[string][2]string{
		"another host":                    {`{"host":"a","password":"s"}`, `{"host":"b","password":"********"}`},
		"another host, another spelling":  {`{"host":"a","password":"s"}`, `{"Host":"b","password":"********"}`},
		"a host beside the old one":       {`{"host":"a","password":"s"}`, `{"host":"a","HOST":"b","password":"********"}`},
		"a setting nobody knows":          {`{"password":"s"}`, `{"password":"********","proxy":{"host":"b"}}`},
		"a map entry":                     {`{"password":"s","properties":{"a":"b"}}`, `{"password":"********","properties":{"a":"c"}}`},
		"another user of a group":         {`{"sign_in":{"user":"a","token":"s"}}`, `{"sign_in":{"user":"b","token":"********"}}`},
		"a group in a group":              {`{"sign_in":{"token":"s","proxy":{"host":"a"}}}`, `{"sign_in":{"token":"********","proxy":{"host":"b"}}}`},
		"a group in a group appears":      {`{"sign_in":{"token":"s"}}`, `{"sign_in":{"token":"********","proxy":{}}}`},
		"a group in a group, by a secret": {`{"sign_in":{"token":"s"}}`, `{"sign_in":{"token":"********","proxy":{"key":"new"}}}`},
		"a host in a list":                {`{"brokers":[{"host":"a","password":"s"}]}`, `{"brokers":[{"host":"b","password":"********"}]}`},
		"another order in a list":         {`{"brokers":[{"host":"a","password":"s"},{"host":"b","password":"t"}]}`, `{"brokers":[{"host":"b","password":"********"},{"host":"a","password":"********"}]}`},
		"one more in a list":              {`{"brokers":[{"host":"a","password":"s"}]}`, `{"brokers":[{"host":"a","password":"********"},{"host":"b"}]}`},
		"an empty group in a list":        {`{"brokers":[{"host":"a","password":"s"}]}`, `{"brokers":[{"host":"a","password":"********","tls":{}}]}`},
		"a list where there was a group":  {`{"password":"s","tls":{"ca_cert_path":"/a"}}`, `{"password":"********","tls":[{"ca_cert_path":"/a"}]}`},
		"TLS off beside a certificate":    {`{"password":"s","tls":{"ca_cert_path":"/a"}}`, `{"password":"********","tls":{"ENABLED":false,"ca_cert_path":"/a"}}`},
		"TLS off, in another spelling":    {`{"password":"s"}`, `{"password":"********","Tls":{"enabled":false}}`},
	} {
		assert.Error(t, testerSave(t, c[0], c[1]), name)
	}
}

// A plugin takes null for false where the setting has a default of true, so null is not the default: Redis, NATS and MongoDB connect without TLS for tls: null, and Kafka for enabled: null beside a certificate.
func TestTesterNullIsNotTheDefault(t *testing.T) {
	assert.Error(t, testerSave(t, `{"password":"s"}`, `{"password":"********","secure":null}`), "from nothing said")
	assert.Error(t, testerSave(t, `{"password":"s","secure":true}`, `{"password":"********","secure":null}`), "from true")
	assert.Error(t, testerSave(t, `{"password":"s","tls":{"ca_cert_path":"/a"}}`, `{"password":"********","tls":{"enabled":null,"ca_cert_path":"/a"}}`), "in a group")
}

func TestTesterSavingUnchangedIsNotAsked(t *testing.T) {
	for _, stored := range []string{
		`{"password":"s","secure":null,"tls":{"enabled":null,"ca_cert_path":"/a"}}`,
		`{"Password":"s","TLS":{},"tags":null}`,
		`{"password":"s","brokers":[{"host":"a","password":"t","tls":null},{},null,"x"]}`,
		`{"sign_in":{"token":"s","proxy":{"key":"t"}},"brokers":[],"properties":{}}`,
		`{"sign_in":[{"token":"s"}],"tls":"x"}`,
		`{"password":["s",{"a":1}],"host":5}`,
	} {
		var config map[string]interface{}
		require.NoError(t, json.Unmarshal([]byte(stored), &config))
		masked, err := json.Marshal(MaskSensitiveFieldsFromSpec(config, testerSpec()))
		require.NoError(t, err)
		assert.NoError(t, testerSave(t, stored, string(masked)), stored)
	}
}
