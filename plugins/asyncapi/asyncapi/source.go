// Package asyncapi discovers services, channels and message schemas
// from AsyncAPI v3 specifications.
package asyncapi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	asyncapi "github.com/charlie-haley/asyncapi-go"
	"github.com/charlie-haley/asyncapi-go/asyncapi3"
	"github.com/charlie-haley/asyncapi-go/bindings/amqp"
	"github.com/charlie-haley/asyncapi-go/bindings/anypointmq"
	"github.com/charlie-haley/asyncapi-go/bindings/googlepubsub"
	"github.com/charlie-haley/asyncapi-go/bindings/http"
	"github.com/charlie-haley/asyncapi-go/bindings/ibmmq"
	"github.com/charlie-haley/asyncapi-go/bindings/jms"
	"github.com/charlie-haley/asyncapi-go/bindings/kafka"
	"github.com/charlie-haley/asyncapi-go/bindings/mqtt"
	"github.com/charlie-haley/asyncapi-go/bindings/nats"
	"github.com/charlie-haley/asyncapi-go/bindings/pulsar"
	"github.com/charlie-haley/asyncapi-go/bindings/sns"
	"github.com/charlie-haley/asyncapi-go/bindings/solace"
	"github.com/charlie-haley/asyncapi-go/bindings/sqs"
	"github.com/charlie-haley/asyncapi-go/bindings/websockets"
	"github.com/charlie-haley/asyncapi-go/spec"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/filesource"
	"github.com/rs/zerolog/log"
	"sigs.k8s.io/yaml"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "asyncapi",
		MarmotVersion: ">=0.13.0",
		Federates:     true,
		Name:          "AsyncAPI",
		Description:   "Discover metadata from AsyncAPI v3 specifications including services, channels, and message schemas",
		Icon:          "asyncapi",
		Category:      "api",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(SharedFields{}, "Shared",
				"Common metadata fields across all AsyncAPI resources"),
			pluginsdk.AssetSchemaOf(ServiceFields{}, "Service",
				"AsyncAPI service-specific metadata"),
			pluginsdk.AssetSchemaOf(KafkaFields{}, "Kafka",
				"Kafka-specific metadata fields"),
			pluginsdk.AssetSchemaOf(SNSFields{}, "SNS",
				"SNS-specific metadata fields"),
			pluginsdk.AssetSchemaOf(SQSFields{}, "SQS",
				"SQS-specific metadata fields"),
			pluginsdk.AssetSchemaOf(AMQPFields{}, "AMQP",
				"AMQP-specific metadata fields"),
			pluginsdk.AssetSchemaOf(GooglePubSubFields{}, "Google Pub Sub",
				"Google Pub/Sub-specific metadata fields"),
		},
	}
}

// Config for AsyncAPI plugin
type Config struct {
	pluginsdk.BaseConfig         `json:",inline"`
	*filesource.FileSourceConfig `json:",inline"`

	SpecPath    string `json:"spec_path" validate:"required" description:"Path to AsyncAPI spec file or directory containing specs (local path, s3://bucket/prefix or git::url)"`
	Environment string `json:"environment,omitempty" group:"Advanced" description:"Environment name (e.g., production, staging)" default:"production"`

	DiscoverServices bool `json:"discover_services" group:"Discovery" description:"Create service assets from AsyncAPI info" default:"true"`
	DiscoverChannels bool `json:"discover_channels" group:"Discovery" description:"Create channel/topic assets from channels and bindings" default:"true"`
	DiscoverMessages bool `json:"discover_messages" group:"Discovery" description:"Attach message schemas to channel assets" default:"true"`
}

// Example configuration for the plugin
var _ = `
spec_path: "/app/asyncapi-specs"
environment: "production"
discover_services: true
discover_channels: true
discover_messages: true
tags:
  - "asyncapi"
  - "event-driven"
filter:
  include:
    - "orders.*"
    - "users.*"
`

type Source struct {
	config *Config
}

