// Package nats discovers JetStream streams from NATS servers.
package nats

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "nats",
		MarmotVersion: ">=0.13.0",
		Name:          "NATS",
		Description:   "Discover JetStream streams from NATS servers",
		Icon:          "nats",
		Category:      "messaging",
		Status:        "experimental",
		Features:      []string{"Assets"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(NATSStreamFields{}, "Stream",
				"NATSStreamFields defines metadata fields for NATS JetStream streams"),
		},
	}
}

// Config for NATS plugin
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	// Connection options
	Host            string `json:"host" description:"NATS server hostname or IP address" validate:"required"`
	Port            int    `json:"port,omitempty" description:"NATS server port" default:"4222" validate:"omitempty,min=1,max=65535"`
	Token           string `json:"token,omitempty" group:"Authentication" description:"Authentication token" sensitive:"true"`
	Username        string `json:"username,omitempty" description:"Username for authentication"`
	Password        string `json:"password,omitempty" description:"Password for authentication" sensitive:"true"`
	CredentialsFile string `json:"credentials_file,omitempty" group:"Authentication" description:"Path to NATS credentials file (.creds)"`
	TLS             bool   `json:"tls,omitempty" group:"Authentication" description:"Enable TLS connection" default:"true"`
	TLSInsecure     bool   `json:"tls_insecure,omitempty" group:"Authentication" label:"TLS Insecure" description:"Skip TLS certificate verification"`
}

// Example configuration for the plugin
var _ = `
host: "localhost"
port: 4222
token: "s3cr3t"
filter:
  include:
    - "^ORDERS"
tags:
  - "nats"
  - "messaging"
`

type Source struct {
	config *Config
}

func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}

	if config.Port == 0 {
		config.Port = 4222
	}
	// tls is documented as on by default and applies only when its key is absent, since Go's zero value cannot tell unset from false.
	if _, ok := rawConfig["tls"]; !ok {
		config.TLS = true
	}

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}

	s.config = config
	return rawConfig, nil
}

func (s *Source) Discover(ctx context.Context, pluginConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	// The host spawns a fresh plugin process per call, so Discover
	// cannot rely on state set by an earlier Validate call.
	if _, err := s.Validate(pluginConfig); err != nil {
		return nil, err
	}

	nc, err := s.connect()
	if err != nil {
		return nil, fmt.Errorf("connecting to NATS: %w", err)
	}
	defer nc.Close()

	js, err := jetstream.New(nc)
	if err != nil {
		return nil, fmt.Errorf("creating JetStream context: %w", err)
	}

	var assets []pluginsdk.Asset

	streams := js.ListStreams(ctx)
	for info := range streams.Info() {
		a := s.createStreamAsset(info)
		assets = append(assets, a)
	}
	if err := streams.Err(); err != nil {
		return nil, fmt.Errorf("listing streams: %w", err)
	}

	return &pluginsdk.DiscoveryResult{
		Assets: assets,
		ZoneBindings: []pluginsdk.ZoneBinding{{
			Provider: "NATS",
			Host:     strings.ToLower(net.JoinHostPort(s.config.Host, strconv.Itoa(s.config.Port))),
			Zone:     s.config.Zone,
		}},
	}, nil
}

// streamMRN is the single place a NATS stream MRN is built.
func (s *Source) streamMRN(stream string) string {
	return s.config.AssetMRN("Stream", "NATS", stream)
}

// address is where the servers are. Host may name several of a cluster parted by commas, and the port goes to those that state none. What it holds is never repeated in the error, as people have put a password there.
func (c *Config) address() (string, error) {
	var servers []string
	for _, server := range strings.Split(c.Host, ",") {
		server = strings.TrimSpace(server)
		host, port, err := net.SplitHostPort(server)
		if err != nil {
			host, port = strings.TrimSuffix(strings.TrimPrefix(server, "["), "]"), strconv.Itoa(c.Port)
		}
		if number, err := strconv.ParseUint(port, 10, 16); err != nil || number == 0 || !isHost(host) {
			return "", errors.New("host must be a host name or IP address, or several parted by commas: a login goes in username and password")
		}
		servers = append(servers, "nats://"+net.JoinHostPort(host, port))
	}
	return strings.Join(servers, ","), nil
}

var hostName = regexp.MustCompile(`^[\pL\pN_]([\pL\pN_.-]*[\pL\pN_.])?$`)

func isHost(host string) bool {
	_, err := netip.ParseAddr(host)
	return err == nil || hostName.MatchString(host)
}

func (s *Source) connect() (*nats.Conn, error) {
	addr, err := s.config.address()
	if err != nil {
		return nil, err
	}

	opts := []nats.Option{
		nats.Timeout(10 * time.Second),
		nats.Name("marmot-discovery"),
	}

	if s.config.Token != "" {
		opts = append(opts, nats.Token(s.config.Token))
	}

	if s.config.Username != "" && s.config.Password != "" {
		opts = append(opts, nats.UserInfo(s.config.Username, s.config.Password))
	}

	if s.config.CredentialsFile != "" {
		opts = append(opts, nats.UserCredentials(s.config.CredentialsFile))
	}

	if s.config.TLS {
		opts = append(opts, nats.Secure(&tls.Config{
			InsecureSkipVerify: s.config.TLSInsecure, //nolint:gosec // G402: user-controlled TLS config
		}))
	}

	return nats.Connect(addr, opts...)
}

func (s *Source) createStreamAsset(info *jetstream.StreamInfo) pluginsdk.Asset {
	metadata := make(map[string]interface{})

	metadata["stream_name"] = info.Config.Name
	metadata["subjects"] = strings.Join(info.Config.Subjects, ", ")
	metadata["retention_policy"] = info.Config.Retention.String()
	metadata["max_bytes"] = info.Config.MaxBytes
	metadata["max_msgs"] = info.Config.MaxMsgs
	metadata["max_age"] = info.Config.MaxAge.String()
	metadata["max_msg_size"] = int64(info.Config.MaxMsgSize)
	metadata["storage_type"] = info.Config.Storage.String()
	metadata["num_replicas"] = info.Config.Replicas
	metadata["duplicate_window"] = info.Config.Duplicates.String()
	metadata["discard_policy"] = info.Config.Discard.String()

	metadata["messages"] = info.State.Msgs
	metadata["bytes"] = info.State.Bytes
	metadata["consumer_count"] = info.State.Consumers
	metadata["first_seq"] = info.State.FirstSeq
	metadata["last_seq"] = info.State.LastSeq

	metadata["host"] = s.config.Host
	metadata["port"] = s.config.Port

	streamName := info.Config.Name
	mrnValue := s.streamMRN(streamName)

	processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

	return pluginsdk.Asset{
		Name:      &streamName,
		MRN:       &mrnValue,
		Type:      "Stream",
		Providers: []string{"NATS"},
		Metadata:  metadata,
		Tags:      processedTags,
		Sources: []pluginsdk.AssetSource{{
			Name:       "NATS",
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
}
