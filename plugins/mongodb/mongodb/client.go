package mongodb

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/readpref"
	"go.mongodb.org/mongo-driver/x/mongo/driver"
)

// clientOptions holds the connection settings. Apart from a connection URI they go to the driver as they are, so nothing in a user name or password reads as part of an address.
func (c *Config) clientOptions() *options.ClientOptions {
	if c.ConnectionURI != "" {
		return options.Client().ApplyURI(c.ConnectionURI)
	}
	opts := options.Client().SetHosts(c.hosts())
	if c.User != "" {
		opts.SetAuth(options.Credential{
			AuthSource:  c.AuthSource,
			Username:    c.User,
			Password:    c.Password,
			PasswordSet: true,
		})
	}
	if c.TLS {
		opts.SetTLSConfig(&tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: c.TLSInsecure, //nolint:gosec // G402: the user chose to skip verification
		})
	}
	return opts
}

// hosts lists the servers named by host, which may be the members of a replica set parted by commas. The port goes to those that state none.
func (c *Config) hosts() []string {
	var hosts []string
	for _, host := range strings.Split(c.Host, ",") {
		host = strings.TrimSpace(host)
		if host == "" {
			continue
		}
		if _, _, err := net.SplitHostPort(host); err != nil {
			host = net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(c.Port))
		}
		hosts = append(hosts, host)
	}
	return hosts
}

func (s *Source) connect(ctx context.Context) error {
	return login(s.config, func(config *Config) error { return s.open(ctx, config) })
}

// login opens a connection as configured. A login used to go into an address as typed, so some names and passwords were entered already escaped, such as p%40ss for p@ss. Where the server refuses a login holding an escape, it is tried once more without.
func login(config *Config, open func(*Config) error) error {
	err := open(config)
	if config.ConnectionURI != "" || !isAuthError(err) {
		return err
	}
	unescaped := *config
	if user, err := url.PathUnescape(config.User); err == nil {
		unescaped.User = user
	}
	if password, err := url.PathUnescape(config.Password); err == nil {
		unescaped.Password = password
	}
	if unescaped.User == config.User && unescaped.Password == config.Password {
		return err
	}
	return open(&unescaped)
}

// isAuthError reports whether the server refused the login. Atlas says so under the code it uses for all its own errors.
func isAuthError(err error) bool {
	var auth driver.Error
	return errors.As(err, &auth) && (auth.Code == 18 || auth.Code == 8000 && strings.HasPrefix(auth.Message, "bad auth"))
}

func (s *Source) open(ctx context.Context, config *Config) error {
	clientOptions := config.clientOptions()
	clientOptions.SetConnectTimeout(15 * time.Second)
	clientOptions.SetServerSelectionTimeout(15 * time.Second)

	timeoutCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	client, err := mongo.Connect(timeoutCtx, clientOptions)
	if err != nil {
		return fmt.Errorf("connecting to MongoDB: %w", err)
	}

	if err = client.Ping(timeoutCtx, readpref.Primary()); err != nil {
		_ = client.Disconnect(ctx)
		// A server without TLS closes the connection at the handshake, as many a broken one does, so it is asked.
		if s.config.ConnectionURI == "" && s.config.TLS && strings.Contains(err.Error(), "EOF") && s.speaksPlainText(ctx) {
			err = tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}
		}
		return fmt.Errorf("pinging MongoDB server: %w", err)
	}

	s.client = client
	return nil
}

// refusesTLS reports whether the server hangs up on a TLS handshake or answers it with something else. One that completes it or sends an alert, as for want of a client certificate, does speak TLS, and may close the connection only then.
func (s *Source) refusesTLS(ctx context.Context) bool {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(s.config.Host, strconv.Itoa(s.config.Port)))
	if err != nil {
		return false
	}
	defer conn.Close()
	// Nothing is sent over it, so whose certificate it is does not matter.
	err = tls.Client(conn, &tls.Config{ServerName: s.config.Host, InsecureSkipVerify: true}).HandshakeContext(ctx) //nolint:gosec // G402: the handshake alone, to see whether there is one
	var other tls.RecordHeaderError
	return errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET) || errors.As(err, &other)
}

// speaksPlainText reports whether the server speaks no TLS and answers a ping sent without it and without signing in. One that takes both is no such server: its trouble is another.
func (s *Source) speaksPlainText(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if !s.refusesTLS(ctx) {
		return false
	}
	client, err := mongo.Connect(ctx, options.Client().SetHosts([]string{net.JoinHostPort(s.config.Host, strconv.Itoa(s.config.Port))}).SetDirect(true).SetServerSelectionTimeout(3*time.Second))
	if err != nil {
		return false
	}
	defer func() { _ = client.Disconnect(context.WithoutCancel(ctx)) }()
	return client.Ping(ctx, readpref.Nearest()) == nil
}

func (s *Source) disconnect(ctx context.Context) {
	if s.client != nil {
		timeoutCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_ = s.client.Disconnect(timeoutCtx)
		s.client = nil
	}
}
