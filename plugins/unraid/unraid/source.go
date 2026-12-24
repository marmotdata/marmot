// Package unraid catalogues an Unraid server: its disks, shares, virtual machines and containers, the last under the names the Docker plugin gives them. It only reads, and it never asks for commands, labels, environments, comments, serial numbers or logs.
package unraid

import (
	"context"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const provider = "Unraid"

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "unraid",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeNetwork,
		Name:          "Unraid",
		Description:   "Discover the disks, shares, containers and virtual machines of an Unraid server, and see which disk needs attention and which containers use a share",
		Icon:          "unraid",
		Category:      "compute",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Unread Parts"},
		// The Docker plugin describes the same containers and knows more about them, so what it says comes first.
		Federates:  true,
		ConfigSpec: pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(ServerFields{}, typeServer, "Fields of a server"),
			pluginsdk.AssetSchemaOf(DiskFields{}, typeDisk, "Fields of a disk"),
			pluginsdk.AssetSchemaOf(ShareFields{}, typeShare, "Fields of a share"),
			pluginsdk.AssetSchemaOf(ContainerFields{}, typeContainer, "Fields of a container"),
			pluginsdk.AssetSchemaOf(VMFields{}, typeVM, "Fields of a virtual machine"),
		},
	}
}

// Source implements the Unraid plugin.
type Source struct{}

// Validate checks the config without calling Unraid.
func (s *Source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := parseConfig(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// Discover reads the server once.
func (s *Source) Discover(ctx context.Context, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	c := newClient(ctx, config)
	defer c.close()
	return discover(ctx, c, config)
}
