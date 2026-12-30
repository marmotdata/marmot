// Package truenas catalogues what a TrueNAS server holds: pools, datasets, disks, shares, apps, virtual machines and containers, with links between them. It only reads, and asks for no field that TrueNAS keeps a password or key in, except the settings of virtual machines, whose devices come as a whole and are never decoded beyond their paths.
package truenas

import (
	"context"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const provider = "TrueNAS"

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "truenas",
		MarmotVersion: ">=0.13.0",
		Name:          "TrueNAS",
		Description:   "Discover pools, datasets, disks, shares, apps and virtual machines from TrueNAS, linked to the data they use",
		Icon:          "truenas",
		Category:      "storage",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Unread Parts"},
		ConfigSpec: pluginsdk.DeriveSpec(Config{},
			pluginsdk.Override("host", pluginsdk.Placeholder("https://truenas.local")),
		),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(SystemFields{}, typeSystem, "Fields of a TrueNAS server"),
			pluginsdk.AssetSchemaOf(PoolFields{}, typePool, "Fields of a storage pool"),
			pluginsdk.AssetSchemaOf(DatasetFields{}, typeDataset, "Fields of a dataset or volume"),
			pluginsdk.AssetSchemaOf(DiskFields{}, typeDisk, "Fields of a disk"),
			pluginsdk.AssetSchemaOf(ShareFields{}, typeShare, "Fields of an SMB or NFS share"),
			pluginsdk.AssetSchemaOf(AppFields{}, typeApp, "Fields of an app"),
			pluginsdk.AssetSchemaOf(MachineFields{}, typeVM, "Fields of a virtual machine"),
			pluginsdk.AssetSchemaOf(MachineFields{}, typeContainer, "Fields of an LXC container"),
		},
	}
}

// Source implements the TrueNAS plugin.
type Source struct{}

// Validate checks the config without calling the server.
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
	c, err := connect(ctx, config)
	if err != nil {
		return nil, err
	}
	defer c.close()
	return discover(ctx, c)
}