// parseConfig unmarshals the config and applies the defaults its tags document, since nothing reads those tags at runtime; Validate and Discover both go through it.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}

	if config.Environment == "" {
		config.Environment = "production"
	}
	// Bools documented as true default to true only when their key is absent, since Go's zero value cannot tell unset from false.
	if _, ok := rawConfig["discover_services"]; !ok {
		config.DiscoverServices = true
	}
	if _, ok := rawConfig["discover_channels"]; !ok {
		config.DiscoverChannels = true
	}
	if _, ok := rawConfig["discover_messages"]; !ok {
		config.DiscoverMessages = true
	}
	return config, nil
}

func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}

	if filesource.DetectSourceType(config.SpecPath) == "local" && (config.FileSourceConfig == nil || config.FileSourceConfig.SourceType == "" || config.FileSourceConfig.SourceType == "local") {
		if _, err := os.Stat(config.SpecPath); os.IsNotExist(err) {
			return nil, fmt.Errorf("spec path does not exist: %s", config.SpecPath)
		}
	}

	s.config = config
	return rawConfig, nil
}

func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	s.config = config

	localPath, cleanup, err := filesource.ResolveFilePath(ctx, config.FileSourceConfig, config.SpecPath)
	if err != nil {
		return nil, fmt.Errorf("resolving file path: %w", err)
	}
	defer cleanup()

	var assets []pluginsdk.Asset
	var lineages []pluginsdk.LineageEdge
	seenAssets := make(map[string]struct{})
	seenEdges := make(map[string]struct{})

	err = filepath.Walk(localPath, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}

		if !isAsyncAPIFile(path) {
			return nil
		}

		specDoc, err := asyncapi.ParseFile(path)
		if err != nil {
			log.Warn().Err(err).Str("path", path).Msg("Failed to parse AsyncAPI file")
			return nil
		}

		doc, ok := specDoc.(*asyncapi3.Document)
		if !ok {
			log.Debug().Str("path", path).Str("version", specDoc.GetVersion()).Msg("Skipping non-v3 AsyncAPI file")
			return nil
		}

		log.Info().
			Str("path", path).
			Str("title", doc.Info.Title).
			Str("version", doc.AsyncAPI).
			Int("channels", len(doc.Channels)).
			Int("operations", len(doc.Operations)).
			Msg("Processing AsyncAPI v3 specification")

		var serviceMRN string
		if config.DiscoverServices {
			serviceAsset := s.createServiceAsset(doc)
			serviceMRN = *serviceAsset.MRN
			s.addUniqueAsset(&assets, serviceAsset, seenAssets)
		}

		if config.DiscoverChannels {
			for channelName, channel := range doc.Channels {
				if channel == nil {
					continue
				}

				channelAssets := s.createChannelAssets(doc, channelName, channel)
				for _, channelAsset := range channelAssets {
					s.addUniqueAsset(&assets, channelAsset, seenAssets)
				}
			}
		}

		// Create lineage edges based on operations
		// The ref resolver replaces $ref with resolved content, but the Reference struct
		// only has a Ref field, so we need to work around this by re-reading the raw spec
		// to extract the original channel references from operations.
		if serviceMRN != "" {
			opChannelMap := s.extractOperationChannelMappings(path)
			for opName, op := range doc.Operations {
				if op == nil {
					continue
				}

				// Get the channel name from our extracted mappings
				channelName, ok := opChannelMap[opName]
				if !ok {
					log.Debug().Str("operation", opName).Msg("Could not find channel mapping for operation")
					continue
				}

				channel := doc.Channels[channelName]
				if channel == nil {
					log.Debug().Str("operation", opName).Str("channel", channelName).Msg("Channel not found in document")
					continue
				}

				edgeType := s.determineEdgeType(op.Action)
				channelAssetMRNs := s.getChannelAssetMRNs(doc, channelName, channel)

				for _, targetMRN := range channelAssetMRNs {
					if edgeType == "PRODUCES" {
						s.createLineageEdge(serviceMRN, targetMRN, edgeType, seenAssets, seenEdges, &lineages)
					} else {
						s.createLineageEdge(targetMRN, serviceMRN, edgeType, seenAssets, seenEdges, &lineages)
					}
				}

				log.Debug().
					Str("operation", opName).
					Str("channel", channelName).
					Str("action", string(op.Action)).
					Str("edgeType", edgeType).
					Int("targetMRNs", len(channelAssetMRNs)).
					Msg("Created lineage edges for operation")
			}
		}

		return nil
	})

	if err != nil {
		return nil, fmt.Errorf("walking spec path: %w", err)
	}

	log.Info().
		Int("assets", len(assets)).
		Int("lineages", len(lineages)).
		Msg("AsyncAPI discovery completed")

	return &pluginsdk.DiscoveryResult{
		Assets:  assets,
		Lineage: lineages,
	}, nil
}

