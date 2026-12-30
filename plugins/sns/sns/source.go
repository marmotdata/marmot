// Package sns discovers SNS topics from AWS accounts.
package sns

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sns/types"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "sns",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "AWS SNS",
		Description:   "Discover SNS topics from AWS accounts, with lineage to the SQS queues and Lambda functions subscribed to them",
		Icon:          "sns",
		Category:      "messaging",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		SignIn:        []pluginsdk.SignInMethod{pluginsdk.AWSIdentitySignIn()},
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(SNSFields{}, "AWS SNS",
				"SNS-specific metadata fields"),
		},
	}
}

// Config for SNS plugin
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`
	*pluginsdk.AWSConfig `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	DiscoverSubscriptions bool `json:"discover_subscriptions,omitempty" group:"Discovery" description:"Draw lineage from each topic to the SQS queues and Lambda functions subscribed to it" default:"true"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Which topics tools may read. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
credentials:
  region: "us-east-1"
  profile: "production"
  role: "<role>"
tags:
  - "aws"
`

type Source struct {
	config *Config
	client snsAPI
	// newClient builds the SNS client; tests replace it with a fake.
	newClient func(ctx context.Context, config *Config) (snsAPI, error)
}

var (
	_ pluginsdk.Source  = (*Source)(nil)
	_ pluginsdk.Toolset = (*Source)(nil)
)

// loadConfig decodes a config and sets every default, checking the raw config for the bools that default to true.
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
	if _, set := rawConfig["discover_subscriptions"]; !set {
		config.DiscoverSubscriptions = true
	}
	if err := config.Tools.validate(); err != nil {
		return nil, err
	}
	return config, nil
}

// clientFor builds the SNS client for a config.
func (s *Source) clientFor(ctx context.Context, config *Config) (snsAPI, error) {
	if s.newClient != nil {
		return s.newClient(ctx, config)
	}
	awsCfg, err := config.NewAWSConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("creating AWS config: %w", err)
	}
	return sns.NewFromConfig(awsCfg), nil
}

func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if err := config.Federate(rawConfig); err != nil {
		return nil, err
	}

	s.config = config
	return rawConfig, nil
}

func (s *Source) Discover(ctx context.Context, pluginConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(pluginConfig)
	if err != nil {
		return nil, err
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

		s.client = sns.NewFromConfig(awsCfg)
	}

	topics, err := s.discoverTopics(ctx)
	if err != nil {
		return nil, fmt.Errorf("discovering topics: %w", err)
	}

	var assets []pluginsdk.Asset
	var lineage []pluginsdk.LineageEdge
	unread := 0
	var lastErr error
	for _, topic := range topics {
		asset, err := s.createTopicAsset(ctx, topic)
		var gone *types.NotFoundException
		if errors.As(err, &gone) {
			continue
		}
		if err != nil {
			log.Warn().Err(err).Str("topic", *topic.TopicArn).Msg("Failed to read topic, cataloguing its name only")
			unread++
			lastErr = err
			asset = s.listedTopic(extractTopicName(*topic.TopicArn))
		}
		assets = append(assets, asset)

		if config.DiscoverSubscriptions {
			// A run that sends a topic without its edges removes them, so a subscription list that cannot be read fails the run.
			edges, err := s.subscriptionLineage(ctx, aws.ToString(topic.TopicArn), *asset.MRN)
			if err != nil {
				return nil, err
			}
			lineage = append(lineage, edges...)
		}
	}
	// With no topic read at all, their names would only replace what earlier runs found.
	if unread > 0 && unread == len(assets) {
		return nil, fmt.Errorf("no topic could be read: %w", lastErr)
	}

	return &pluginsdk.DiscoveryResult{
		Assets:  assets,
		Lineage: lineage,
	}, nil
}

// subscriptionLineage draws a FEEDS edge from a topic to each SQS queue and Lambda function subscribed to it.
func (s *Source) subscriptionLineage(ctx context.Context, topicArn, topicMRN string) ([]pluginsdk.LineageEdge, error) {
	subs, err := listSubscriptions(ctx, s.client, topicArn, 0)
	if err != nil {
		return nil, err
	}
	var edges []pluginsdk.LineageEdge
	seen := map[string]bool{}
	for _, sub := range subs {
		target, ok := endpointMRN(s.config.Zone, topicArn, aws.ToString(sub.Protocol), aws.ToString(sub.Endpoint))
		if !ok || seen[target] {
			continue
		}
		seen[target] = true
		edges = append(edges, pluginsdk.LineageEdge{Source: topicMRN, Target: target, Type: "FEEDS"})
	}
	return edges, nil
}

