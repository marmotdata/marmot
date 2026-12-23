package unraid

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// noZone stands for "no zone" where an empty setting already means "the same as here".
const noZone = "-"

// Config for the Unraid plugin. The three fields a home needs are in view and every other one is in the Advanced group, which the form keeps folded.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	Host        string `json:"host" label:"Unraid address" description:"Address of your Unraid server, as you open it in your browser, such as http://tower.local. Over http the key crosses your network unprotected." validate:"required"`
	Key         string `json:"api_key" label:"API key" description:"API key that may read INFO, ARRAY, SHARE, DOCKER, VMS and VARS. The plugin's documentation has a link that opens Unraid with these filled in." validate:"required" sensitive:"true"`
	Fingerprint string `json:"certificate_fingerprint,omitempty" label:"Certificate fingerprint" description:"SHA-256 fingerprint of the certificate to trust, for an address that starts with https. Leave it empty at first: if Marmot can't check the certificate, the connection test shows the fingerprint to compare and paste here."`

	LeaveOut   []string `json:"leave_out,omitempty" group:"Advanced" label:"Parts to leave out" description:"Parts that Marmot doesn't read: disks, shares, containers or vms. A run warns about a part that isn't left out and can't be read, such as when Docker or VM Manager is off, and the catalog keeps what it knows about it. Leaving a part out takes it out of the catalog."`
	DockerZone string   `json:"docker_zone,omitempty" group:"Advanced" label:"Zone of your Docker pipeline" description:"Zone set in the Docker pipeline that reads the same server, so that both describe the same containers. Leave empty if it is the same as here, and write - if it has none."`
}

// Example configuration for the plugin
var _ = `
host: "http://tower.local"
api_key: "your-api-key"
`

// part is something of the server that the key needs a right of its own for.
type part string

const (
	partServer     part = "server"
	partDisks      part = "disks"
	partShares     part = "shares"
	partContainers part = "containers"
	partVMs        part = "vms"
	// partState says whether the array is started and how many disks are missing. It is read along with the disks and shares.
	partState part = "counts"
)

var optionalParts = []part{partDisks, partShares, partContainers, partVMs}

// right is the resource Unraid lists when a key is made, and what how a person knows the part.
func (p part) right() string {
	return map[part]string{partServer: "INFO", partDisks: "ARRAY", partShares: "SHARE", partContainers: "DOCKER", partVMs: "VMS", partState: "VARS"}[p]
}

func (p part) what() string {
	return map[part]string{partServer: "server's name", partDisks: "array and disks", partShares: "shares", partContainers: "containers", partVMs: "virtual machines", partState: "state of the array"}[p]
}

func (c *Config) leavesOut(p part) bool { return slices.Contains(c.LeaveOut, string(p)) }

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

// keyForm is what Unraid accepts as a key.
var keyForm = regexp.MustCompile(`^[A-Za-z0-9_\-]+$`)

// parseConfig decodes and checks a config without calling anything. No error repeats the key.
func parseConfig(raw pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](raw)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	for _, field := range []*string{&config.Host, &config.Key, &config.Fingerprint, &config.DockerZone} {
		*field = strings.TrimSpace(*field)
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if !keyForm.MatchString(config.Key) {
		return nil, invalid("api_key", "this doesn't look like an Unraid API key. Copy the whole key and nothing else")
	}
	if config.Fingerprint != "" {
		if config.Fingerprint, err = pluginsdk.ParseFingerprint(config.Fingerprint); err != nil {
			return nil, invalid(pluginsdk.CertificateFingerprintField, err.Error())
		}
	}
	for i, name := range config.LeaveOut {
		config.LeaveOut[i] = strings.ToLower(strings.TrimSpace(name))
		if !slices.Contains(optionalParts, part(config.LeaveOut[i])) {
			return nil, invalid("leave_out", "the parts that can be left out are disks, shares, containers and vms")
		}
	}
	return config, config.parseHost()
}

func invalid(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

// parseHost takes an address as it stands in a browser, so the page that follows it there is ignored.
func (c *Config) parseHost() error {
	// The parse error is left out because it repeats the address, which may hold a password.
	u, err := url.Parse(c.Host)
	switch {
	case err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https"):
		return invalid("host", "the address must start with http:// or https://, as it does in your browser, such as http://tower.local")
	case u.User != nil:
		return invalid("host", "leave the user and password out of the address: Marmot signs in with the API key")
	case u.Scheme == "http" && c.Fingerprint != "":
		return invalid(pluginsdk.CertificateFingerprintField, "an address that starts with http has no certificate to check. Use https, or leave the fingerprint empty")
	}
	c.Host = (&url.URL{Scheme: u.Scheme, Host: u.Host}).String()
	return nil
}
