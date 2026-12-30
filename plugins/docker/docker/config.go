package docker

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Config for the Docker plugin. Every field but the endpoint is in the groups Advanced and Tools, which the form keeps folded, so a person is asked for one thing.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	Host string `json:"host" label:"Docker endpoint" description:"Where Marmot reads Docker from. Use a proxy that allows only read calls, such as tcp://docker-proxy:2375, because whoever can reach the Docker socket itself controls the whole machine." validate:"required"`

	HostName         string   `json:"host_name,omitempty" group:"Advanced" label:"Host name" description:"Name of this Docker host in the catalog. Leave empty to use the machine's own name. Set it when two Docker hosts have the same name."`
	LabelsToMetadata []string `json:"labels_to_metadata,omitempty" group:"Advanced" label:"Labels to show" description:"Labels whose values Marmot stores. For any other label it stores only the name, because people keep passwords and tokens in labels."`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, and each change waits for approval."`

	CACertificate     string `json:"ca_certificate,omitempty" group:"Advanced" label:"CA certificate" description:"PEM certificate of the authority that signed the endpoint's certificate, for an endpoint that uses TLS with a private one."`
	ClientCertificate string `json:"client_certificate,omitempty" group:"Advanced" label:"Client certificate" description:"PEM certificate Marmot shows to an endpoint that asks for one."`
	ClientKey         string `json:"client_key,omitempty" group:"Advanced" label:"Client key" description:"PEM private key of the client certificate. For a Docker daemon it is worth as much as the root password of that machine." sensitive:"true"`
}

// Example configuration for the plugin
var _ = `
host: "tcp://docker-proxy:2375"
`

// endpoint is a parsed Docker endpoint: a Unix socket when socket is set, else a TCP address.
type endpoint struct {
	socket  string
	address string
	tls     *tls.Config
}

// parseConfig decodes and checks a config. It reads nothing but the config: never DOCKER_HOST, DOCKER_CONTEXT or ~/.docker (R-PLUGIN-7).
func parseConfig(raw pluginsdk.RawConfig) (*Config, *endpoint, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](raw)
	if err != nil {
		return nil, nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	config.Host = strings.TrimSpace(config.Host)
	config.HostName = strings.TrimSpace(config.HostName)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, nil, err
	}
	ep, err := config.endpoint()
	if err != nil {
		return nil, nil, err
	}
	return config, ep, nil
}

func invalid(field, format string, args ...any) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: fmt.Sprintf(format, args...)}}}
}

func (c *Config) endpoint() (*endpoint, error) {
	host := c.Host
	switch {
	case strings.HasPrefix(host, "/"):
		host = "unix://" + host
	case !strings.Contains(host, "://"):
		host = "tcp://" + host
	}
	if socket, ok := strings.CutPrefix(host, "unix://"); ok {
		if !path.IsAbs(socket) {
			return nil, invalid("host", "a socket needs its full path, such as unix:///run/user/1000/docker.sock")
		}
		return &endpoint{socket: socket}, nil
	}

	// The parse error is left out because it repeats the address, which may hold a password.
	u, err := url.Parse(host)
	if err != nil || u.Hostname() == "" {
		return nil, invalid("host", "the endpoint must look like tcp://docker-proxy:2375")
	}
	switch u.Scheme {
	case "tcp", "http", "https":
	case "ssh":
		return nil, invalid("host", "ssh:// is not supported: run a proxy on that host and use its tcp:// address")
	default:
		return nil, invalid("host", "the endpoint must start with tcp:// or unix://")
	}
	if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, invalid("host", "the endpoint is a host and a port only, such as tcp://docker-proxy:2375")
	}

	ep := &endpoint{}
	port := "2375"
	if u.Scheme == "https" || c.CACertificate != "" || c.ClientCertificate != "" || c.ClientKey != "" {
		if u.Scheme == "http" {
			return nil, invalid("host", "certificates need a tcp:// or https:// endpoint")
		}
		port = "2376"
		if ep.tls, err = c.tlsConfig(u.Hostname()); err != nil {
			return nil, err
		}
	}
	if u.Port() != "" {
		port = u.Port()
	}
	ep.address = net.JoinHostPort(u.Hostname(), port)
	return ep, nil
}

func (c *Config) tlsConfig(serverName string) (*tls.Config, error) {
	conf := &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12}
	if c.CACertificate != "" {
		conf.RootCAs = x509.NewCertPool()
		if !conf.RootCAs.AppendCertsFromPEM([]byte(c.CACertificate)) {
			return nil, invalid("ca_certificate", "this is not a PEM certificate")
		}
	}
	if (c.ClientCertificate == "") != (c.ClientKey == "") {
		return nil, invalid("client_certificate", "a client certificate and its key are given together")
	}
	if c.ClientCertificate != "" {
		pair, err := tls.X509KeyPair([]byte(c.ClientCertificate), []byte(c.ClientKey))
		if err != nil {
			return nil, invalid("client_certificate", "the client certificate and its key do not belong together or are not PEM")
		}
		conf.Certificates = []tls.Certificate{pair}
	}
	return conf, nil
}

var errNoHostName = errors.New("this Docker does not say its own name: set a host name in the settings")
