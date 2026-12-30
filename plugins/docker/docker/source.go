// Package docker catalogues what runs on a Docker host: compose projects, containers, the images they run, networks and volumes, with links between them. It changes nothing but whether a container runs, and only when a tool is asked to. It stores the names of environment variables but never their values.
package docker

import (
	"context"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const provider = "Docker"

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
		// A read that fails fails the run, and volumes Docker could not list are named, so whatever else a run does not send is really gone.
		Features: []string{"Assets", "Lineage", "Unread Parts"},
		ConfigSpec: pluginsdk.DeriveSpec(Config{},
			pluginsdk.Override("host", pluginsdk.Placeholder("tcp://docker-proxy:2375")),
		),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(HostFields{}, typeHost, "Fields of a Docker host"),
			pluginsdk.AssetSchemaOf(ProjectFields{}, typeProject, "Fields of a compose project"),
			pluginsdk.AssetSchemaOf(ContainerFields{}, typeContainer, "Fields of a container"),
			pluginsdk.AssetSchemaOf(ImageFields{}, typeImage, "Fields of an image that a container uses"),
			pluginsdk.AssetSchemaOf(NetworkFields{}, typeNetwork, "Fields of a network"),
			pluginsdk.AssetSchemaOf(VolumeFields{}, typeVolume, "Fields of a volume"),
		},
	}
}

// Source implements the Docker plugin.
type Source struct {
	// memory is what watches that lost Docker knew, for the ones Marmot starts in their place.
	memory memory
}

// Validate checks the config without calling the endpoint.
func (s *Source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, _, err := parseConfig(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// Discover reads the host once.
func (s *Source) Discover(ctx context.Context, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, _, c, err := open(ctx, raw)
	if err != nil {
		return nil, err
	}
	defer c.close()
	return discover(ctx, c, config)
}
