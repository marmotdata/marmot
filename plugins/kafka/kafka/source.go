// Package kafka discovers topics from Apache Kafka clusters.
package kafka

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sr"
)

// Config for the Kafka plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	BootstrapServers string            `json:"bootstrap_servers" description:"Comma-separated list of bootstrap servers" validate:"required"`
	ClientID         string            `json:"client_id" group:"Advanced" label:"Client ID" description:"Client ID for the consumer"`
	Authentication   *AuthConfig       `json:"authentication,omitempty" description:"Authentication configuration"`
	ConsumerConfig   map[string]string `json:"consumer_config,omitempty" group:"Advanced" description:"Additional consumer configuration; every value is stored encrypted and shown masked, since it may hold credentials" sensitive:"true"`
	ClientTimeout    int               `json:"client_timeout_seconds" group:"Advanced" description:"Request timeout in seconds" validate:"omitempty,min=1,max=300"`
	TLS              *TLSConfig        `json:"tls,omitempty" group:"Authentication" description:"TLS configuration"`

	SchemaRegistry *SchemaRegistryConfig `json:"schema_registry,omitempty" group:"Advanced" description:"Schema Registry configuration"`

	IncludePartitionInfo bool `json:"include_partition_info" group:"Discovery" description:"Whether to include partition information in metadata" default:"true"`
	IncludeTopicConfig   bool `json:"include_topic_config" group:"Discovery" description:"Whether to include topic configuration in metadata" default:"true"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Which topics, consumer groups and Schema Registry subjects tools may change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner. Reads need no entry"`
}

// AuthConfig defines Kafka client authentication.
type AuthConfig struct {
	Type      string `json:"type" description:"Authentication type: none, sasl_plaintext, sasl_ssl, ssl" validate:"omitempty,oneof=none sasl_plaintext sasl_ssl ssl"`
	Username  string `json:"username,omitempty" description:"SASL username"`
	Password  string `json:"password,omitempty" description:"SASL password" sensitive:"true"`
	Mechanism string `json:"mechanism,omitempty" description:"SASL mechanism: PLAIN, SCRAM-SHA-256, SCRAM-SHA-512" validate:"omitempty,oneof=PLAIN SCRAM-SHA-256 SCRAM-SHA-512"`
}

// TLSConfig defines TLS options for the Kafka client.
type TLSConfig struct {
	Enabled    bool   `json:"enabled" description:"Whether to enable TLS" default:"true"`
	CertPath   string `json:"cert_path,omitempty" description:"Path to TLS certificate file"`
	KeyPath    string `json:"key_path,omitempty" description:"Path to TLS key file"`
	CACertPath string `json:"ca_cert_path,omitempty" description:"Path to TLS CA certificate file"`
	SkipVerify bool   `json:"skip_verify,omitempty" description:"Skip TLS verification"`
}

// SchemaRegistryConfig defines the optional Schema Registry connection.
type SchemaRegistryConfig struct {
	URL        string            `json:"url" description:"Schema Registry URL" validate:"omitempty,url"`
	Config     map[string]string `json:"config,omitempty" description:"Additional Schema Registry configuration, such as basic.auth.user.info; every value is stored encrypted and shown masked" sensitive:"true"`
	Enabled    bool              `json:"enabled" description:"Whether to use Schema Registry"`
	SkipVerify bool              `json:"skip_verify,omitempty" description:"Skip TLS certificate verification"`
}

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "kafka",
		MarmotVersion: ">=0.13.0",
		Name:          "Apache Kafka",
		Description:   "Discover Kafka topics from Kafka clusters",
		Icon:          "kafka",
		Category:      "streaming",
		Status:        "experimental",
		Features:      []string{"Assets"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(KafkaTopicFields{}, "Topic",
				"The metadata fields Kafka emits for a topic asset."),
		},
	}
}

var (
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

// Source is the Kafka discovery source. It is exported so alias plugins
// (Confluent Cloud, Redpanda) can reuse it verbatim.
type Source struct {
	config         *Config
	client         *kgo.Client
	admin          *kadm.Client
	schemaRegistry *sr.Client
}

// ApplyDefaults sets default values on the config. The default:"" struct
// tags are documentation only; runtime defaults must be set explicitly
// because Go zero-values collide with real-world false/0.
func (c *Config) ApplyDefaults(rawConfig pluginsdk.RawConfig) {
	// The include switches default to true only when their key is absent, so an explicit false is kept.
	if _, ok := rawConfig["include_partition_info"]; !ok {
		c.IncludePartitionInfo = true
	}
	if _, ok := rawConfig["include_topic_config"]; !ok {
		c.IncludeTopicConfig = true
	}

	if c.TLS == nil {
		c.TLS = &TLSConfig{
			Enabled: true,
		}
	} else if *c.TLS != (TLSConfig{}) && !namesTLSEnabled(rawConfig) {
		// Someone who gives a certificate wants TLS. An empty tls stays off, as the form of earlier versions wrote it for a pipeline without TLS.
		c.TLS.Enabled = true
	}

	if c.Tools.MaxPartitions == 0 {
		c.Tools.MaxPartitions = defaultMaxPartitions
	}
}

// namesTLSEnabled reports whether the config says itself if TLS is on, in any case of letters, as the config is read.
func namesTLSEnabled(rawConfig pluginsdk.RawConfig) bool {
	given, err := pluginsdk.UnmarshalConfig[struct {
		TLS map[string]any `json:"tls"`
	}](rawConfig)
	if err != nil {
		return true
	}
	for key := range given.TLS {
		if strings.EqualFold(key, "enabled") {
			return true
		}
	}
	return false
}

func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	s.config = config
	return rawConfig, nil
}

