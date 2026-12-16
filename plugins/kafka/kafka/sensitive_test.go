package kafka

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

func specField(fields []pluginsdk.ConfigField, path ...string) *pluginsdk.ConfigField {
	for i := range fields {
		if fields[i].Name != path[0] {
			continue
		}
		if len(path) == 1 {
			return &fields[i]
		}
		return specField(fields[i].Fields, path[1:]...)
	}
	return nil
}

// The free maps of client settings are where Schema Registry basic auth and SASL settings go, so Marmot must encrypt and mask them like the password.
func TestMeta_MarksTheSettingsMapsThatCarryCredentialsSensitive(t *testing.T) {
	spec := Meta().ConfigSpec
	for _, path := range [][]string{{"schema_registry", "config"}, {"consumer_config"}, {"authentication", "password"}} {
		field := specField(spec, path...)
		if field == nil {
			t.Fatalf("%v is not in the config spec", path)
		}
		if !field.Sensitive {
			t.Errorf("%v is not marked sensitive", path)
		}
	}
	for _, path := range [][]string{{"schema_registry", "url"}, {"bootstrap_servers"}} {
		if field := specField(spec, path...); field == nil || field.Sensitive {
			t.Errorf("%v should be in the spec and not sensitive", path)
		}
	}
}

// Configs saved before the maps were sensitive keep the same shape, so the plugin still reads them.
func TestValidate_ReadsSchemaRegistrySettingsFromTheMap(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{
		"bootstrap_servers": "localhost:9092",
		"schema_registry": map[string]any{
			"enabled": true,
			"url":     "http://localhost:8081",
			"config":  map[string]any{"basic.auth.user.info": "user:secret", "request.timeout.ms": "5000"},
		},
		"consumer_config": map[string]any{"sasl.username": "user"},
	})
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if got := s.config.SchemaRegistry.Config["basic.auth.user.info"]; got != "user:secret" {
		t.Errorf("basic.auth.user.info = %q", got)
	}
	if got := s.config.ConsumerConfig["sasl.username"]; got != "user" {
		t.Errorf("sasl.username = %q", got)
	}
}