func (s *Source) createServiceAsset(doc *asyncapi3.Document) pluginsdk.Asset {
	serviceName := doc.Info.Title
	description := doc.Info.Description
	if description == "" {
		description = fmt.Sprintf("AsyncAPI service: %s", serviceName)
	}

	mrnValue := s.config.AssetMRN("Service", "AsyncAPI", serviceName)

	metadata := map[string]interface{}{
		"asyncapi_version": doc.AsyncAPI,
		"service_name":     serviceName,
		"service_version":  doc.Info.Version,
		"environment":      s.config.Environment,
	}

	if doc.Info.Description != "" {
		metadata["description"] = doc.Info.Description
	}

	if doc.Info.Contact != nil {
		if doc.Info.Contact.Name != "" {
			metadata["contact_name"] = doc.Info.Contact.Name
		}
		if doc.Info.Contact.Email != "" {
			metadata["contact_email"] = doc.Info.Contact.Email
		}
		if doc.Info.Contact.URL != "" {
			metadata["contact_url"] = doc.Info.Contact.URL
		}
	}

	if doc.Info.License != nil {
		metadata["license"] = doc.Info.License.Name
		if doc.Info.License.URL != "" {
			metadata["license_url"] = doc.Info.License.URL
		}
	}

	if len(doc.Servers) > 0 {
		serverNames := make([]string, 0, len(doc.Servers))
		protocols := make(map[string]struct{})
		for name, server := range doc.Servers {
			serverNames = append(serverNames, name)
			if server.Protocol != "" {
				protocols[server.Protocol] = struct{}{}
			}
		}
		metadata["servers"] = serverNames

		protocolList := make([]string, 0, len(protocols))
		for p := range protocols {
			protocolList = append(protocolList, p)
		}
		if len(protocolList) > 0 {
			metadata["protocols"] = protocolList
		}
	}

	metadata["channel_count"] = len(doc.Channels)
	metadata["operation_count"] = len(doc.Operations)

	processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

	return pluginsdk.Asset{
		Name:        &serviceName,
		MRN:         &mrnValue,
		Type:        "Service",
		Providers:   []string{"AsyncAPI"},
		Description: &description,
		Metadata:    s.cleanMetadata(metadata),
		Tags:        processedTags,
		Sources: []pluginsdk.AssetSource{{
			Name:       "AsyncAPI",
			LastSyncAt: time.Now(),
			Properties: map[string]interface{}{
				"spec_version": doc.AsyncAPI,
			},
			Priority: 1,
		}},
	}
}

