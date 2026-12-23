package proxmox

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	defaultPort = "8006"
	// defaultToken is the token the README has people make, so its secret alone is enough.
	defaultToken = "root@pam!marmot"
	// noZone stands for "no zone" where an empty setting already means "the same as here".
	noZone = "-"
)

// Config for the Proxmox VE plugin. The three fields a home needs are in view and every other one is in the Advanced group, which the form keeps folded.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	Host        string `json:"host" label:"Proxmox address" description:"Address of one Proxmox VE node, as you open it in your browser, such as https://pve.lan:8006. In a cluster it shows Marmot the other nodes too." validate:"required"`
	Token       string `json:"token" label:"API token" description:"Secret of the API token root@pam!marmot with the role PVEAuditor. For a token with another name, paste the whole of it, such as monitor@pve!marmot=secret." validate:"required" sensitive:"true"`
	Fingerprint string `json:"certificate_fingerprint,omitempty" label:"Certificate fingerprint" description:"SHA-256 fingerprint of the certificate to trust. Leave it empty at first: if Marmot can't check the certificate, the connection test shows the fingerprint to compare and paste here."`

	Name      string      `json:"name,omitempty" group:"Advanced" label:"Name in the catalog" description:"Name that guests and storages are catalogued under. Leave empty to use the cluster's name, or the node's name when it is alone. Set it to keep the old names when a node joins a cluster."`
	SkipNodes []string    `json:"skip_nodes,omitempty" group:"Advanced" label:"Nodes to leave out" description:"Nodes that Marmot doesn't read, such as one that is usually off. A run fails while any other node is down, so that the catalog keeps what it knows about it."`
	Tools     ToolsConfig `json:"tools,omitempty" group:"Tools" description:"What tools need to start, stop and restart guests. A tool runs only once it is switched on, and each change waits for approval."`

	DockerZone string `json:"docker_zone,omitempty" group:"Advanced" label:"Zone of your Docker pipelines" description:"Zone set in the Docker pipelines that read what runs inside your guests, so that guests are linked to it. Leave empty if it is the same as here, and write - if they have none."`
}

// Example configuration for the plugin
var _ = `
host: "https://pve.lan:8006"
token: "your-token-secret"
`

// settings is a checked config in the form the client uses.
type settings struct {
	*Config
	// address is the host and port, and hostname the name its certificate should carry.
	address, hostname string
	apiToken
	// tools is the token for changes, or nil for none.
	tools       *apiToken
	fingerprint string
}

// apiToken is a token without its secret, which may be shown, and the secret.
type apiToken struct{ name, secret string }

// tokenForm is the token as Proxmox writes it: user@realm!name=secret. A user's name may hold any of the marks, so the match is from the end.
var tokenForm = regexp.MustCompile(`^([^\s:/]+@[A-Za-z][A-Za-z0-9.\-_]+![A-Za-z][A-Za-z0-9.\-_]*)=([^\s=]+)$`)

var marmotGuest = regexp.MustCompile(`^(?:[1-9][0-9]*|-)?$`)

// parseConfig decodes and checks a config without calling anything. No error repeats what a secret field holds.
func parseConfig(raw pluginsdk.RawConfig) (*settings, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](raw)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	config.Host, config.Token = strings.TrimSpace(config.Host), strings.TrimSpace(config.Token)
	config.Name, config.DockerZone = strings.TrimSpace(config.Name), strings.TrimSpace(config.DockerZone)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	s := &settings{Config: config}
	if err := s.parseHost(); err != nil {
		return nil, err
	}
	if s.apiToken, err = parseToken("token", config.Token); err != nil {
		return nil, err
	}
	if text := strings.TrimSpace(config.Tools.Token); text != "" {
		tools, err := parseToken("tools.token", text)
		if err != nil {
			return nil, err
		}
		s.tools = &tools
	}
	s.Tools.MarmotGuest = strings.TrimSpace(config.Tools.MarmotGuest)
	if !marmotGuest.MatchString(s.Tools.MarmotGuest) {
		return nil, invalid("tools.marmot_guest", "enter the number of the guest, such as 101, or - if Marmot runs outside Proxmox")
	}
	if text := strings.TrimSpace(config.Fingerprint); text != "" {
		if s.fingerprint, err = parseFingerprint(text); err != nil {
			return nil, invalid("certificate_fingerprint", "%s", err)
		}
	}
	return s, nil
}

func invalid(field, format string, args ...any) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: fmt.Sprintf(format, args...)}}}
}

// parseHost takes an address as it stands in a browser, so what follows the port there is ignored.
func (s *settings) parseHost() error {
	text, _, _ := strings.Cut(s.Host, "#")
	port := ""
	if !strings.Contains(text, "://") {
		text, port = "https://"+text, defaultPort
	}
	// The parse error is left out because it repeats the address, which may hold a password.
	u, err := url.Parse(text)
	if err != nil || u.Hostname() == "" {
		return invalid("host", "the address must look like https://pve.lan:8006")
	}
	switch {
	case u.Scheme != "https":
		return invalid("host", "Proxmox answers only over https, so the address must look like https://pve.lan:8006")
	case u.User != nil:
		return invalid("host", "leave the user and password out of the address: Marmot signs in with the API token")
	case strings.Trim(u.Path, "/") != "":
		return invalid("host", "the address is a name and a port only, such as https://pve.lan:8006")
	case u.Port() != "":
		port = u.Port()
	case port == "":
		port = "443"
	}
	s.hostname, s.address = u.Hostname(), net.JoinHostPort(u.Hostname(), port)
	return nil
}

// parseToken reads a token as Proxmox writes it. Only the token for reading has a name the README gives, so only its secret can stand alone.
func parseToken(field, text string) (apiToken, error) {
	text = strings.TrimSpace(strings.TrimPrefix(text, "PVEAPIToken="))
	if m := tokenForm.FindStringSubmatch(text); m != nil {
		return apiToken{name: m[1], secret: m[2]}, nil
	}
	switch {
	case field != "token":
		return apiToken{}, invalid(field, "the token must be the whole of it, in the form user@realm!name=secret")
	case strings.ContainsAny(text, "!=@ \t\r\n"):
		return apiToken{}, invalid(field, "the token must be its secret alone, or the whole of it in the form user@realm!name=secret")
	}
	return apiToken{name: defaultToken, secret: text}, nil
}

// dockerZone is the zone of the assets the Docker plugin describes.
func (c *Config) dockerZone() string {
	switch c.DockerZone {
	case "":
		return c.Zone
	case noZone:
		return ""
	}
	return c.DockerZone
}
