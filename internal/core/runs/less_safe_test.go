package runs

import (
	"testing"

	"github.com/marmotdata/marmot/internal/plugin"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

func TestFindLessSafeSetting(t *testing.T) {
	t.Parallel()
	boolean := func(name string, on any) pluginsdk.ConfigField {
		return pluginsdk.ConfigField{Name: name, Type: pluginsdk.FieldTypeBool, Default: on}
	}
	redis := []pluginsdk.ConfigField{{Name: "host", Type: pluginsdk.FieldTypeString}, boolean("tls", "true"), boolean("tls_insecure", nil)}
	mssql := []pluginsdk.ConfigField{boolean("encrypt", true), boolean("trust_server_certificate", "false")}
	web := []pluginsdk.ConfigField{boolean("verify_ssl", "true")}
	group := func(name string, hidden bool) []pluginsdk.ConfigField {
		return []pluginsdk.ConfigField{
			{Name: "schema_registry", Type: pluginsdk.FieldTypeObject, Fields: []pluginsdk.ConfigField{boolean("enabled", true)}},
			{Name: name, Type: pluginsdk.FieldTypeObject, Hidden: hidden, Fields: []pluginsdk.ConfigField{boolean("skip_verify", nil), boolean("enabled", "true")}},
		}
	}
	kafka := group("tls", false)
	tlsOff := &LessSafeSetting{"plaintext", "tls.enabled", false}
	postgres := []pluginsdk.ConfigField{{Name: "ssl_mode", Type: pluginsdk.FieldTypeSelect, Default: "disable", Options: []pluginsdk.FieldOption{{Value: "disable"}, {Value: "require"}, {Value: "verify-full"}}}}
	mysql := []pluginsdk.ConfigField{{Name: "tls", Type: pluginsdk.FieldTypeSelect, Default: "false", Options: []pluginsdk.FieldOption{{Value: "false"}, {Value: "true"}, {Value: "skip-verify"}, {Value: "preferred"}}}}
	const (
		refused = "pinging database: failed to connect to `user=marmot database=postgres`: 127.0.0.1:5432 (127.0.0.1): server refused TLS connection"
		plain   = "connecting to Redis: tls: first record does not look like a TLS handshake"
		unknown = "connecting to Redis: tls: failed to verify certificate: x509: certificate signed by unknown authority"
		noNames = "pinging database: TLS Handshake failed: tls: failed to verify certificate: x509: cannot validate certificate for 127.0.0.1 because it doesn't contain any IP SANs"
	)
	for name, tc := range map[string]struct {
		message string
		spec    []pluginsdk.ConfigField
		config  plugin.RawPluginConfig
		want    *LessSafeSetting
	}{
		"plain text":                          {plain, redis, nil, &LessSafeSetting{"plaintext", "tls", false}},
		"an unknown certificate":              {unknown, redis, nil, &LessSafeSetting{"certificate", "tls_insecure", true}},
		"SQL Server's own certificate":        {noNames, mssql, nil, &LessSafeSetting{"certificate", "trust_server_certificate", true}},
		"SQL Server without encryption":       {"server does not support encryption", mssql, plugin.RawPluginConfig{"encrypt": true}, &LessSafeSetting{"plaintext", "encrypt", false}},
		"a check that is switched off":        {unknown, web, nil, &LessSafeSetting{"certificate", "verify_ssl", false}},
		"PostgreSQL without TLS":              {refused, postgres, plugin.RawPluginConfig{"ssl_mode": "require"}, &LessSafeSetting{"plaintext", "ssl_mode", "disable"}},
		"NATS without TLS":                    {"connecting to NATS: nats: secure connection not available: Secure (set by Secure, RootCAs, ClientCert or ClientTLSConfig) asks for TLS and localhost:4222 does not offer it", redis, nil, &LessSafeSetting{"plaintext", "tls", false}},
		"PostgreSQL's mode is off already":    {refused, postgres, nil, nil},
		"PostgreSQL's mode was left empty":    {refused, postgres, plugin.RawPluginConfig{"ssl_mode": ""}, nil},
		"PostgreSQL's unknown certificate":    {unknown, postgres, plugin.RawPluginConfig{"ssl_mode": "verify-full"}, nil},
		"a mode that cannot be off":           {refused, []pluginsdk.ConfigField{{Name: "ssl_mode", Type: pluginsdk.FieldTypeSelect, Options: []pluginsdk.FieldOption{{Value: "require"}}}}, plugin.RawPluginConfig{"ssl_mode": "require"}, nil},
		"MySQL without TLS":                   {"pinging database: TLS requested but server does not support TLS", mysql, plugin.RawPluginConfig{"tls": "skip-verify"}, &LessSafeSetting{"plaintext", "tls", "false"}},
		"MySQL's unknown certificate":         {noNames, mysql, plugin.RawPluginConfig{"tls": "true"}, &LessSafeSetting{"certificate", "tls", "skip-verify"}},
		"MySQL's certificate is not checked":  {noNames, mysql, plugin.RawPluginConfig{"tls": "skip-verify"}, nil},
		"TLS is off already":                  {plain, redis, plugin.RawPluginConfig{"tls": false}, nil},
		"the certificate is accepted already": {unknown, redis, plugin.RawPluginConfig{"tls_insecure": true}, nil},
		"no switch for the certificate":       {unknown, []pluginsdk.ConfigField{boolean("secure", "true")}, nil, nil},
		"no switch for TLS":                   {plain, web, nil, nil},
		"a certificate for another name":      {"x509: certificate is valid for db.example.com, not db.evil.example", redis, nil, nil},
		"a certificate out of date":           {"x509: certificate has expired or is not yet valid", redis, nil, nil},
		"the connection was closed":           {"server selection error: Last error: EOF", redis, nil, nil},
		"no answer":                           {"context deadline exceeded", redis, nil, nil},
		"a wrong password":                    {"WRONGPASS invalid username-password pair", redis, nil, nil},
		"Kafka's TLS left at its default":     {plain, kafka, nil, tlsOff},
		"Kafka's TLS switched on":             {plain, kafka, plugin.RawPluginConfig{"tls": map[string]any{"enabled": true, "skip_verify": true}}, tlsOff},
		"Kafka's TLS with a certificate only": {plain, kafka, plugin.RawPluginConfig{"tls": map[string]any{"ca_cert_path": "/ca.pem"}}, tlsOff},
		"Kafka's TLS is off already":          {plain, kafka, plugin.RawPluginConfig{"tls": map[string]any{"enabled": false}}, nil},
		"Kafka's unknown certificate":         {unknown, kafka, nil, nil},
		"Confluent's TLS stays on":            {plain, group("tls", true), nil, nil},
		"a group that is not about TLS":       {plain, group("proxy", false), nil, nil},
		"a setting that only shares the name": {plain, []pluginsdk.ConfigField{{Name: "tls", Type: pluginsdk.FieldTypeString, Default: "true"}}, nil, nil},
	} {
		assert.Equal(t, tc.want, FindLessSafeSetting(tc.message, tc.spec, tc.config), name)
	}
}
