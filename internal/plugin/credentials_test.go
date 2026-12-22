package plugin

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

func TestCredentialsInASettingThatIsSensitiveAsAWhole(t *testing.T) {
	spec := []pluginsdk.ConfigField{
		{Name: "consumer_config", Sensitive: true},
		{Name: "password", Sensitive: true},
		{Name: "tokens", Sensitive: true},
		{Name: "registry", Type: pluginsdk.FieldTypeObject, Fields: []pluginsdk.ConfigField{{Name: "config", Sensitive: true}, {Name: "url"}}},
	}
	values, ordinary := credentials(map[string]any{
		"password": "api",
		"tokens":   []any{"first-one", "0"},
		"host":     "db.example.com",
		"dsn":      "host=db user=svc password='in a dsn' sslmode=disable",
		"registry": map[string]any{"url": "https://svc:in%20url@registry:8081", "config": map[string]any{"basic.auth.user.info": "svc:registry-pass", "basic.auth.credentials.source": "USER_INFO"}},
		"consumer_config": map[string]any{
			"auto.offset.reset": "earliest", "linger.ms": "0", "client.id": "api", "group.id": "payments-consumer", "enable.ssl.certificate.verification": "true",
			"key.deserializer": "org.apache.kafka.common.serialization.StringDeserializer", "bootstrap.servers": "b-1.prod-eu-west-1.aws.example.cloud:9092", "ssl.key.location": "/etc/kafka/client.key",
			"sasl.password": "payments", "ssl.key.password": "0",
			"sasl.jaas.config": `org.apache.kafka.common.security.plain.PlainLoginModule required username="svc" password="in \"jaas\"";`,
			"sasl.username":    "QX7ZP2M4K9RT1VWB", "ssl.key.pem": "-----BEGIN PRIVATE KEY-----\nabc", "proxy": "http://svc:proxypass@proxy:3128", "trace.id": "5f0c1b9e-8f0e-4a52-9f43-0d3b8f6f2f11",
		},
	}, spec)
	assert.ElementsMatch(t, []string{
		"api", "first-one", "in a dsn", "in%20url", "in url", "svc:registry-pass", "registry-pass", "payments", `in \"jaas\"`, `in "jaas"`,
		"QX7ZP2M4K9RT1VWB", "-----BEGIN PRIVATE KEY-----\nabc", "proxypass", "5f0c1b9e-8f0e-4a52-9f43-0d3b8f6f2f11",
	}, values)
	assert.Equal(t, []string{
		"consumer_config.auto.offset.reset", "consumer_config.bootstrap.servers", "consumer_config.client.id", "consumer_config.enable.ssl.certificate.verification", "consumer_config.group.id",
		"consumer_config.key.deserializer", "consumer_config.linger.ms", "consumer_config.ssl.key.location", "consumer_config.ssl.key.password", "registry.config.basic.auth.credentials.source", "tokens",
	}, ordinary)
}

func TestNamesCredential(t *testing.T) {
	for _, name := range []string{"sasl.password", "saslPassword", "SASL_PASSWORD", "api_key", "apiKey", "client-secret", "X-Auth-Token", "ssl.key.password", "Authorization"} {
		assert.True(t, NamesCredential(name), name)
	}
	for _, name := range []string{"", "monkey", "keyboard", "client.id", "ssl.key.location", "tokenizer", "value.deserializer", "token_type", "sasl.mechanism"} {
		assert.False(t, NamesCredential(name), name)
	}
}

func TestIsOrdinaryWord(t *testing.T) {
	for _, v := range []string{"payments", "deployment", "dev-team", "Orders", "PROD", "2024", "payments/api"} {
		assert.True(t, IsOrdinaryWord(v), v)
	}
	for _, v := range []string{"", "-", "hunter2", "correct-horse-battery-staple", "xkqzjwpl", "pAyMents", "p@ss", "123456", "Passw0rd"} {
		assert.False(t, IsOrdinaryWord(v), v)
	}
}
