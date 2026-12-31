package config

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"os"
	"strings"
)

// TLSConfig holds TLS configuration for connecting to services with custom certificates.
type TLSConfig struct {
	InsecureSkipVerify bool   `mapstructure:"insecure_skip_verify"`
	MinVersion         string `mapstructure:"min_version"`
	CACertPath         string `mapstructure:"ca_cert_path"`
	CertPath           string `mapstructure:"cert_path"`
	KeyPath            string `mapstructure:"key_path"`
}

func parseTLSMinVersion(version string) (uint16, error) {
	switch strings.TrimSpace(version) {
	case "", "1.2":
		return tls.VersionTLS12, nil
	case "1.3":
		return tls.VersionTLS13, nil
	default:
		return 0, fmt.Errorf("invalid TLS min_version %q: use \"1.2\" or \"1.3\"", version)
	}
}

// ToTLSConfig builds a *crypto/tls.Config from the struct fields.
func (t *TLSConfig) ToTLSConfig() (*tls.Config, error) {
	if t == nil {
		return nil, nil
	}

	minVersion, err := parseTLSMinVersion(t.MinVersion)
	if err != nil {
		return nil, err
	}

	tlsCfg := &tls.Config{
		MinVersion:         minVersion,           //nolint:gosec // G402: validated to TLS 1.2 or 1.3 by parseTLSMinVersion
		InsecureSkipVerify: t.InsecureSkipVerify, //nolint:gosec // G402: user-controlled TLS config
	}

	if t.CACertPath != "" {
		caCert, err := os.ReadFile(t.CACertPath)
		if err != nil {
			return nil, fmt.Errorf("reading CA cert %s: %w", t.CACertPath, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caCert) {
			return nil, fmt.Errorf("failed to parse CA cert from %s", t.CACertPath)
		}
		tlsCfg.RootCAs = pool
	}

	if t.CertPath != "" && t.KeyPath != "" {
		cert, err := tls.LoadX509KeyPair(t.CertPath, t.KeyPath)
		if err != nil {
			return nil, fmt.Errorf("loading client cert/key: %w", err)
		}
		tlsCfg.Certificates = []tls.Certificate{cert}
	}

	return tlsCfg, nil
}

// ServerTLSConfig holds the certificate Marmot serves HTTPS with and the CA that enables mutual TLS. It has no skip-verify option as a server does not verify its own certificate.
type ServerTLSConfig struct {
	MinVersion string `mapstructure:"min_version"`
	CACertPath string `mapstructure:"ca_cert_path"`
	CertPath   string `mapstructure:"cert_path"`
	KeyPath    string `mapstructure:"key_path"`
}

// ToServerTLSConfig builds a *crypto/tls.Config suitable for an HTTP server.
// CertPath/KeyPath provide the server's own certificate.
// CACertPath, if set, enables mutual TLS by requiring and verifying client certificates.
func (t *ServerTLSConfig) ToServerTLSConfig() (*tls.Config, error) {
	if t == nil {
		return nil, nil
	}

	minVersion, err := parseTLSMinVersion(t.MinVersion)
	if err != nil {
		return nil, err
	}

	cert, err := tls.LoadX509KeyPair(t.CertPath, t.KeyPath)
	if err != nil {
		return nil, fmt.Errorf("loading server cert/key: %w", err)
	}

	tlsCfg := &tls.Config{
		MinVersion:   minVersion, //nolint:gosec // G402: validated to TLS 1.2 or 1.3 by parseTLSMinVersion
		Certificates: []tls.Certificate{cert},
	}

	if t.CACertPath != "" {
		caCert, err := os.ReadFile(t.CACertPath)
		if err != nil {
			return nil, fmt.Errorf("reading CA cert %s: %w", t.CACertPath, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caCert) {
			return nil, fmt.Errorf("failed to parse CA cert from %s", t.CACertPath)
		}
		tlsCfg.ClientCAs = pool
		tlsCfg.ClientAuth = tls.RequireAndVerifyClientCert
	}

	return tlsCfg, nil
}

// HTTPClient builds an *http.Client configured with the TLS settings.
// Returns nil, nil when the receiver is nil (callers should use the default client).
func (t *TLSConfig) HTTPClient() (*http.Client, error) {
	if t == nil {
		return nil, nil
	}

	tlsCfg, err := t.ToTLSConfig()
	if err != nil {
		return nil, err
	}

	return &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: tlsCfg,
		},
	}, nil
}
