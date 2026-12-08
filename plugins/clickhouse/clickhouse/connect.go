package clickhouse

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	protocolNative = "native"
	protocolHTTP   = "http"
)

// ClickHouse's standard ports, used for defaults and to catch a port that belongs to the other protocol.
const (
	portNative       = 9000
	portNativeSecure = 9440
	portHTTP         = 8123
	portHTTPS        = 8443
)

// defaultPort is the port a config without one connects to: the protocol's TLS port while secure is on, which it is by default, and its plaintext port when secure is off.
func defaultPort(protocol string, secure bool) int {
	switch {
	case protocol == protocolHTTP && secure:
		return portHTTPS
	case protocol == protocolHTTP:
		return portHTTP
	case secure:
		return portNativeSecure
	default:
		return portNative
	}
}

// checkConnection catches connection settings that cannot work together and says how to fix them in plain words, before anything dials ClickHouse.
func checkConnection(c *Config) error {
	var errs []pluginsdk.ValidationError
	add := func(field, msg string) {
		errs = append(errs, pluginsdk.ValidationError{Field: field, Message: msg})
	}

	switch c.Protocol {
	case protocolNative, protocolHTTP:
	default:
		add("protocol", fmt.Sprintf("protocol must be native or http, not %q", c.Protocol))
	}

	switch {
	case c.CertFile != "" && c.KeyFile == "":
		add("key_file", "cert_file and key_file go together, so set key_file to the client certificate's private key")
	case c.KeyFile != "" && c.CertFile == "":
		add("cert_file", "cert_file and key_file go together, so set cert_file to the client certificate")
	}

	if !c.Secure {
		for _, f := range []struct{ name, value string }{
			{"ca_file", c.CAFile}, {"cert_file", c.CertFile}, {"key_file", c.KeyFile}, {"server_name", c.ServerName},
		} {
			if f.value != "" {
				add(f.name, f.name+" only applies over TLS, so turn secure on")
			}
		}
	}

	switch c.Protocol {
	case protocolHTTP:
		switch {
		case c.Port == portNative || c.Port == portNativeSecure:
			add("port", fmt.Sprintf("port %d is ClickHouse's native port, but the http protocol needs the HTTP port, usually 8443 with secure on or 8123 without", c.Port))
		case c.Port == portHTTP && c.Secure:
			add("port", "port 8123 is ClickHouse's plain HTTP port, so with secure on use the HTTPS port, usually 8443, or turn secure off")
		case c.Port == portHTTPS && !c.Secure:
			add("port", "port 8443 is ClickHouse's HTTPS port, so turn secure on or use the plain HTTP port 8123")
		}
	case protocolNative:
		if c.Port == portHTTP || c.Port == portHTTPS {
			add("port", fmt.Sprintf("port %d is ClickHouse's HTTP port, so set protocol to http or use the native port, usually 9440 with secure on or 9000 without", c.Port))
		}
	}

	if len(errs) > 0 {
		return pluginsdk.ValidationErrors{Errors: errs}
	}
	return nil
}

// tlsConfig builds the TLS settings for a secure connection, or nil when secure is off. The CA is read here, as the connection opens, and the client certificate is read from disk again on every TLS handshake, so a certificate cert-manager renews is used by the next connection without restarting Marmot.
func tlsConfig(c *Config) (*tls.Config, error) {
	if !c.Secure {
		return nil, nil
	}
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: c.ServerName,
	}

	if c.CAFile != "" {
		pem, err := os.ReadFile(c.CAFile)
		if err != nil {
			return nil, fmt.Errorf("reading ca_file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("ca_file %s holds no PEM certificate", c.CAFile)
		}
		cfg.RootCAs = pool
	}

	if c.CertFile != "" {
		certFile, keyFile := c.CertFile, c.KeyFile
		// Loading once up front turns a wrong path or a mismatched pair into a clear error instead of a failed handshake.
		if _, err := loadClientCert(certFile, keyFile); err != nil {
			return nil, err
		}
		cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			return loadClientCert(certFile, keyFile)
		}
	}
	return cfg, nil
}

