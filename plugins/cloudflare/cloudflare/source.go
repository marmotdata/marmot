// Package cloudflare catalogues what a Cloudflare account puts on the internet: domains, DNS records, tunnels, the names they publish and the Access applications in front of them. It only reads, and it never decodes credentials of tunnels or applications, the people a policy names or the notes on records.
package cloudflare

import (
	"context"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const provider = "Cloudflare"

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "cloudflare",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Cloudflare",
		Description:   "Discover domains, DNS records, tunnels and Access applications from Cloudflare, and see which of your services are open to the internet and to whom",
		Icon:          "cloudflare",
		Category:      "network",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Unread Parts"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(ZoneFields{}, typeZone, "Fields of a domain"),
			pluginsdk.AssetSchemaOf(RecordFields{}, typeRecord, "Fields of a DNS record"),
			pluginsdk.AssetSchemaOf(TunnelFields{}, typeTunnel, "Fields of a tunnel"),
			pluginsdk.AssetSchemaOf(RouteFields{}, typeRoute, "Fields of a tunnel route"),
			pluginsdk.AssetSchemaOf(ApplicationFields{}, typeApplication, "Fields of an Access application"),
		},
	}
}

// Source implements the Cloudflare plugin.
type Source struct{}

// Validate checks the config without calling Cloudflare.
func (s *Source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := parseConfig(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// Discover reads everything the token can see once.
func (s *Source) Discover(ctx context.Context, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	c := newClient(ctx, config)
	defer c.close()
	return discover(ctx, c, config)
}
