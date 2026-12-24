// Package proxmox catalogues what runs on Proxmox VE: nodes, virtual machines, containers and storages, with links between them and to the Docker hosts inside guests. It changes nothing but whether a guest runs, and only when a tool is asked to. It never decodes notes, cloud-init settings or a container's environment.
package proxmox

import (
	"context"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const provider = "Proxmox"

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "proxmox",
		MarmotVersion: ">=0.13.0",
		Name:          "Proxmox VE",
		Description:   "Discover nodes, virtual machines, containers and storage from Proxmox VE, linked to the Docker hosts inside them",
		Icon:          "proxmox",
		Category:      "compute",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Unread Parts"},
		ConfigSpec: pluginsdk.DeriveSpec(Config{},
			pluginsdk.Override("host", pluginsdk.Placeholder("https://pve.lan:8006")),
		),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(NodeFields{}, typeNode, "Fields of a node"),
			pluginsdk.AssetSchemaOf(GuestFields{}, typeVM, "Fields of a virtual machine"),
			pluginsdk.AssetSchemaOf(GuestFields{}, typeContainer, "Fields of a container"),
			pluginsdk.AssetSchemaOf(StorageFields{}, typeStorage, "Fields of a storage"),
		},
	}
}

// Source implements the Proxmox VE plugin.
type Source struct{}

// Validate checks the config without calling the server.
func (s *Source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := parseConfig(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// Discover reads the cluster once.
func (s *Source) Discover(ctx context.Context, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	set, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	c := newClient(set)
	defer c.close()
	return discover(ctx, c, set.Config)
}
