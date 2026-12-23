package tailscale

import (
	"fmt"
	"net/netip"
	"net/url"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	defaultAPI = "https://api.tailscale.com"
	// noZone stands for "no zone" where an empty setting already means "the same as here".
	noZone = "-"
)

// Config for the Tailscale plugin. The client ID and secret are in view and every other field is in the Advanced group, which the form keeps folded.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	ClientID     string `json:"client_id" label:"Client ID" description:"ID of the OAuth client you made on the Trust credentials page of the Tailscale admin console." validate:"required"`
	ClientSecret string `json:"client_secret" label:"Client secret" description:"Secret of the same OAuth client. It starts with tskey-client- and Tailscale shows it once." validate:"required" sensitive:"true"`

	Name        string `json:"name,omitempty" group:"Advanced" label:"Name in the catalog" description:"Name of the tailnet in the catalog. Leave empty to use its DNS name, such as tail1a2b3c.ts.net. Set it to the old name when you rename the tailnet, to keep the same assets."`
	DockerZone  string `json:"docker_zone,omitempty" group:"Advanced" label:"Zone of your Docker pipelines" description:"Zone set in your Docker pipelines, so that devices are linked to the Docker hosts on them. Leave empty if it is the same as here, and write - if they have none."`
	ProxmoxZone string `json:"proxmox_zone,omitempty" group:"Advanced" label:"Zone of your Proxmox pipelines" description:"Zone set in your Proxmox VE pipelines, so that devices are linked to the nodes they run on. Leave empty if it is the same as here, and write - if they have none."`
	APIURL      string `json:"api_url,omitempty" group:"Advanced" label:"API address" description:"Address of the Tailscale API. Marmot sends the client secret there, so change it only for a gateway of your own in front of Tailscale." default:"https://api.tailscale.com"`
}

// Example configuration for the plugin
var _ = `
client_id: "your-client-id"
client_secret: "your-client-secret"
`

// parseConfig decodes and checks a config without calling anything. No error repeats what a field holds, since people paste a secret into the wrong one.
func parseConfig(raw pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](raw)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	for _, field := range []*string{&config.ClientID, &config.ClientSecret, &config.Name, &config.DockerZone, &config.ProxmoxZone, &config.APIURL} {
		*field = strings.TrimSpace(*field)
	}
	if config.APIURL == "" {
		config.APIURL = defaultAPI
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	switch {
	case strings.HasPrefix(config.ClientID, "tskey-"):
		return nil, invalid("client_id", "this is a secret. The client ID is the shorter value that Tailscale shows beside it")
	case strings.HasPrefix(config.ClientSecret, "tskey-") && !strings.HasPrefix(config.ClientSecret, "tskey-client-"):
		return nil, invalid("client_secret", "this is another kind of Tailscale key. Marmot needs the secret of an OAuth client, which starts with tskey-client-")
	}
	return config, config.checkAPI()
}

// checkAPI refuses an address that would send the secret in the clear to another machine.
func (c *Config) checkAPI() error {
	u, err := url.Parse(c.APIURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return invalid("api_url", "the address must look like %s", defaultAPI)
	}
	ip, _ := netip.ParseAddr(u.Hostname())
	if u.Scheme != "https" && (u.Scheme != "http" || !ip.IsLoopback()) {
		return invalid("api_url", "the address must start with https, because Marmot sends the client secret there")
	}
	c.APIURL = strings.TrimRight(c.APIURL, "/")
	return nil
}

func invalid(field, format string, args ...any) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: fmt.Sprintf(format, args...)}}}
}

// zoneOf is the zone of the assets another plugin describes.
func (c *Config) zoneOf(setting string) string {
	switch setting {
	case "":
		return c.Zone
	case noZone:
		return ""
	}
	return setting
}