func loadClientCert(certFile, keyFile string) (*tls.Certificate, error) {
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("loading the client certificate from cert_file and key_file: %w", err)
	}
	return &cert, nil
}

// fileStamp describes the TLS files as they are on disk now, so a cached query connection is replaced once a renewal changes any of them.
func fileStamp(c *Config) string {
	var stamp string
	for _, path := range []string{c.CAFile, c.CertFile, c.KeyFile} {
		if path == "" {
			continue
		}
		if info, err := os.Stat(path); err == nil {
			stamp += path + "@" + strconv.FormatInt(info.ModTime().UnixNano(), 10) + "/" + strconv.FormatInt(info.Size(), 10) + ";"
		}
	}
	return stamp
}

// openConn opens a connection for the config, checks it answers, and works out which per-query settings this user may send.
func openConn(ctx context.Context, c *Config) (clickhouse.Conn, settingsAllowance, error) {
	tlsCfg, err := tlsConfig(c)
	if err != nil {
		return nil, settingsAllowance{}, err
	}

	protocol := clickhouse.Native
	if c.Protocol == protocolHTTP {
		protocol = clickhouse.HTTP
	}
	filter := &httpSettingsFilter{}

	conn, err := clickhouse.Open(&clickhouse.Options{
		Protocol: protocol,
		Addr:     []string{net.JoinHostPort(c.Host, strconv.Itoa(c.Port))},
		Auth: clickhouse.Auth{
			Database: c.Database,
			Username: c.User,
			Password: c.Password,
		},
		TLS:             tlsCfg,
		DialTimeout:     10 * time.Second,
		MaxOpenConns:    5,
		MaxIdleConns:    2,
		ConnMaxLifetime: 2 * time.Minute,
		TransportFunc: func(t *http.Transport) (http.RoundTripper, error) {
			filter.next = t
			return filter, nil
		},
	})
	if err != nil {
		return nil, settingsAllowance{}, fmt.Errorf("opening connection: %w", err)
	}

	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Over HTTP a ping is a query, and the probe below has not yet found out whether this user may set max_execution_time.
	err = conn.Ping(withoutDeadline{checkCtx})
	if name, ok := refusedSetting(err); ok && name == "max_execution_time" && protocol == clickhouse.HTTP {
		filter.strip.Store(true)
		err = conn.Ping(withoutDeadline{checkCtx})
	}
	if err != nil {
		_ = conn.Close()
		return nil, settingsAllowance{}, fmt.Errorf("pinging ClickHouse: %w", err)
	}
	allow, err := probeSettings(checkCtx, conn)
	if err != nil {
		_ = conn.Close()
		return nil, settingsAllowance{}, err
	}
	filter.strip.Store(!allow.limits)
	return conn, allow, nil
}

// settingsAllowance is which of Marmot's per-query settings the connecting user's profile lets it send. A profile that is already readonly refuses some of them: readonly=1 refuses any setting change except setting readonly to 1 again, and readonly=2 refuses any change to readonly itself.
type settingsAllowance struct {
	readonly bool
	limits   bool
}

// readonlyRefusal is how ClickHouse words its refusal to change a setting for a user whose profile is already readonly.
var readonlyRefusal = regexp.MustCompile(`Cannot modify '([^']+)' setting in readonly mode`)

// errCodeReadonly is ClickHouse's READONLY error code.
const errCodeReadonly = 164

// refusedSetting returns the setting a READONLY error names, and false for any other error.
func refusedSetting(err error) (string, bool) {
	if err == nil {
		return "", false
	}
	var ex *clickhouse.Exception
	if errors.As(err, &ex) && ex.Code != errCodeReadonly {
		return "", false
	}
	m := readonlyRefusal.FindStringSubmatch(err.Error())
	if m == nil {
		return "", false
	}
	return m[1], true
}

