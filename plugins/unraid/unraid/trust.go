package unraid

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// This file stands in for CertificateTrust of the plugin SDK until a release has it, and goes then. It is used in the same way.

// certificateTrust accepts a certificate no authority vouches for by its fingerprint, which a person compares once. Without one the usual checks stay on.
type certificateTrust struct{ fingerprint string }

// certificateWhere says where a person finds the fingerprint on the server itself.
const certificateWhere = "the one this command shows in Unraid's terminal: for f in /boot/config/ssl/certs/*_unraid_bundle.pem; do openssl x509 -noout -fingerprint -sha256 -in \"$f\"; done"

type certificateError struct{ message string }

func (e *certificateError) Error() string { return e.message }

func (c certificateTrust) tlsConfig() *tls.Config {
	conf := &tls.Config{MinVersion: tls.VersionTLS12}
	if c.fingerprint == "" {
		return conf
	}
	// The usual checks give way to a stricter one, which also runs on a resumed connection and before anything is sent.
	conf.InsecureSkipVerify = true //nolint:gosec // G402: VerifyConnection pins the certificate
	conf.VerifyConnection = func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 {
			return errors.New("the server showed no certificate")
		}
		if got := fingerprintOf(state.PeerCertificates[0]); got != c.fingerprint {
			return &certificateError{fmt.Sprintf("the certificate at this address is not the one you trusted, so Marmot stopped before it sent anything. Your Unraid may have a new one, or something else may be answering in its place. The new SHA-256 fingerprint is %s. Compare it with %s, and only if they match enter it as the certificate fingerprint", got, certificateWhere)}
		}
		return nil
	}
	return conf
}

// explain returns an error that shows the fingerprint when err comes from a certificate that is not trusted, and err itself otherwise.
func (c certificateTrust) explain(err error) error {
	var known *certificateError
	if errors.As(err, &known) {
		return known
	}
	var failed *tls.CertificateVerificationError
	if errors.As(err, &failed) && len(failed.UnverifiedCertificates) > 0 {
		return &certificateError{fmt.Sprintf("Marmot can't tell by itself that this is your Unraid, because its certificate is self-made, expired or for another name. That is normal at home. Its SHA-256 fingerprint is %s. To trust it, compare it with %s, and if they match enter it as the certificate fingerprint", fingerprintOf(failed.UnverifiedCertificates[0]), certificateWhere)}
	}
	return err
}

func fingerprintOf(cert *x509.Certificate) string {
	return formatFingerprint(sha256.Sum256(cert.Raw))
}

func formatFingerprint(sum [sha256.Size]byte) string {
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
		return formatFingerprint([sha256.Size]byte(raw)), nil
	case err == nil && len(raw) == 20:
		return "", errors.New("this is a SHA-1 fingerprint, and the SHA-256 one is needed")
	}
	return "", errors.New("a SHA-256 fingerprint is 64 characters from 0 to 9 and A to F, usually with colons between pairs")
}
