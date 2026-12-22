// Package lambda discovers Lambda functions from AWS accounts.
package lambda

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/lambda"
	"github.com/aws/aws-sdk-go-v2/service/lambda/types"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "lambda",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "AWS Lambda",
		Description:   "Discover Lambda functions from AWS accounts, with lineage from their event sources and to their destinations and dead letter queues",
		Icon:          "lambda",
		Category:      "compute",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		SignIn:        []pluginsdk.SignInMethod{pluginsdk.AWSIdentitySignIn()},
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(LambdaFields{}, "AWS Lambda",
				"Lambda-specific metadata fields"),
		},
	}
}

// Config for Lambda plugin
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`
	*pluginsdk.AWSConfig `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	DiscoverLineage bool `json:"discover_lineage,omitempty" group:"Discovery" description:"Draw lineage from each function's event sources (SQS, Kinesis, DynamoDB streams, Kafka) and to its dead letter queue and destinations" default:"true"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Which functions tools may read and change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner." hidden:"true"`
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
	client lambdaAPI
	// newClient builds the Lambda client; tests replace it with a fake.
	newClient func(ctx context.Context, config *Config) (lambdaAPI, error)
}

var (
	_ pluginsdk.Source  = (*Source)(nil)
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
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
	if _, set := rawConfig["discover_lineage"]; !set {
		config.DiscoverLineage = true
	}
	if err := config.Tools.validate(); err != nil {
		return nil, err
	}
	return config, nil
}

// clientFor builds the Lambda client for a config.
func (s *Source) clientFor(ctx context.Context, config *Config) (lambdaAPI, error) {
	if s.newClient != nil {
		return s.newClient(ctx, config)
	}
	awsCfg, err := config.NewAWSConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("creating AWS config: %w", err)
	}
	return lambda.NewFromConfig(awsCfg), nil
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

		s.client = lambda.NewFromConfig(awsCfg)
	}

	functions, err := s.discoverFunctions(ctx)
	if err != nil {
		return nil, fmt.Errorf("discovering functions: %w", err)
	}

	var assets []pluginsdk.Asset
	var catalogued []types.FunctionConfiguration
	for _, fn := range functions {
		a, err := s.createFunctionAsset(ctx, fn)
		if err != nil {
			log.Warn().Err(err).Str("function", *fn.FunctionName).Msg("Failed to create asset for function")
			continue
		}
		assets = append(assets, a)
		catalogued = append(catalogued, fn)
	}

	var lineage []pluginsdk.LineageEdge
	if config.DiscoverLineage {
		// A run that sends a function without its edges removes them, so a read that fails here fails the run.
		if lineage, err = s.discoverLineage(ctx, catalogued); err != nil {
			return nil, err
		}
	}

	return &pluginsdk.DiscoveryResult{
		Assets:  assets,
		Lineage: lineage,
	}, nil
}

func (s *Source) discoverFunctions(ctx context.Context) ([]types.FunctionConfiguration, error) {
	var functions []types.FunctionConfiguration
	paginator := lambda.NewListFunctionsPaginator(s.client, &lambda.ListFunctionsInput{})

	for paginator.HasMorePages() {
		output, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing functions: %w", err)
		}
		functions = append(functions, output.Functions...)
	}

	return functions, nil
}

func (s *Source) createFunctionAsset(ctx context.Context, fn types.FunctionConfiguration) (pluginsdk.Asset, error) {
	metadata := make(map[string]interface{})
	functionName := *fn.FunctionName

	// Collect tags first
	if s.config.AWSConfig != nil && s.config.TagsToMetadata {
		tagsOutput, err := s.client.ListTags(ctx, &lambda.ListTagsInput{
			Resource: fn.FunctionArn,
		})
		if err != nil {
			log.Warn().Err(err).Str("function", functionName).Msg("Failed to get function tags")
		} else {
			metadata = pluginsdk.ProcessAWSTags(s.config.TagsToMetadata, s.config.IncludeTags, tagsOutput.Tags)
		}
	}

	// Function identity
	if fn.FunctionArn != nil {
		metadata["function_arn"] = *fn.FunctionArn
	}
	metadata["runtime"] = string(fn.Runtime)
	if fn.Handler != nil {
		metadata["handler"] = *fn.Handler
	}
	if fn.Role != nil {
		metadata["role"] = *fn.Role
	}

	// Code
	metadata["code_size"] = fn.CodeSize
	if fn.CodeSha256 != nil {
		metadata["code_sha256"] = *fn.CodeSha256
	}
	metadata["package_type"] = string(fn.PackageType)

	// Configuration
	if fn.MemorySize != nil {
		metadata["memory_size_mb"] = *fn.MemorySize
	}
	if fn.Timeout != nil {
		metadata["timeout_seconds"] = *fn.Timeout
	}
	if fn.Description != nil && *fn.Description != "" {
		metadata["description"] = *fn.Description
	}
	if fn.LastModified != nil {
		metadata["last_modified"] = *fn.LastModified
	}
	if fn.Version != nil {
		metadata["version"] = *fn.Version
	}

	// Architecture
	if len(fn.Architectures) > 0 {
		var archs []string
		for _, arch := range fn.Architectures {
			archs = append(archs, string(arch))
		}
		metadata["architectures"] = strings.Join(archs, ", ")
	}

	// Environment variable count (not values, for security)
	if fn.Environment != nil && fn.Environment.Variables != nil {
		metadata["environment_variable_count"] = len(fn.Environment.Variables)
	}

	// VPC config
	if fn.VpcConfig != nil && fn.VpcConfig.VpcId != nil && *fn.VpcConfig.VpcId != "" {
		metadata["vpc_id"] = *fn.VpcConfig.VpcId
		metadata["subnet_count"] = len(fn.VpcConfig.SubnetIds)
		metadata["security_group_count"] = len(fn.VpcConfig.SecurityGroupIds)
	}

	// Ephemeral storage
	if fn.EphemeralStorage != nil && fn.EphemeralStorage.Size != nil {
		metadata["ephemeral_storage_mb"] = *fn.EphemeralStorage.Size
	}

	// Layers
	if len(fn.Layers) > 0 {
		var layerNames []string
		for _, layer := range fn.Layers {
			if layer.Arn != nil {
				layerNames = append(layerNames, *layer.Arn)
			}
		}
		metadata["layers"] = strings.Join(layerNames, ", ")
		metadata["layer_count"] = len(fn.Layers)
	}

	// Tracing
	if fn.TracingConfig != nil {
		metadata["tracing_mode"] = string(fn.TracingConfig.Mode)
	}

	// State
	metadata["state"] = string(fn.State)
	if fn.LastUpdateStatus != "" {
		metadata["last_update_status"] = string(fn.LastUpdateStatus)
	}

	mrnValue := s.functionMRN(functionName)

	processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

	return pluginsdk.Asset{
		Name:      &functionName,
		MRN:       &mrnValue,
		Type:      "Function",
		Providers: []string{"Lambda"},
		Metadata:  metadata,
		Tags:      processedTags,
		Sources: []pluginsdk.AssetSource{{
			Name:       "Lambda",
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}, nil
}
