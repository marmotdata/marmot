// Package docker catalogues what runs on a Docker host: compose projects, containers, the images they run, networks and volumes, with links between them. It only reads, and it stores the names of environment variables but never their values.
package docker

import (
	"context"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "docker",
		MarmotVersion: ">=0.13.0",
		Name:          "Docker",
		Description:   "Discover containers, compose projects, images, networks and volumes from a Docker host",
		Icon:          "docker",
		Category:      "container",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec: pluginsdk.DeriveSpec(Config{},
			pluginsdk.Override("host", pluginsdk.Placeholder("tcp://docker-proxy:2375")),
		),
	}
}

// Source implements the Docker plugin.
type Source struct{}

// Validate checks the config without calling the endpoint.
func (s *Source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, _, err := parseConfig(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// Discover reads the host once.
func (s *Source) Discover(ctx context.Context, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	_, ep, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	c, err := connect(ctx, ep)
	if err != nil {
		return nil, err
	}
	defer c.close()
	return &pluginsdk.DiscoveryResult{}, nil
}