func (s *Source) createChannelAssets(doc *asyncapi3.Document, channelName string, channel *asyncapi3.Channel) []pluginsdk.Asset {
	var assets []pluginsdk.Asset

	if len(channel.Bindings) == 0 {
		asset := s.createGenericChannelAsset(doc, channelName, channel)
		assets = append(assets, asset)
		return assets
	}

	if channel.HasBinding("kafka") {
		binding, err := asyncapi.ParseBindings[kafka.ChannelBinding](channel.Bindings, "kafka")
		if err == nil {
			asset := s.createKafkaTopic(doc, channelName, channel, binding)
			if s.config.DiscoverMessages {
				s.attachMessageSchemas(doc, channel, &asset)
			}
			assets = append(assets, asset)
		}
	}

	if channel.HasBinding("amqp") {
		binding, err := asyncapi.ParseBindings[amqp.ChannelBinding](channel.Bindings, "amqp")
		if err == nil {
			amqpAssets := s.createAMQPAssets(doc, channelName, channel, binding)
			for i := range amqpAssets {
				if s.config.DiscoverMessages {
					s.attachMessageSchemas(doc, channel, &amqpAssets[i])
				}
			}
			assets = append(assets, amqpAssets...)
		}
	}

	if channel.HasBinding("sns") {
		binding, err := asyncapi.ParseBindings[sns.ChannelBinding](channel.Bindings, "sns")
		if err == nil {
			asset := s.createSNSTopic(doc, channelName, channel, binding)
			if s.config.DiscoverMessages {
				s.attachMessageSchemas(doc, channel, &asset)
			}
			assets = append(assets, asset)
		}
	}

	if channel.HasBinding("sqs") {
		binding, err := asyncapi.ParseBindings[sqs.ChannelBinding](channel.Bindings, "sqs")
		if err == nil {
			asset := s.createSQSQueue(doc, channelName, channel, binding)
			if s.config.DiscoverMessages {
				s.attachMessageSchemas(doc, channel, &asset)
			}
			assets = append(assets, asset)
		}
	}

	if channel.HasBinding("googlepubsub") {
		binding, err := asyncapi.ParseBindings[googlepubsub.ChannelBinding](channel.Bindings, "googlepubsub")
		if err == nil {
			asset := s.createGooglePubSubTopic(doc, channelName, channel, binding)
			if s.config.DiscoverMessages {
				s.attachMessageSchemas(doc, channel, &asset)
			}
			assets = append(assets, asset)
		}
	}

	if channel.HasBinding("mqtt") {
		binding, err := asyncapi.ParseBindings[mqtt.ChannelBinding](channel.Bindings, "mqtt")
		if err == nil {
			asset := s.createMQTTTopic(doc, channelName, channel, binding)
			if s.config.DiscoverMessages {
				s.attachMessageSchemas(doc, channel, &asset)
			}
			assets = append(assets, asset)
		}
	}

	if channel.HasBinding("nats") {
		binding, _ := asyncapi.ParseBindings[nats.OperationBinding](channel.Bindings, "nats")
		asset := s.createNATSSubject(doc, channelName, channel, binding)
		if s.config.DiscoverMessages {
			s.attachMessageSchemas(doc, channel, &asset)
		}
		assets = append(assets, asset)
	}

	if channel.HasBinding("pulsar") {
		binding, err := asyncapi.ParseBindings[pulsar.ChannelBinding](channel.Bindings, "pulsar")
		if err == nil {
			asset := s.createPulsarTopic(doc, channelName, channel, binding)
			if s.config.DiscoverMessages {
				s.attachMessageSchemas(doc, channel, &asset)
			}
			assets = append(assets, asset)
		}
	}

	if channel.HasBinding("solace") {
		binding, _ := asyncapi.ParseBindings[solace.OperationBinding](channel.Bindings, "solace")
		solaceAssets := s.createSolaceAssets(doc, channelName, channel, binding)
		for i := range solaceAssets {
			if s.config.DiscoverMessages {
				s.attachMessageSchemas(doc, channel, &solaceAssets[i])
			}
		}
		assets = append(assets, solaceAssets...)
	}

	if channel.HasBinding("ibmmq") {
		binding, err := asyncapi.ParseBindings[ibmmq.ChannelBinding](channel.Bindings, "ibmmq")
		if err == nil {
			ibmmqAssets := s.createIBMMQAssets(doc, channelName, channel, binding)
			for i := range ibmmqAssets {
				if s.config.DiscoverMessages {
					s.attachMessageSchemas(doc, channel, &ibmmqAssets[i])
				}
			}
			assets = append(assets, ibmmqAssets...)
		}
	}

	if channel.HasBinding("jms") {
		binding, err := asyncapi.ParseBindings[jms.ChannelBinding](channel.Bindings, "jms")
		if err == nil {
			asset := s.createJMSDestination(doc, channelName, channel, binding)
			if s.config.DiscoverMessages {
				s.attachMessageSchemas(doc, channel, &asset)
			}
			assets = append(assets, asset)
		}
	}

	if channel.HasBinding("ws") {
		binding, err := asyncapi.ParseBindings[websockets.ChannelBinding](channel.Bindings, "ws")
		if err == nil {
			asset := s.createWebSocketChannel(doc, channelName, channel, binding)
			if s.config.DiscoverMessages {
				s.attachMessageSchemas(doc, channel, &asset)
			}
			assets = append(assets, asset)
		}
	}

	if channel.HasBinding("anypointmq") {
		binding, err := asyncapi.ParseBindings[anypointmq.ChannelBinding](channel.Bindings, "anypointmq")
		if err == nil {
			asset := s.createAnypointMQDestination(doc, channelName, channel, binding)
			if s.config.DiscoverMessages {
				s.attachMessageSchemas(doc, channel, &asset)
			}
			assets = append(assets, asset)
		}
	}

	if channel.HasBinding("http") {
		binding, _ := asyncapi.ParseBindings[http.OperationBinding](channel.Bindings, "http")
		asset := s.createHTTPEndpoint(doc, channelName, channel, binding)
		if s.config.DiscoverMessages {
			s.attachMessageSchemas(doc, channel, &asset)
		}
		assets = append(assets, asset)
	}

	return assets
}

