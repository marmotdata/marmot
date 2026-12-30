// Package tailscale catalogues a Tailscale network: its devices, the routes they offer and who may reach what, with links to the Docker hosts and Proxmox nodes the devices run on. It only reads, and it never decodes a device's keys or shows a comment or an application's settings from the policy file.
package tailscale

import (
	"context"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const provider = "Tailscale"

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "tailscale",
		MarmotVersion: ">=0.13.0",
		Name:          "Tailscale",
		Description:   "Discover the devices, routes and access policy of a Tailscale network, linked to the Docker hosts and Proxmox nodes they run on",
		Icon:          "tailscale",
		Category:      "network",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Unread Parts"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(TailnetFields{}, typeTailnet, "Fields of a tailnet"),
			pluginsdk.AssetSchemaOf(DeviceFields{}, typeDevice, "Fields of a device"),
			pluginsdk.AssetSchemaOf(PolicyFields{}, typePolicy, "Fields of an access policy"),
		},
	}
}

// Source implements the Tailscale plugin.
type Source struct{}

// Validate checks the config without calling Tailscale.
func (s *Source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := parseConfig(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// Discover reads the tailnet once.
func (s *Source) Discover(ctx context.Context, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	c, err := connect(ctx, config, callTimeout)
	if err != nil {
		return nil, err
	}
	defer c.close()
	return discover(ctx, c, config)
}