// probeSettings runs SELECT 1 with every per-query setting Marmot sends and drops whichever the server refuses for being in readonly mode, so a user whose profile is readonly works without a failed query and a retry each time. It only ever drops a setting because the server said it is already readonly, so the server still refuses writes either way.
func probeSettings(ctx context.Context, conn clickhouse.Conn) (settingsAllowance, error) {
	allow := settingsAllowance{readonly: true, limits: true}
	for range 3 {
		err := conn.Exec(allow.apply(ctx, true, 1), "SELECT 1")
		if err == nil {
			return allow, nil
		}
		name, ok := refusedSetting(err)
		if !ok {
			return allow, fmt.Errorf("checking the connection: %w", err)
		}
		if name == "readonly" {
			allow.readonly = false
		} else {
			allow.limits = false
		}
		log.Debug().Str("setting", name).Msg("ClickHouse user's profile is already readonly, so Marmot leaves that setting to the profile")
	}
	return allow, errors.New("checking the connection: ClickHouse refused every per-query setting Marmot sends")
}

// apply returns ctx carrying the per-query settings the user may send. readOnly asks for readonly=1, which makes ClickHouse refuse writes, DDL and setting changes server-side; max_result_rows with result_overflow_mode=break stops the server once maxRows is reached rather than raising an error, backing up the limit the caller applies as it streams rows.
//
// The returned context never shows its deadline to clickhouse-go, which would otherwise overwrite max_execution_time with the time left plus five seconds: a ten minute discovery would ask for 605, past what a profile that caps the setting allows. The query still stops at the deadline, since Done closes then.
func (a settingsAllowance) apply(ctx context.Context, readOnly bool, maxRows int64) context.Context {
	settings := a.settings(ctx, readOnly, maxRows, time.Now())
	ctx = withoutDeadline{ctx}
	if len(settings) == 0 {
		return ctx
	}
	return clickhouse.Context(ctx, clickhouse.WithSettings(settings))
}

// settings is what apply sends for ctx at now. max_execution_time is queryExecutionTimeoutSeconds, or less when ctx's deadline comes sooner, so a short deadline still holds on the server.
func (a settingsAllowance) settings(ctx context.Context, readOnly bool, maxRows int64, now time.Time) clickhouse.Settings {
	settings := clickhouse.Settings{}
	if readOnly && a.readonly {
		settings["readonly"] = 1
	}
	if a.limits {
		limit := queryExecutionTimeoutSeconds
		if deadline, ok := ctx.Deadline(); ok {
			if left := int(math.Ceil(deadline.Sub(now).Seconds())); left < limit {
				limit = max(left, 1)
			}
		}
		settings["max_execution_time"] = limit
		if maxRows > 0 {
			settings["max_result_rows"] = maxRows
			settings["result_overflow_mode"] = "break"
		}
	}
	return settings
}

// httpSettingsFilter drops max_execution_time from HTTP requests once the user's profile is known to refuse it. clickhouse-go adds that setting to the handshake query it runs on every new HTTP connection, worked out from the dial timeout, and a readonly=1 profile refuses the whole request because of it.
type httpSettingsFilter struct {
	next  http.RoundTripper
	strip atomic.Bool
}

func (f *httpSettingsFilter) RoundTrip(req *http.Request) (*http.Response, error) {
	if f.strip.Load() {
		if q := req.URL.Query(); q.Has("max_execution_time") {
			q.Del("max_execution_time")
			req = req.Clone(req.Context())
			req.URL.RawQuery = q.Encode()
		}
	}
	return f.next.RoundTrip(req)
}

// withoutDeadline keeps a context's cancellation but hides its deadline, because clickhouse-go turns any deadline into a max_execution_time setting, which a readonly=1 profile refuses and a profile capping the setting refuses when it is over the cap. The query still stops when the deadline passes, since Done closes then.
type withoutDeadline struct{ context.Context }

func (withoutDeadline) Deadline() (time.Time, bool) { return time.Time{}, false }
