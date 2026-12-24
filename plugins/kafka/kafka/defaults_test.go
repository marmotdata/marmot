package kafka

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// TestValidateIncludeFlags checks include_partition_info and include_topic_config default to true when absent and stay false when set false; Discover takes its config from Validate.
func TestValidateIncludeFlags(t *testing.T) {
	s := &Source{}
	if _, err := s.Validate(pluginsdk.RawConfig{"bootstrap_servers": "localhost:9092"}); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if !s.config.IncludePartitionInfo || !s.config.IncludeTopicConfig {
		t.Errorf("absent keys: include_partition_info=%v include_topic_config=%v, want both true", s.config.IncludePartitionInfo, s.config.IncludeTopicConfig)
	}

	if _, err := s.Validate(pluginsdk.RawConfig{"bootstrap_servers": "localhost:9092", "include_partition_info": false, "include_topic_config": false}); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if s.config.IncludePartitionInfo || s.config.IncludeTopicConfig {
		t.Errorf("explicit false: include_partition_info=%v include_topic_config=%v, want both false", s.config.IncludePartitionInfo, s.config.IncludeTopicConfig)
	}
}

func TestTLSIsOnUnlessTheConfigSaysOtherwise(t *testing.T) {
	for name, tt := range map[string]struct {
		tls  any
		want bool
	}{
		"null":                     {nil, true},
		"empty":                    {map[string]any{}, false},
		"only blanks":              {map[string]any{"ca_cert_path": "", "skip_verify": false}, false},
		"a CA certificate":         {map[string]any{"ca_cert_path": "/ca.pem"}, true},
		"skip_verify":              {map[string]any{"skip_verify": true}, true},
		"off":                      {map[string]any{"enabled": false}, false},
		"off with a certificate":   {map[string]any{"enabled": false, "ca_cert_path": "/ca.pem"}, false},
		"off, spelled in capitals": {map[string]any{"ENABLED": false, "ca_cert_path": "/ca.pem"}, false},
		"on":                       {map[string]any{"enabled": true}, true},
	} {
		config, err := loadConfig(pluginsdk.RawConfig{"bootstrap_servers": "localhost:9092", "tls": tt.tls})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if config.TLS.Enabled != tt.want {
			t.Errorf("%s: TLS on is %v, want %v", name, config.TLS.Enabled, tt.want)
		}
	}
	config, err := loadConfig(pluginsdk.RawConfig{"bootstrap_servers": "localhost:9092"})
	if err != nil || !config.TLS.Enabled {
		t.Errorf("without tls: on is %v, %v", config.TLS.Enabled, err)
	}
}
