// Package hostidentity reports the identities the Marmot process can sign in
// to sources with, so a source can sign in without a secret someone has to
// create and rotate: Marmot's own identity, which its issuer mints wherever
// it runs, and the service account of the Kubernetes cluster it runs in. A plugin names the identity it accepts in its sign-in
// methods; this package says which of them this server can offer.
package hostidentity

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
)

// Identity names, matching pluginsdk.SignInMethod.Identity.
const (
	// Marmot is Marmot's own identity: tokens its workload identity issuer
	// mints for each call (pluginsdk.SignInIdentityMarmot).
	Marmot     = "marmot"
	Kubernetes = "kubernetes"
)

// kubernetesTokenFile is where Kubernetes mounts a pod's service account
// token, which client-go's in-cluster config reads.
const kubernetesTokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token" //nolint:gosec // a well-known path, not a credential

// maxTokenBytes bounds a token file read; a service account token is a few
// kilobytes.
const maxTokenBytes = 64 << 10

// Identity is one identity this server holds.
type Identity struct {
	// Name is the identity a plugin's sign-in method asks for.
	Name string `json:"name"`
	// Issuer and JWKSURL are, for Marmot's own identity, the issuer URL a
	// system trusts and where it publishes the keys its tokens verify with.
	Issuer  string `json:"issuer,omitempty"`
	JWKSURL string `json:"jwks_url,omitempty"`
} // @name HostIdentity

// Detector finds the identities this server holds.
type Detector struct {
	// Issuer and JWKSURL are Marmot's workload identity issuer and key set
	// URL, or empty when the server has no issuer and so cannot mint.
	Issuer, JWKSURL string
	// Getenv and Open stand in for the process environment and file system
	// in tests; nil uses the real ones.
	Getenv func(string) string
	Open   func(string) (io.ReadCloser, error)
}

// Detect lists the identities held now. The token file is checked on every
// call, so one mounted or removed after start-up is noticed.
func (d Detector) Detect() []Identity {
	identities := []Identity{}
	if d.Issuer != "" {
		identities = append(identities, Identity{Name: Marmot, Issuer: d.Issuer, JWKSURL: d.JWKSURL})
	}
	// client-go's in-cluster config needs both: the API server's address
	// from the environment and the mounted token.
	if d.getenv("KUBERNETES_SERVICE_HOST") != "" {
		if _, err := d.readToken(kubernetesTokenFile); err == nil {
			identities = append(identities, Identity{Name: Kubernetes})
		}
	}
	return identities
}

func (d Detector) getenv(key string) string {
	if d.Getenv != nil {
		return d.Getenv(key)
	}
	return os.Getenv(key)
}

// readToken reads a token file, refusing an empty one: a token not yet
// written cannot sign anyone in.
func (d Detector) readToken(path string) (string, error) {
	open := d.Open
	if open == nil {
		open = func(p string) (io.ReadCloser, error) { return os.Open(p) } //nolint:gosec // a fixed path, not request input
	}
	f, err := open(path)
	if err != nil {
		return "", fmt.Errorf("opening token file: %w", err)
	}
	defer func() { _ = f.Close() }() // read only; a close error loses nothing
	data, err := io.ReadAll(io.LimitReader(f, maxTokenBytes))
	if err != nil {
		return "", fmt.Errorf("reading token file: %w", err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", fs.ErrNotExist
	}
	return token, nil
}
