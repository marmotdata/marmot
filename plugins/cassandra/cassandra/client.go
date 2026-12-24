package cassandra

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	gocql "github.com/apache/cassandra-gocql-driver/v2"
	"github.com/rs/zerolog/log"
)

// queryTimeout bounds every single CQL query, like the other database
// plugins' 30 second per-query limit.
const queryTimeout = 30 * time.Second

// parseHosts normalises contact points to host:port, filling in the
// default port for entries given without one. Whitespace is trimmed and
// blank entries dropped so a stray newline in a YAML list does not become
// a host.
func parseHosts(hosts []string, defaultPort int) ([]string, error) {
	var out []string
	for _, raw := range hosts {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}

		host, port, err := net.SplitHostPort(entry)
		if err != nil {
			// No port: a bare hostname, IPv4 or bracketed IPv6 literal.
			host = strings.Trim(entry, "[]")
			port = strconv.Itoa(defaultPort)
		} else if _, err := strconv.Atoi(port); err != nil {
			return nil, fmt.Errorf("host %q: invalid port %q", entry, port)
		}
		if host == "" {
			return nil, fmt.Errorf("host %q: missing hostname", entry)
		}

		out = append(out, net.JoinHostPort(host, port))
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no hosts configured")
	}
	return out, nil
}

// clusterConfig turns the validated config into a gocql cluster config.
func clusterConfig(config *Config) *gocql.ClusterConfig {
	cluster := gocql.NewCluster(config.Hosts...)
	cluster.Port = config.Port
	cluster.ConnectTimeout = time.Duration(config.ConnectTimeoutSeconds) * time.Second
	cluster.Timeout = queryTimeout
	// LocalOne keeps schema reads working when a remote datacenter is down.
	cluster.Consistency = gocql.LocalOne
	// Read-only metadata queries need no more than one connection per node.
	cluster.NumConns = 1
	cluster.Logger = driverLogger{}
	// The plugin reads system_schema itself, so the driver caches only keyspace replication, which token-aware routing needs, rather than every table and column as its default does.
	cluster.Metadata.CacheMode = gocql.KeyspaceOnly

	if config.Username != "" {
		cluster.Authenticator = gocql.PasswordAuthenticator{
			Username: config.Username,
			Password: config.Password,
		}
	}

	if config.Datacenter != "" {
		cluster.HostFilter = gocql.DataCenterHostFilter(config.Datacenter)
		cluster.PoolConfig.HostSelectionPolicy = gocql.TokenAwareHostPolicy(gocql.DCAwareRoundRobinPolicy(config.Datacenter))
	}

	if config.SSL {
		cluster.SslOpts = &gocql.SslOptions{
			CaPath:                 config.SSLCACert,
			EnableHostVerification: !config.SSLSkipVerify,
		}
	}

	return cluster
}

// connect opens a session against the configured contact points.
func connect(config *Config) (*gocql.Session, error) {
	cluster := clusterConfig(config)
	if cluster.SslOpts != nil {
		dialer, err := newTLSDialer(cluster)
		if err != nil {
			return nil, err
		}
		cluster.HostDialer = dialer
	}

	session, err := cluster.CreateSession()
	if err != nil {
		return nil, fmt.Errorf("creating session: %w", err)
	}

	log.Debug().Strs("hosts", config.Hosts).Msg("Successfully connected to Cassandra")

	return session, nil
}

// tlsDialer connects as the driver does over TLS, but with a limit on the handshake too: the driver has none, so a node that takes the connection and never answers would be waited for without end.
type tlsDialer struct {
	timeout time.Duration
	config  *tls.Config
}

func newTLSDialer(cluster *gocql.ClusterConfig) (*tlsDialer, error) {
	config := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: !cluster.SslOpts.EnableHostVerification} //nolint:gosec // User-configured option
	if path := cluster.SslOpts.CaPath; path != "" {
		pem, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("reading CA certificate: %w", err)
		}
		config.RootCAs = x509.NewCertPool()
		if !config.RootCAs.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("reading CA certificate: no certificate in %s", path)
		}
	}
	return &tlsDialer{timeout: cluster.ConnectTimeout, config: config}, nil
}

func (d *tlsDialer) DialHost(ctx context.Context, host *gocql.HostInfo) (*gocql.DialedHost, error) {
	conn, err := (&net.Dialer{Timeout: d.timeout}).DialContext(ctx, "tcp", host.ConnectAddressAndPort())
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	return gocql.WrapTLS(ctx, conn, host.HostnameAndPort(), d.config)
}

// driverLogger routes gocql's own messages through zerolog at debug level, whatever level the driver gives them, so the host's log stays readable while driver chatter is still available when debugging a connection.
type driverLogger struct{}

func (driverLogger) Error(msg string, fields ...gocql.LogField)   { debugLog(msg, fields) }
func (driverLogger) Warning(msg string, fields ...gocql.LogField) { debugLog(msg, fields) }
func (driverLogger) Info(msg string, fields ...gocql.LogField)    { debugLog(msg, fields) }
func (driverLogger) Debug(msg string, fields ...gocql.LogField)   { debugLog(msg, fields) }

func debugLog(msg string, fields []gocql.LogField) {
	event := log.Debug()
	for _, f := range fields {
		event = event.Interface(f.Name, f.Value.Any())
	}
	event.Msg(strings.TrimSpace(msg))
}
