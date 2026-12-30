// Package redis discovers databases from Redis instances.
package redis

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/redis/go-redis/v9"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "redis",
		MarmotVersion: ">=0.13.0",
		Name:          "Redis",
		Description:   "Discover databases from Redis instances",
		Icon:          "redis",
		Category:      "database",
		Status:        "experimental",
		Features:      []string{"Assets"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(RedisDatabaseFields{}, "Database",
				"RedisDatabaseFields defines metadata fields for Redis databases"),
		},
	}
}

// Config for Redis plugin
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	// Connection options
	Host        string `json:"host" description:"Redis server hostname or IP address" validate:"required"`
	Port        int    `json:"port,omitempty" description:"Redis server port" default:"6379" validate:"omitempty,min=1,max=65535"`
	Password    string `json:"password,omitempty" description:"Password for authentication" sensitive:"true"`
	Username    string `json:"username,omitempty" description:"Username for ACL authentication"`
	DB          int    `json:"db,omitempty" description:"Default database number" default:"0" validate:"omitempty,min=0,max=15"`
	TLS         bool   `json:"tls,omitempty" group:"Authentication" description:"Enable TLS connection" default:"true"`
	TLSInsecure bool   `json:"tls_insecure,omitempty" group:"Authentication" label:"TLS Insecure" description:"Skip TLS certificate verification"`

	// Discovery options
	DiscoverAllDatabases bool `json:"discover_all_databases" group:"Discovery" description:"Discover all databases with keys (db0-db15)" default:"true"`
}