func (s *Source) createGenericChannelAsset(doc *asyncapi3.Document, channelName string, channel *asyncapi3.Channel) pluginsdk.Asset {
	name := channelName
	if channel.Address != "" {
		name = channel.Address
	}

	description := channel.Description
	if description == "" {
		description = fmt.Sprintf("Channel: %s", channelName)
	}

	mrnValue := s.channelMRN(doc, name)

	metadata := map[string]interface{}{
		"asyncapi_version": doc.AsyncAPI,
		"service_name":     doc.Info.Title,
		"service_version":  doc.Info.Version,
		"channel_name":     channelName,
		"environment":      s.config.Environment,
	}

	if channel.Address != "" {
		metadata["address"] = channel.Address
	}

	if channel.Title != "" {
		metadata["title"] = channel.Title
	}

	processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

	a := pluginsdk.Asset{
		Name:        &name,
		MRN:         &mrnValue,
		Type:        "Channel",
		Providers:   []string{"AsyncAPI"},
		Description: &description,
		Metadata:    s.cleanMetadata(metadata),
		Tags:        processedTags,
		Sources: []pluginsdk.AssetSource{{
			Name:       "AsyncAPI",
			LastSyncAt: time.Now(),
			Properties: map[string]interface{}{
				"spec_version": doc.AsyncAPI,
				"channel":      channelName,
			},
			Priority: 1,
		}},
	}

	if s.config.DiscoverMessages {
		s.attachMessageSchemas(doc, channel, &a)
	}

	return a
}

func (s *Source) attachMessageSchemas(doc *asyncapi3.Document, channel *asyncapi3.Channel, a *pluginsdk.Asset) {
	if len(channel.Messages) == 0 {
		return
	}

	schemas := make(map[string]string)

	for msgName, msg := range channel.Messages {
		if msg == nil {
			continue
		}

		if msg.Payload != nil {
			schemaKey := fmt.Sprintf("%s_payload", msgName)
			if data, err := json.Marshal(msg.Payload); err == nil {
				schemas[schemaKey] = string(data)
			}
		}

		if msg.Headers != nil {
			schemaKey := fmt.Sprintf("%s_headers", msgName)
			if data, err := json.Marshal(msg.Headers); err == nil {
				schemas[schemaKey] = string(data)
			}
		}
	}

	if len(schemas) > 0 {
		if a.Schema == nil {
			a.Schema = make(map[string]string)
		}
		for k, v := range schemas {
			a.Schema[k] = v
		}
	}
}

