// Package sqs discovers SQS queues from AWS accounts.
package sqs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "sqs",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "AWS SQS",
		Description:   "Discover SQS queues from AWS accounts",
		Icon:          "sqs",
		Category:      "messaging",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		SignIn:        []pluginsdk.SignInMethod{pluginsdk.AWSIdentitySignIn()},
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(SQSFields{}, "AWS SQS",
				"SQS-specific metadata fields"),
		},
	}
}

// Config for SQS plugin
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`
	*pluginsdk.AWSConfig `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	DiscoverDLQ bool `json:"discover_dlq,omitempty" group:"Discovery" description:"Discover Dead Letter Queue relationships"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Which queues tools may read, redrive and purge. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
credentials:
  region: "us-east-1"
  id: "<aws-secret-id>"
  secret: "<aws-secret-key>"
tags:
  - "sns"
`

type Source struct {
	config *Config
	client sqsAPI
	// newClient builds the SQS client; tests replace it with a fake.
	newClient func(ctx context.Context, config *Config) (sqsAPI, error)
}

var (
	_ pluginsdk.Source  = (*Source)(nil)
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

// loadConfig decodes a config for a tool call or a watch.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if config.AWSConfig == nil {
		config.AWSConfig = &pluginsdk.AWSConfig{}
	}
	if err := config.Tools.validate(); err != nil {
		return nil, err
	}
	return config, nil
}

// clientFor builds the SQS client for a config.
func (s *Source) clientFor(ctx context.Context, config *Config) (sqsAPI, error) {
	if s.newClient != nil {
		return s.newClient(ctx, config)
	}
	awsCfg, err := config.NewAWSConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("creating AWS config: %w", err)
	}
	return sqs.NewFromConfig(awsCfg), nil
}

func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}

	if config.AWSConfig == nil {
		config.AWSConfig = &pluginsdk.AWSConfig{}
	}
	if err := config.Tools.validate(); err != nil {
		return nil, err
	}
	if err := config.Federate(rawConfig); err != nil {
		return nil, err
	}

	s.config = config
	return rawConfig, nil
}

func (s *Source) Discover(ctx context.Context, pluginConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](pluginConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	s.config = config

	if s.newClient != nil {
		if s.client, err = s.newClient(ctx, config); err != nil {
			return nil, err
		}
	} else {
		awsConfig, err := pluginsdk.ExtractAWSConfig(pluginConfig)
		if err != nil {
			return nil, fmt.Errorf("extracting AWS config: %w", err)
		}

		awsCfg, err := awsConfig.NewAWSConfig(ctx)
		if err != nil {
			return nil, fmt.Errorf("creating AWS config: %w", err)
		}

		s.client = sqs.NewFromConfig(awsCfg)
	}

	queues, err := s.discoverQueues(ctx)
	if err != nil {
		return nil, fmt.Errorf("discovering queues: %w", err)
	}

	var assets []pluginsdk.Asset
	var lineages []pluginsdk.LineageEdge
	queueArns := make(map[string]string)
	unread := 0
	var lastErr error

	for _, queueURL := range queues {
		name := extractQueueName(queueURL)

		asset, arn, err := s.createQueueAsset(ctx, queueURL)
		var gone *types.QueueDoesNotExist
		if errors.As(err, &gone) {
			continue
		}
		if err != nil {
			log.Warn().Err(err).Str("queue", queueURL).Msg("Failed to read queue, cataloguing its name only")
			unread++
			lastErr = err
			assets = append(assets, s.listedQueue(name))
			continue
		}
		assets = append(assets, asset)
		queueArns[name] = arn
	}
	// With no queue read at all, their names would only replace what earlier runs found.
	if unread > 0 && unread == len(assets) {
		return nil, fmt.Errorf("no queue could be read: %w", lastErr)
	}

	if s.config.DiscoverDLQ {
		dlqLineages, err := s.discoverDLQLineage(ctx, queues, queueArns)
		if err != nil {
			log.Warn().Err(err).Msg("Failed to discover DLQ lineage")
		} else {
			lineages = append(lineages, dlqLineages...)
		}
	}

	return &pluginsdk.DiscoveryResult{
		Assets:  assets,
		Lineage: lineages,
	}, nil
}

func (s *Source) discoverQueues(ctx context.Context) ([]string, error) {
	var queues []string
	var nextToken *string

	for {
		output, err := s.client.ListQueues(ctx, &sqs.ListQueuesInput{
			NextToken: nextToken,
		})
		if err != nil {
			return nil, fmt.Errorf("listing queues: %w", err)
		}

		queues = append(queues, output.QueueUrls...)

		if output.NextToken == nil {
			break
		}
		nextToken = output.NextToken
	}

	return queues, nil
}