// Example configuration for the plugin
var _ = `
host: "localhost"
port: 6379
password: "secret"
discover_all_databases: true
filter:
  include:
    - "^db[0-3]$"
tags:
  - "redis"
  - "cache"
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
		config.Port = 6379
	}

	// Bools documented as true default to true only when their key is absent, since Go's zero value cannot tell unset from false.
	if _, ok := rawConfig["discover_all_databases"]; !ok {
		config.DiscoverAllDatabases = true
	}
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
	// Discover takes its config from Validate so the documented defaults apply here too.
	if _, err := s.Validate(pluginConfig); err != nil {
		return nil, err
	}

	client, err := s.createClient()
	if err != nil {
		return nil, fmt.Errorf("creating Redis client: %w", err)
	}
	defer client.Close()

	// Ping to verify connection
	if err := s.ping(ctx, client); err != nil {
		return nil, fmt.Errorf("connecting to Redis: %w", err)
	}

	// Get server info
	infoResult, err := client.Info(ctx).Result()
	if err != nil {
		return nil, fmt.Errorf("getting Redis INFO: %w", err)
	}

	serverInfo := parseInfoSection(infoResult, "Server")
	memoryInfo := parseInfoSection(infoResult, "Memory")
	replicationInfo := parseInfoSection(infoResult, "Replication")
	keyspaceInfo := parseInfoSection(infoResult, "Keyspace")

	var assets []pluginsdk.Asset
	var lineages []pluginsdk.LineageEdge

	host := s.config.Host
	port := s.config.Port

	if s.config.DiscoverAllDatabases {
		// Discover databases from keyspace info
		for dbName, dbStats := range keyspaceInfo {
			if !strings.HasPrefix(dbName, "db") {
				continue
			}

			keyspace := parseKeyspaceEntry(dbStats)
			a := s.createDatabaseAsset(host, port, dbName, keyspace, serverInfo, memoryInfo, replicationInfo)
			assets = append(assets, a)
		}
	} else {
		// Only discover the configured database
		dbName := fmt.Sprintf("db%d", s.config.DB)
		dbStats, exists := keyspaceInfo[dbName]
		keyspace := make(map[string]string)
		if exists {
			keyspace = parseKeyspaceEntry(dbStats)
		}
		a := s.createDatabaseAsset(host, port, dbName, keyspace, serverInfo, memoryInfo, replicationInfo)
		assets = append(assets, a)
	}

	return &pluginsdk.DiscoveryResult{
		Assets:  assets,
		Lineage: lineages,
		ZoneBindings: []pluginsdk.ZoneBinding{{
			Provider: "Redis",
			Host:     strings.ToLower(net.JoinHostPort(host, strconv.Itoa(port))),
			Zone:     s.config.Zone,
		}},
	}, nil
}

// firstWait is how long a server that is sent TLS may stay silent before it is asked whether it speaks plain text.
const firstWait = 6 * time.Second

// ping waits for the server to answer. One without TLS keeps silent when it is sent a handshake, which looks the same as a slow one until it is asked in plain text.
func (s *Source) ping(ctx context.Context, client *redis.Client) error {
	if !s.config.TLS {
		return client.Ping(ctx).Err()
	}
	first, cancel := context.WithTimeout(ctx, firstWait)
	err := client.Ping(first).Err()
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		return err
	}
	if s.speaksPlainText(ctx) {
		return tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}
	}
	return client.Ping(ctx).Err()
}

// speaksPlainText reports whether the server answers a Redis command sent without TLS. The command holds nothing secret.
func (s *Source) speaksPlainText(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(s.config.Host, strconv.Itoa(s.config.Port)))
	if err != nil {
		return false
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return false
	}
	if _, err := conn.Write([]byte("PING\r\n")); err != nil {
		return false
	}
	answer := make([]byte, 5)
	if _, err := io.ReadFull(conn, answer); err != nil {
		return false
	}
	return string(answer) == "+PONG" || string(answer) == "-NOAU" || string(answer) == "-DENI"
}

func (s *Source) createClient() (*redis.Client, error) {
	opts := &redis.Options{
		Addr:     fmt.Sprintf("%s:%d", s.config.Host, s.config.Port),
		Password: s.config.Password,
		Username: s.config.Username,
		DB:       s.config.DB,
	}

	if s.config.TLS {
		opts.TLSConfig = &tls.Config{
			InsecureSkipVerify: s.config.TLSInsecure, //nolint:gosec // G402: user-controlled TLS config
		}
	}

	return redis.NewClient(opts), nil
}

func parseInfoSection(info string, section string) map[string]string {
	result := make(map[string]string)
	inSection := false

	for _, line := range strings.Split(info, "\n") {
		line = strings.TrimSpace(line)

		if line == "" {
			if inSection {
				break
			}
			continue
		}

		if strings.HasPrefix(line, "# "+section) {
			inSection = true
			continue
		}

		if inSection {
			if strings.HasPrefix(line, "#") {
				break
			}
			parts := strings.SplitN(line, ":", 2)
			if len(parts) == 2 {
				result[parts[0]] = parts[1]
			}
		}
	}

	return result
}

func parseKeyspaceEntry(entry string) map[string]string {
	result := make(map[string]string)
	for _, pair := range strings.Split(entry, ",") {
		kv := strings.SplitN(pair, "=", 2)
		if len(kv) == 2 {
			result[kv[0]] = kv[1]
		}
	}
	return result
}

// createDatabaseAsset describes one logical database with facts that change only when the server's configuration or data does; live figures such as uptime, connected clients, used memory and the average TTL, which counts down between runs, are left out so an unchanged server is not rewritten on every run.
func (s *Source) createDatabaseAsset(host string, port int, dbName string, keyspace map[string]string, serverInfo, memoryInfo, replicationInfo map[string]string) pluginsdk.Asset {
	metadata := make(map[string]interface{})
	metadata["host"] = host
	metadata["port"] = port
	metadata["database"] = dbName

	if v, ok := serverInfo["redis_version"]; ok {
		metadata["redis_version"] = v
	}
	if v, ok := replicationInfo["role"]; ok {
		metadata["role"] = v
	}
	if v, ok := memoryInfo["maxmemory_policy"]; ok {
		metadata["maxmemory_policy"] = v
	}

	if v, ok := keyspace["keys"]; ok {
		if count, err := strconv.ParseInt(v, 10, 64); err == nil {
			metadata["key_count"] = count
		}
	}
	if v, ok := keyspace["expires"]; ok {
		if count, err := strconv.ParseInt(v, 10, 64); err == nil {
			metadata["expires_count"] = count
		}
	}

	// A Redis server has no name of its own, so the zone option is what tells two servers apart; earlier releases put host:port into the name instead.
	mrnValue := s.config.AssetMRN("Database", "Redis", dbName)
	previousMRN := mrn.New("Database", "Redis", fmt.Sprintf("%s:%d-%s", host, port, dbName))

	processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

	return pluginsdk.Asset{
		Name:         &dbName,
		MRN:          &mrnValue,
		Type:         "Database",
		Providers:    []string{"Redis"},
		PreviousMRNs: []string{previousMRN},
		Metadata:     metadata,
		Tags:         processedTags,
		Sources: []pluginsdk.AssetSource{{
			Name:       "Redis",
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
}
