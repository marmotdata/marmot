package truenas

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// This file goes once the plugin builds against the first plugin-sdk that has CertificateTrust, whose names and behaviour it follows.

type certificateTrust struct{ product, where, fingerprint string }

// certificateError says that the server's certificate is not trusted, with the fingerprint it showed.
type certificateError struct {
	message, fingerprint string
	changed              bool
}

func (e *certificateError) Error() string { return e.message }

// tlsConfig accepts exactly the trusted certificate, or without one only what passes the usual checks. Nothing is sent to a server that is not accepted.
func (c certificateTrust) tlsConfig() *tls.Config {
	conf := &tls.Config{MinVersion: tls.VersionTLS12}
	if c.fingerprint == "" {
		return conf
	}
	conf.InsecureSkipVerify = true //nolint:gosec // G402: VerifyConnection pins the certificate
	conf.VerifyConnection = func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 {
			return errors.New("the server showed no certificate")
		}
		if got := fingerprintOf(state.PeerCertificates[0]); got != c.fingerprint {
			return c.refuse(got, true)
		}
		return nil
	}
	return conf
}

// explain returns a certificateError when err comes from a certificate that is not trusted, and err itself otherwise.
func (c certificateTrust) explain(err error) error {
	var known *certificateError
	if errors.As(err, &known) {
		return known
	}
	var failed *tls.CertificateVerificationError
	if errors.As(err, &failed) && len(failed.UnverifiedCertificates) > 0 {
		return c.refuse(fingerprintOf(failed.UnverifiedCertificates[0]), false)
	}
	return err
}

func (c certificateTrust) refuse(fingerprint string, changed bool) *certificateError {
	message := fmt.Sprintf("Marmot can't tell by itself that this is your %s, because its certificate is self-made, expired or for another name. That is normal at home. Its SHA-256 fingerprint is %s. To trust it, compare it with %s, and if they match enter it as the certificate fingerprint", c.product, fingerprint, c.where)
	if changed {
		message = fmt.Sprintf("the certificate at this address is not the one you trusted, so Marmot stopped before it sent anything. Your %s may have a new one, or something else may be answering in its place. The new SHA-256 fingerprint is %s. Compare it with %s, and only if they match enter it as the certificate fingerprint", c.product, fingerprint, c.where)
	}
	return &certificateError{message: message, fingerprint: fingerprint, changed: changed}
}

func fingerprintOf(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return formatFingerprint(sum[:])
}

func formatFingerprint(sum []byte) string {
	pairs := make([]string, len(sum))
	for i, b := range sum {
		pairs[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(pairs, ":")
}

// parseFingerprint accepts the forms people copy: with or without colons, in either case and with the label openssl prints before it.
func parseFingerprint(text string) (string, error) {
	if i := strings.LastIndex(text, "="); i >= 0 {
		text = text[i+1:]
	}
	raw, err := hex.DecodeString(strings.NewReplacer(":", "", " ", "", "\t", "", "\n", "", "\r", "").Replace(text))
	switch {
	case err == nil && len(raw) == sha256.Size:
		return formatFingerprint(raw), nil
	case err == nil && len(raw) == 20:
		return "", errors.New("this is a SHA-1 fingerprint, and the SHA-256 one is needed")
	}
	return "", errors.New("a SHA-256 fingerprint is 64 characters from 0 to 9 and A to F, usually with colons between pairs")
}
