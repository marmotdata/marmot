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
