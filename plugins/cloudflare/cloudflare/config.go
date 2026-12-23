package cloudflare

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const defaultAPI = "https://api.cloudflare.com/client/v4"

// Config for the Cloudflare plugin. Only the token is in view and every other field is in the Advanced group, which the form keeps folded.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	Token string `json:"api_token" label:"API token" description:"API token with the permissions Zone Read, DNS Read, Cloudflare Tunnel Read and Access: Apps and Policies Read. The plugin's documentation has a link that fills in most of them." validate:"required" sensitive:"true"`

	LeaveOut []string `json:"leave_out,omitempty" group:"Advanced" label:"Parts to leave out" description:"Parts that Marmot doesn't read: dns, tunnels or access. A run fails when the token may not read a part that isn't left out here, so that the catalog keeps what it knows about it. Leaving a part out takes it out of the catalog."`
	API      string   `json:"api_url,omitempty" group:"Advanced" label:"API address" description:"Address of Cloudflare's API. Change it only if your account is in a separate environment, such as Cloudflare for Government." default:"https://api.cloudflare.com/client/v4"`
}

// Example configuration for the plugin
var _ = `
api_token: "your-api-token"
`

// part is something the token needs a permission of its own for.
type part string

const (
	partZones   part = "zones"
	partDNS     part = "dns"
	partTunnels part = "tunnels"
	partAccess  part = "access"
)

// permission is the name of the permission in Cloudflare's dashboard, and what how a person knows the part.
func (p part) permission() string {
	return map[part]string{partZones: "Zone Read", partDNS: "DNS Read", partTunnels: "Cloudflare Tunnel Read", partAccess: "Access: Apps and Policies Read"}[p]
}

func (p part) what() string {
	return map[part]string{partZones: "domains", partDNS: "DNS records", partTunnels: "tunnels", partAccess: "Access applications"}[p]
}

var optionalParts = []part{partDNS, partTunnels, partAccess}

func (c *Config) leavesOut(p part) bool { return slices.Contains(c.LeaveOut, string(p)) }

var (
	tokenForm = regexp.MustCompile(`^[A-Za-z0-9_\-]{20,}$`)
	// oldGlobalKey is how Cloudflare describes a Global API Key from before 2026.
	oldGlobalKey = regexp.MustCompile(`^[0-9a-f]{37,45}$`)
)

// parseConfig decodes and checks a config without calling anything. No error repeats the token.
func parseConfig(raw pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](raw)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	config.Token = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(config.Token), "Bearer "))
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	switch {
	case strings.HasPrefix(config.Token, "cfk_"), oldGlobalKey.MatchString(config.Token) && len(config.Token) != 40:
		return nil, invalid("api_token", "this is the Global API Key, which can change everything in your account. Make an API token that can only read instead")
	case strings.HasPrefix(config.Token, "eyJ"):
		return nil, invalid("api_token", "this is the token a tunnel's connector runs with. Marmot needs an API token, which you make in your Cloudflare profile")
	case !tokenForm.MatchString(config.Token):
		return nil, invalid("api_token", "this doesn't look like a Cloudflare API token. Copy the whole token and nothing else")
	}
	for i, name := range config.LeaveOut {
		config.LeaveOut[i] = strings.ToLower(strings.TrimSpace(name))
		if !slices.Contains(optionalParts, part(config.LeaveOut[i])) {
			return nil, invalid("leave_out", "the parts that can be left out are dns, tunnels and access")
		}
	}
	return config, config.parseAPI()
}

func invalid(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

// parseAPI takes http only for this machine, since the token goes to this address.
func (c *Config) parseAPI() error {
	if c.API = strings.TrimRight(strings.TrimSpace(c.API), "/"); c.API == "" {
		c.API = defaultAPI
	}
	u, err := url.Parse(c.API)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return invalid("api_url", "the address must look like "+defaultAPI)
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme != "https" && (u.Scheme != "http" || ip == nil || !ip.IsLoopback()) {
		return invalid("api_url", "the address must start with https, because the token is sent there")
	}
	return nil
}