// loadConfig parses and checks a config with its defaults applied, without touching the Source, so tools and triggers can run beside a discovery.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}

	config.ApplyDefaults(rawConfig)

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}

	if config.Authentication != nil {
		authType := config.Authentication.Type
		if authType == "sasl_plaintext" || authType == "sasl_ssl" {
			if config.Authentication.Username == "" {
				return nil, fmt.Errorf("username is required for %s authentication", authType)
			}
			if config.Authentication.Password == "" {
				return nil, fmt.Errorf("password is required for %s authentication", authType)
			}
			if config.Authentication.Mechanism == "" {
				return nil, fmt.Errorf("mechanism is required for %s authentication", authType)
			}
		}
	}

	if err := config.Tools.validate(); err != nil {
		return nil, err
	}
	return config, nil
}

func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	if _, err := s.Validate(rawConfig); err != nil {
		return nil, fmt.Errorf("validating config: %w", err)
	}

	if err := s.initClient(ctx); err != nil {
		return nil, fmt.Errorf("initializing Kafka client: %w", err)
	}
	defer s.closeClient()

	if s.config.SchemaRegistry != nil && s.config.SchemaRegistry.Enabled {
		if err := s.initSchemaRegistry(); err != nil {
			log.Warn().Err(err).Msg("Failed to initialize Schema Registry client")
		}
	}

	topics, err := s.discoverTopics(ctx)
	if err != nil {
		return nil, fmt.Errorf("discovering topics: %w", err)
	}

	var assets []pluginsdk.Asset
	unread := 0
	var lastErr error
	for _, topic := range topics {
		asset, err := s.createTopicAsset(ctx, topic)
		if errors.Is(err, errNoTopic) {
			continue
		}
		if err != nil {
			log.Warn().Err(err).Str("topic", topic).Msg("Failed to read topic, cataloguing its name only")
			unread++
			lastErr = err
			asset = s.listedTopic(topic)
		}
		assets = append(assets, asset)
	}
	// With no topic read at all, their names would only replace what earlier runs found.
	if unread > 0 && unread == len(assets) {
		return nil, fmt.Errorf("no topic could be read: %w", lastErr)
	}

	return &pluginsdk.DiscoveryResult{
		Assets:       assets,
		ZoneBindings: s.zoneBindings(),
	}, nil
}

// topicMRN is the single place a Kafka topic MRN is built. The cluster is the zone, so the path is the topic name alone.
func (s *Source) topicMRN(topic string) string {
	return s.config.AssetMRN("Topic", "Kafka", topic)
}

// zoneBindings binds each bootstrap broker to the configured zone so lineage from other plugins that only know a broker address lands on this cluster.
func (s *Source) zoneBindings() []pluginsdk.ZoneBinding {
	var bindings []pluginsdk.ZoneBinding
	seen := make(map[string]bool)
	for _, broker := range strings.Split(s.config.BootstrapServers, ",") {
		host := normaliseBroker(broker)
		if host == "" || seen[host] {
			continue
		}
		seen[host] = true
		bindings = append(bindings, pluginsdk.ZoneBinding{Provider: "Kafka", Host: host, Zone: s.config.Zone})
	}
	return bindings
}

// normaliseBroker lowercases a broker address, drops any scheme and adds the default Kafka port when none is given.
func normaliseBroker(broker string) string {
	broker = strings.ToLower(strings.TrimSpace(broker))
	if i := strings.Index(broker, "://"); i >= 0 {
		broker = broker[i+3:]
	}
	if broker == "" {
		return ""
	}
	if _, _, err := net.SplitHostPort(broker); err != nil {
		return net.JoinHostPort(strings.Trim(broker, "[]"), "9092")
	}
	return broker
}

// listedTopic is a topic the source lists but whose details could not be read. It is sent by name, since what a run leaves out is taken for removed, and the next run that can read it fills in the rest.
func (s *Source) listedTopic(topic string) pluginsdk.Asset {
	mrnValue := s.topicMRN(topic)
	return pluginsdk.Asset{
		Name:      &topic,
		MRN:       &mrnValue,
		Type:      "Topic",
		Providers: []string{"Kafka"},
		Tags:      pluginsdk.InterpolateTags(s.config.Tags, nil),
	}
}
