package proxmox

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// A home server's certificate is usually one it made itself. It is trusted by its fingerprint, which a person compares and pastes once, and the checks are never off without one.

// certificateError says that the server's certificate is not one to trust yet, with the fingerprint it showed.
type certificateError struct {
	fingerprint string
	// changed is true when the settings hold another fingerprint.
	changed bool
}

func (e *certificateError) Error() string {
	const compare = "compare it with the one Proxmox shows for this node under System, Certificates (pveproxy-ssl.pem if it is listed, else pve-ssl.pem), then paste it into the certificate fingerprint"
	if e.changed {
		return fmt.Sprintf("the certificate at this address is not the one you trusted. If you or Proxmox renewed it, %s. Its SHA-256 fingerprint is now %s", compare, e.fingerprint)
	}
	return fmt.Sprintf("Marmot can't tell by itself that this is your Proxmox, because its certificate is self-made or for another name, which is normal at home. Its SHA-256 fingerprint is %s. To trust it, %s", e.fingerprint, compare)
}

// tlsConfig checks certificates the usual way, or against the one fingerprint when there is one.
func tlsConfig(serverName, fingerprint string) *tls.Config {
	conf := &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12}
	if fingerprint != "" {
		// The usual checks give way to a stricter one: exactly this certificate, also on a resumed connection, before anything is sent.
		conf.InsecureSkipVerify = true //nolint:gosec // G402: VerifyConnection pins the certificate
		conf.VerifyConnection = func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 {
				return errors.New("the server showed no certificate")
			}
			if got := fingerprintOf(state.PeerCertificates[0]); got != fingerprint {
				return &certificateError{fingerprint: got, changed: true}
			}
			return nil
		}
	}
	return conf
}

// certificateProblem turns a failed check into one that shows the fingerprint, and returns nil for any other error.
func certificateProblem(err error) error {
	var known *certificateError
	if errors.As(err, &known) {
		return known
	}
	var failed *tls.CertificateVerificationError
	if errors.As(err, &failed) && len(failed.UnverifiedCertificates) > 0 {
		return &certificateError{fingerprint: fingerprintOf(failed.UnverifiedCertificates[0])}
	}
	return nil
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
