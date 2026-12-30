package truenas

import (
	"fmt"
	"net"
	"net/url"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// defaultUser is the user the README has people make, so its key alone is enough.
	defaultUser = "marmot"
	// noZone stands for "no zone" where an empty setting already means "the same as here".
	noZone = "-"
)

// Config for the TrueNAS plugin. What a home needs is in view and all the rest is in the Advanced group, which the form keeps folded.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	Host        string `json:"host" label:"TrueNAS address" description:"Address of your TrueNAS, as you open it in your browser, such as https://truenas.local. Marmot always connects with encryption, because TrueNAS revokes a key that is sent without it." validate:"required"`
	APIKey      string `json:"api_key" label:"API key" description:"API key of the TrueNAS user marmot, which needs the role Readonly Admin." validate:"required" sensitive:"true"`
	Fingerprint string `json:"certificate_fingerprint,omitempty" label:"Certificate fingerprint" description:"SHA-256 fingerprint of the certificate to trust. Leave it empty at first: if Marmot can't check the certificate, the connection test shows the fingerprint to compare and paste here."`

	Username   string `json:"username,omitempty" group:"Advanced" label:"TrueNAS user" description:"User the API key belongs to. Leave empty if it is marmot." default:"marmot"`
	Name       string `json:"name,omitempty" group:"Advanced" label:"Name in the catalog" description:"Name the server is catalogued under. Leave empty to use its host name. Set it to keep the old name when you rename the server."`
	DockerZone string `json:"docker_zone,omitempty" group:"Advanced" label:"Zone of your Docker pipeline" description:"Zone set in the Docker pipeline that reads this server, so that apps are linked to their containers. Leave empty if it is the same as here, and write - if it has none."`

	// address is the host and port to connect to.
	address string
}

// Example configuration for the plugin
var _ = `
host: "https://truenas.local"
api_key: "your-api-key"
`

// parseConfig decodes and checks a config without calling anything. No error repeats what a secret field holds.
func parseConfig(raw pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](raw)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	for _, field := range []*string{&config.Host, &config.APIKey, &config.Fingerprint, &config.Username, &config.Name, &config.DockerZone} {
		*field = strings.TrimSpace(*field)
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if config.Username == "" {
		config.Username = defaultUser
	}
	if config.address, err = parseHost(config.Host); err != nil {
		return nil, err
	}
	if config.Fingerprint != "" {
		if config.Fingerprint, err = pluginsdk.ParseFingerprint(config.Fingerprint); err != nil {
			return nil, invalid("certificate_fingerprint", "%s", err)
		}
	}
	return config, nil
}

func invalid(field, format string, args ...any) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: fmt.Sprintf(format, args...)}}}
}

// parseHost takes an address as it stands in a browser, so the page after the port is ignored. The connection is encrypted whatever the address says.
func parseHost(text string) (string, error) {
	if !strings.Contains(text, "://") {
		text = "https://" + text
	}
	// The parse error is left out because it repeats the address, which may hold a password.
	u, err := url.Parse(text)
	if err != nil || u.Hostname() == "" {
		return "", invalid("host", "the address must look like https://truenas.local")
	}
	port := u.Port()
	switch {
	case u.User != nil:
		return "", invalid("host", "leave the user and password out of the address: Marmot signs in with the API key")
	case u.Scheme != "https" && u.Scheme != "http" && u.Scheme != "wss":
		return "", invalid("host", "the address must look like https://truenas.local")
	case u.Scheme == "http" && port != "" && port != "80":
		return "", invalid("host", "this is the port for connections without encryption, and TrueNAS revokes a key that is sent over one. Enter the https address, such as https://truenas.local")
	case u.Scheme == "http", port == "":
		port = "443"
	}
	return net.JoinHostPort(u.Hostname(), port), nil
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