func (s *Source) getChannelAssetMRNs(doc *asyncapi3.Document, channelName string, channel *asyncapi3.Channel) []string {
	var mrns []string

	if len(channel.Bindings) == 0 {
		name := channelName
		if channel.Address != "" {
			name = channel.Address
		}
		mrns = append(mrns, s.channelMRN(doc, name))
		return mrns
	}

	if channel.HasBinding("kafka") {
		binding, _ := asyncapi.ParseBindings[kafka.ChannelBinding](channel.Bindings, "kafka")
		name := channelName
		if binding != nil && binding.Topic != "" {
			name = binding.Topic
		}
		mrns = append(mrns, s.brokerMRN(doc, channel, "Topic", "Kafka", name))
	}

	if channel.HasBinding("amqp") {
		binding, _ := asyncapi.ParseBindings[amqp.ChannelBinding](channel.Bindings, "amqp")
		if binding != nil {
			if binding.Exchange != nil && binding.Exchange.Name != "" {
				mrns = append(mrns, s.brokerMRN(doc, channel, "Exchange", "AMQP", binding.Exchange.Name))
			}
			if binding.Queue != nil && binding.Queue.Name != "" {
				mrns = append(mrns, s.brokerMRN(doc, channel, "Queue", "AMQP", binding.Queue.Name))
			}
		}
	}

	if channel.HasBinding("sns") {
		binding, _ := asyncapi.ParseBindings[sns.ChannelBinding](channel.Bindings, "sns")
		name := channelName
		if binding != nil && binding.Name != "" {
			name = binding.Name
		}
		mrns = append(mrns, s.brokerMRN(doc, channel, "Topic", "SNS", name))
	}

	if channel.HasBinding("sqs") {
		binding, _ := asyncapi.ParseBindings[sqs.ChannelBinding](channel.Bindings, "sqs")
		name := channelName
		if binding != nil && binding.Queue != nil && binding.Queue.Name != "" {
			name = binding.Queue.Name
		}
		mrns = append(mrns, s.brokerMRN(doc, channel, "Queue", "SQS", name))
	}

	if channel.HasBinding("googlepubsub") {
		binding, _ := asyncapi.ParseBindings[googlepubsub.ChannelBinding](channel.Bindings, "googlepubsub")
		name := channelName
		if binding != nil && binding.Topic != "" {
			name = binding.Topic
		}
		mrns = append(mrns, s.brokerMRN(doc, channel, "Topic", "GooglePubSub", name))
	}

	if channel.HasBinding("mqtt") {
		name := channelName
		if channel.Address != "" {
			name = channel.Address
		}
		mrns = append(mrns, s.brokerMRN(doc, channel, "Topic", "MQTT", name))
	}

	if channel.HasBinding("nats") {
		name := channelName
		if channel.Address != "" {
			name = channel.Address
		}
		mrns = append(mrns, s.brokerMRN(doc, channel, "Subject", "NATS", name))
	}

	if channel.HasBinding("pulsar") {
		name := channelName
		if channel.Address != "" {
			name = channel.Address
		}
		mrns = append(mrns, s.brokerMRN(doc, channel, "Topic", "Pulsar", name))
	}

	if channel.HasBinding("solace") {
		binding, _ := asyncapi.ParseBindings[solace.OperationBinding](channel.Bindings, "solace")
		before := len(mrns)
		if binding != nil {
			for _, dest := range binding.Destinations {
				if dest.Queue != nil && dest.Queue.Name != "" {
					mrns = append(mrns, s.brokerMRN(doc, channel, "Queue", "Solace", dest.Queue.Name))
				}
				// Topic destinations use channel address as identifier
				if dest.DestinationType == "topic" && dest.Topic != nil {
					name := channelName
					if channel.Address != "" {
						name = channel.Address
					}
					mrns = append(mrns, s.brokerMRN(doc, channel, "Topic", "Solace", name))
				}
			}
		}
		// createSolaceAssets falls back to a generic topic whenever the loop
		// above produced no asset, which is not the same as having no
		// destinations: a destination can match neither branch. The condition
		// here has to be that same "produced nothing" test, or the generic
		// asset gets created with no edge pointing at it.
		if len(mrns) == before {
			name := channelName
			if channel.Address != "" {
				name = channel.Address
			}
			mrns = append(mrns, s.brokerMRN(doc, channel, "Topic", "Solace", name))
		}
	}

	if channel.HasBinding("ibmmq") {
		binding, _ := asyncapi.ParseBindings[ibmmq.ChannelBinding](channel.Bindings, "ibmmq")
		if binding != nil {
			before := len(mrns)
			if binding.Queue != nil && binding.Queue.ObjectName != "" {
				mrns = append(mrns, s.brokerMRN(doc, channel, "Queue", "IBMMQ", binding.Queue.ObjectName))
			}
			if binding.Topic != nil && (binding.Topic.String != "" || binding.Topic.ObjectName != "") {
				name := binding.Topic.String
				if name == "" {
					name = binding.Topic.ObjectName
				}
				mrns = append(mrns, s.brokerMRN(doc, channel, "Topic", "IBMMQ", name))
			}
			// createIBMMQAssets falls back on "produced nothing", not on
			// "both bindings absent": a Queue with an empty ObjectName also
			// reaches the fallback. Mirror the same test.
			if len(mrns) == before {
				name := channelName
				if channel.Address != "" {
					name = channel.Address
				}
				if binding.DestinationType == "topic" {
					mrns = append(mrns, s.brokerMRN(doc, channel, "Topic", "IBMMQ", name))
				} else {
					mrns = append(mrns, s.brokerMRN(doc, channel, "Queue", "IBMMQ", name))
				}
			}
		}
	}

	if channel.HasBinding("jms") {
		binding, _ := asyncapi.ParseBindings[jms.ChannelBinding](channel.Bindings, "jms")
		name := channelName
		if binding != nil && binding.Destination != "" {
			name = binding.Destination
		} else if channel.Address != "" {
			name = channel.Address
		}
		assetType := "Queue"
		if binding != nil && binding.DestinationType == "topic" {
			assetType = "Topic"
		}
		mrns = append(mrns, s.brokerMRN(doc, channel, assetType, "JMS", name))
	}

	if channel.HasBinding("ws") {
		name := channelName
		if channel.Address != "" {
			name = channel.Address
		}
		mrns = append(mrns, s.brokerMRN(doc, channel, "Channel", "WebSocket", name))
	}

	if channel.HasBinding("anypointmq") {
		binding, _ := asyncapi.ParseBindings[anypointmq.ChannelBinding](channel.Bindings, "anypointmq")
		name := channelName
		if binding != nil && binding.Destination != "" {
			name = binding.Destination
		} else if channel.Address != "" {
			name = channel.Address
		}
		assetType := "Queue"
		if binding != nil {
			if binding.DestinationType == "exchange" {
				assetType = "Exchange"
			} else if binding.DestinationType == "fifo-queue" {
				assetType = "FIFOQueue"
			}
		}
		mrns = append(mrns, s.brokerMRN(doc, channel, assetType, "AnypointMQ", name))
	}

	if channel.HasBinding("http") {
		name := channelName
		if channel.Address != "" {
			name = channel.Address
		}
		mrns = append(mrns, s.brokerMRN(doc, channel, "Endpoint", "HTTP", name))
	}

	return mrns
}

