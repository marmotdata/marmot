// Package confluent is the Confluent Cloud plugin: the kafka source under
// Confluent's own metadata, with the settings Confluent Cloud fixes hidden.
// It is a package rather than only a main so a host can compile it in.
package confluent

import (
	"context"
	"fmt"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/plugins/kafka/kafka"
)

var (
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

// Source discovers topics from a Confluent Cloud cluster: the kafka source with the authentication Confluent Cloud requires filled in.
type Source struct {
	kafka.Source
}

// Validate checks the config with Confluent Cloud's authentication set, and returns that config.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	pinned, err := pinned(rawConfig)
	if err != nil {
		return nil, err
	}
	return s.Source.Validate(pinned)
}

// Discover discovers topics with Confluent Cloud's authentication set.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	if _, err := s.Validate(rawConfig); err != nil {
		return nil, err
	}
	return s.Source.Discover(ctx, withConfluentAuth(rawConfig))
}

// PlanTool plans a kafka tool with Confluent Cloud's authentication set.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	pinned, err := pinned(rawConfig)
	if err != nil {
		return nil, err
	}
	return s.Source.PlanTool(ctx, pinned, req)
}

// ExecuteTool runs a kafka tool with Confluent Cloud's authentication set.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	pinned, err := pinned(rawConfig)
	if err != nil {
		return nil, err
	}
	return s.Source.ExecuteTool(ctx, pinned, req)
}

// Watch runs a kafka trigger with Confluent Cloud's authentication set.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	pinned, err := pinned(rawConfig)
	if err != nil {
		return err
	}
	return s.Source.Watch(ctx, pinned, trigger, params, emit)
}

// pinned returns the config with Confluent Cloud's authentication set, refusing one without an API key and secret.
func pinned(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	out := withConfluentAuth(rawConfig)
	auth, _ := out["authentication"].(map[string]any)
	if key, _ := auth["username"].(string); key == "" {
		return nil, fmt.Errorf("an API key is required: set authentication.username to the cluster's API key")
	}
	if secret, _ := auth["password"].(string); secret == "" {
		return nil, fmt.Errorf("an API secret is required: set authentication.password to the API key's secret")
	}
	return out, nil
}

// withConfluentAuth returns a copy of the config with the settings the form hides set to the only ones Confluent Cloud accepts: SASL with PLAIN and an API key as username and secret, keeping the key and secret given, over TLS, which stays on even if the config turns it off so the key is never sent unencrypted.
func withConfluentAuth(rawConfig pluginsdk.RawConfig) pluginsdk.RawConfig {
	out := make(pluginsdk.RawConfig, len(rawConfig)+1)
	for k, v := range rawConfig {
		out[k] = v
	}
	auth := map[string]any{}
	if given, ok := rawConfig["authentication"].(map[string]any); ok {
		for k, v := range given {
			auth[k] = v
		}
	}
	auth["type"] = "sasl_ssl"
	auth["mechanism"] = "PLAIN"
	out["authentication"] = auth

	tls := map[string]any{}
	if given, ok := rawConfig["tls"].(map[string]any); ok {
		for k, v := range given {
			tls[k] = v
		}
	}
	tls["enabled"] = true
	out["tls"] = tls
	return out
}

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	spec := pluginsdk.DeriveSpec(kafka.Config{},
		pluginsdk.Hide(
			"tls",
			"consumer_config",
			"authentication.type",
			"authentication.mechanism",
		),
		pluginsdk.Override("bootstrap_servers",
			pluginsdk.Placeholder("pkc-xxxxx.us-west-2.aws.confluent.cloud:9092"),
		),
	)

	return pluginsdk.Meta{
		ID:            "confluent",
		MarmotVersion: ">=0.13.0",
		Name:          "Confluent Cloud",
		Description:   "Discover Kafka topics from Confluent Cloud clusters",
		Icon:          "confluent",
		Category:      "streaming",
		ConfigSpec:    spec,
	}
}