// listSubscriptions reads a topic's subscriptions, stopping once it holds more than limit when limit is above zero.
func listSubscriptions(ctx context.Context, c snsAPI, topicArn string, limit int) ([]types.Subscription, error) {
	var subs []types.Subscription
	paginator := sns.NewListSubscriptionsByTopicPaginator(c, &sns.ListSubscriptionsByTopicInput{TopicArn: aws.String(topicArn)})
	for paginator.HasMorePages() {
		out, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing the subscriptions of topic %s: %w", topicArn, err)
		}
		subs = append(subs, out.Subscriptions...)
		if limit > 0 && len(subs) > limit {
			break
		}
	}
	return subs, nil
}

func (s *Source) discoverTopics(ctx context.Context) ([]types.Topic, error) {
	var topics []types.Topic
	paginator := sns.NewListTopicsPaginator(s.client, &sns.ListTopicsInput{})

	for paginator.HasMorePages() {
		output, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing topics: %w", err)
		}
		topics = append(topics, output.Topics...)
	}

	return topics, nil
}

func (s *Source) createTopicAsset(ctx context.Context, topic types.Topic) (pluginsdk.Asset, error) {
	metadata := make(map[string]interface{})

	attrs, err := s.client.GetTopicAttributes(ctx, &sns.GetTopicAttributesInput{
		TopicArn: topic.TopicArn,
	})
	if err != nil {
		return pluginsdk.Asset{}, fmt.Errorf("getting topic attributes: %w", err)
	}

	if s.config.AWSConfig != nil && s.config.TagsToMetadata {
		tagsOutput, err := s.client.ListTagsForResource(ctx, &sns.ListTagsForResourceInput{
			ResourceArn: topic.TopicArn,
		})
		if err != nil {
			log.Warn().Err(err).Str("topic", *topic.TopicArn).Msg("Failed to get topic tags")
		} else {
			tagMap := make(map[string]string)
			for _, tag := range tagsOutput.Tags {
				tagMap[*tag.Key] = *tag.Value
			}
			metadata = pluginsdk.ProcessAWSTags(s.config.TagsToMetadata, s.config.IncludeTags, tagMap)
		}
	}

	metadata["topic_arn"] = attrs.Attributes["TopicArn"]
	metadata["owner"] = attrs.Attributes["Owner"]
	metadata["policy"] = attrs.Attributes["Policy"]

	if displayName, ok := attrs.Attributes["DisplayName"]; ok {
		metadata["display_name"] = displayName
	}
	if subscriptionsPending, ok := attrs.Attributes["SubscriptionsPending"]; ok {
		metadata["subscriptions_pending"] = subscriptionsPending
	}
	if subscriptionsConfirmed, ok := attrs.Attributes["SubscriptionsConfirmed"]; ok {
		metadata["subscriptions_confirmed"] = subscriptionsConfirmed
	}

	name := extractTopicName(*topic.TopicArn)
	mrnValue := s.config.AssetMRN("Topic", "SNS", name)

	processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

	return pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrnValue,
		Type:      "Topic",
		Providers: []string{"SNS"},
		Metadata:  metadata,
		Tags:      processedTags,
		Sources: []pluginsdk.AssetSource{{
			Name:       "SNS",
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}, nil
}

func extractTopicName(arn string) string {
	parts := strings.Split(arn, ":")
	return parts[len(parts)-1]
}

// listedTopic is a topic the source lists but whose details could not be read. It is sent by name, since what a run leaves out is taken for removed, and the next run that can read it fills in the rest.
func (s *Source) listedTopic(name string) pluginsdk.Asset {
	mrnValue := s.config.AssetMRN("Topic", "SNS", name)
	return pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrnValue,
		Type:      "Topic",
		Providers: []string{"SNS"},
		Tags:      pluginsdk.InterpolateTags(s.config.Tags, nil),
	}
}