// extractOperationChannelMappings reads the raw spec file to extract the original
// $ref mappings from operations to channels. This is necessary because the ref resolver
// replaces $ref objects with resolved content, but the Reference struct only has a Ref
// field, so the channel data gets lost during JSON unmarshaling.
func (s *Source) extractOperationChannelMappings(specPath string) map[string]string {
	result := make(map[string]string)

	data, err := os.ReadFile(specPath)
	if err != nil {
		log.Debug().Err(err).Str("path", specPath).Msg("Failed to read spec file for channel mappings")
		return result
	}

	// Parse as generic map to access raw structure
	var rawDoc map[string]interface{}
	if err := json.Unmarshal(data, &rawDoc); err != nil {
		// Try YAML
		yamlData, err := yaml.YAMLToJSON(data)
		if err != nil {
			log.Debug().Err(err).Str("path", specPath).Msg("Failed to parse spec file")
			return result
		}
		if err := json.Unmarshal(yamlData, &rawDoc); err != nil {
			log.Debug().Err(err).Str("path", specPath).Msg("Failed to parse converted YAML")
			return result
		}
	}

	operations, ok := rawDoc["operations"].(map[string]interface{})
	if !ok {
		return result
	}

	for opName, opData := range operations {
		opMap, ok := opData.(map[string]interface{})
		if !ok {
			continue
		}

		channelData, ok := opMap["channel"].(map[string]interface{})
		if !ok {
			continue
		}

		ref, ok := channelData["$ref"].(string)
		if !ok {
			continue
		}

		// Extract channel name from ref like "#/channels/userCreated"
		channelName := extractChannelNameFromRef(ref)
		if channelName != "" {
			result[opName] = channelName
		}
	}

	return result
}