func (s *Source) createQueueAsset(ctx context.Context, queueURL string) (pluginsdk.Asset, string, error) {
	attrs, err := s.client.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{
		QueueUrl: &queueURL,
		AttributeNames: []types.QueueAttributeName{
			types.QueueAttributeNameAll,
		},
	})
	if err != nil {
		return pluginsdk.Asset{}, "", fmt.Errorf("getting queue attributes: %w", err)
	}

	metadata := make(map[string]interface{})
	if s.config.AWSConfig != nil && s.config.TagsToMetadata {
		tagsOutput, err := s.client.ListQueueTags(ctx, &sqs.ListQueueTagsInput{
			QueueUrl: &queueURL,
		})
		if err != nil {
			log.Warn().Err(err).Str("queue", queueURL).Msg("Failed to get queue tags")
		} else {
			tagMap := make(map[string]string)
			for key, value := range tagsOutput.Tags {
				tagMap[key] = value
			}
			metadata = pluginsdk.ProcessAWSTags(s.config.TagsToMetadata, s.config.IncludeTags, tagMap)
		}
	}

	metadata["queue_arn"] = attrs.Attributes[string(types.QueueAttributeNameQueueArn)]
	metadata["visibility_timeout"] = attrs.Attributes[string(types.QueueAttributeNameVisibilityTimeout)]
	metadata["message_retention_period"] = attrs.Attributes[string(types.QueueAttributeNameMessageRetentionPeriod)]
	metadata["maximum_message_size"] = attrs.Attributes[string(types.QueueAttributeNameMaximumMessageSize)]
	metadata["delay_seconds"] = attrs.Attributes[string(types.QueueAttributeNameDelaySeconds)]
	metadata["receive_message_wait_time_seconds"] = attrs.Attributes[string(types.QueueAttributeNameReceiveMessageWaitTimeSeconds)]

	if fifoQueue, ok := attrs.Attributes[string(types.QueueAttributeNameFifoQueue)]; ok {
		metadata["fifo_queue"] = fifoQueue
		if contentDeduplication, ok := attrs.Attributes[string(types.QueueAttributeNameContentBasedDeduplication)]; ok {
			metadata["content_based_deduplication"] = contentDeduplication
		}
		if deduplicationScope, ok := attrs.Attributes[string(types.QueueAttributeNameDeduplicationScope)]; ok {
			metadata["deduplication_scope"] = deduplicationScope
		}
		if throughputLimit, ok := attrs.Attributes[string(types.QueueAttributeNameFifoThroughputLimit)]; ok {
			metadata["fifo_throughput_limit"] = throughputLimit
		}
	}

	if redrivePolicy, ok := attrs.Attributes[string(types.QueueAttributeNameRedrivePolicy)]; ok {
		metadata["redrive_policy"] = redrivePolicy
	}

	name := extractQueueName(queueURL)
	mrnValue := s.config.AssetMRN("Queue", "SQS", name)

	processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

	return pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrnValue,
		Type:      "Queue",
		Providers: []string{"SQS"},
		Metadata:  metadata,
		Tags:      processedTags,
		Sources: []pluginsdk.AssetSource{{
			Name:       "SQS",
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}, attrs.Attributes[string(types.QueueAttributeNameQueueArn)], nil
}

func (s *Source) discoverDLQLineage(ctx context.Context, queues []string, queueArns map[string]string) ([]pluginsdk.LineageEdge, error) {
	var lineages []pluginsdk.LineageEdge

	for _, queueURL := range queues {
		attrs, err := s.client.GetQueueAttributes(ctx, &sqs.GetQueueAttributesInput{
			QueueUrl: &queueURL,
			AttributeNames: []types.QueueAttributeName{
				types.QueueAttributeNameRedrivePolicy,
			},
		})
		if err != nil {
			log.Warn().Err(err).Str("queue", queueURL).Msg("Failed to get queue redrive policy")
			continue
		}

		if redrivePolicy, ok := attrs.Attributes[string(types.QueueAttributeNameRedrivePolicy)]; ok {
			var policy struct {
				DeadLetterTargetArn string `json:"deadLetterTargetArn"`
			}
			if err := json.Unmarshal([]byte(redrivePolicy), &policy); err != nil {
				log.Warn().Err(err).Str("queue", queueURL).Msg("Failed to parse redrive policy")
				continue
			}

			sourceName := extractQueueName(queueURL)
			targetName := extractQueueNameFromArn(policy.DeadLetterTargetArn)

			if edge, ok := s.dlqEdge(sourceName, targetName, queueArns); ok {
				lineages = append(lineages, edge)
			}
		}
	}

	return lineages, nil
}

func extractQueueName(queueURL string) string {
	parts := strings.Split(queueURL, "/")
	return parts[len(parts)-1]
}

func extractQueueNameFromArn(arn string) string {
	parts := strings.Split(arn, ":")
	return parts[len(parts)-1]
}

// dlqEdge builds the DLQ lineage edge between a queue and its dead letter
// queue, and reports whether it should be emitted at all.
//
// Both ends have to be queues this run discovered. A redrive policy can
// name a DLQ in another account or region, which is normal for a
// centralised DLQ, and the server silently discards an edge whose
// endpoints have no asset behind them.
func (s *Source) dlqEdge(sourceName, targetName string, queueArns map[string]string) (pluginsdk.LineageEdge, bool) {
	_, haveSource := queueArns[sourceName]
	_, haveTarget := queueArns[targetName]

	if !haveSource || !haveTarget {
		log.Debug().Str("queue", sourceName).Str("dlq", targetName).
			Bool("source_discovered", haveSource).Bool("dlq_discovered", haveTarget).
			Msg("Skipping DLQ edge, both queues must be discovered in this run")
		return pluginsdk.LineageEdge{}, false
	}

	return pluginsdk.LineageEdge{
		Source: s.config.AssetMRN("Queue", "SQS", sourceName),
		Target: s.config.AssetMRN("Queue", "SQS", targetName),
		Type:   "DLQ",
	}, true
}

// listedQueue is a queue the source lists but whose details could not be read. It is sent by name, since what a run leaves out is taken for removed, and the next run that can read it fills in the rest.
func (s *Source) listedQueue(name string) pluginsdk.Asset {
	mrnValue := s.config.AssetMRN("Queue", "SQS", name)
	return pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrnValue,
		Type:      "Queue",
		Providers: []string{"SQS"},
		Tags:      pluginsdk.InterpolateTags(s.config.Tags, nil),
	}
}