// extractChannelNameFromRef extracts the channel name from a $ref string
func extractChannelNameFromRef(ref string) string {
	const prefix = "#/channels/"
	if !strings.HasPrefix(ref, prefix) {
		return ""
	}
	return ref[len(prefix):]
}

func (s *Source) determineEdgeType(action spec.Action) string {
	switch action {
	case spec.Send:
		return "PRODUCES"
	case spec.Receive:
		return "CONSUMES"
	default:
		return "USES"
	}
}

func (s *Source) addUniqueAsset(assets *[]pluginsdk.Asset, newAsset pluginsdk.Asset, seenAssets map[string]struct{}) {
	if newAsset.MRN == nil {
		log.Warn().Interface("asset", newAsset).Msg("Asset has no MRN, skipping")
		return
	}

	if _, exists := seenAssets[*newAsset.MRN]; !exists {
		*assets = append(*assets, newAsset)
		seenAssets[*newAsset.MRN] = struct{}{}
		log.Debug().
			Str("mrn", *newAsset.MRN).
			Str("type", newAsset.Type).
			Msg("Added new asset")
	}
}

func (s *Source) createLineageEdge(sourceMRN, targetMRN, edgeType string,
	seenAssets, seenEdges map[string]struct{}, lineageEdges *[]pluginsdk.LineageEdge) {

	if _, sourceExists := seenAssets[sourceMRN]; !sourceExists {
		return
	}
	if _, targetExists := seenAssets[targetMRN]; !targetExists {
		return
	}

	edgeKey := fmt.Sprintf("%s->%s", sourceMRN, targetMRN)
	if _, exists := seenEdges[edgeKey]; !exists {
		*lineageEdges = append(*lineageEdges, pluginsdk.LineageEdge{
			Source: sourceMRN,
			Target: targetMRN,
			Type:   edgeType,
		})
		seenEdges[edgeKey] = struct{}{}
		log.Debug().
			Str("source", sourceMRN).
			Str("target", targetMRN).
			Str("type", edgeType).
			Msg("Added new lineage edge")
	}
}

func (s *Source) cleanMetadata(metadata map[string]interface{}) map[string]interface{} {
	cleaned := make(map[string]interface{})
	for k, v := range metadata {
		if v == nil {
			continue
		}
		if str, ok := v.(string); ok && str == "" {
			continue
		}
		if slice, ok := v.([]interface{}); ok && len(slice) == 0 {
			continue
		}
		if m, ok := v.(map[string]interface{}); ok && len(m) == 0 {
			continue
		}
		cleaned[k] = v
	}
	return cleaned
}

func isAsyncAPIFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".yaml" || ext == ".yml" || ext == ".json"
}
