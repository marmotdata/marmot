package localrunner

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

const (
	enrolPath = "/api/v1/query/serve/enrol"
	// maxEnrolBytes bounds an enrolment, which holds up to a hundred sources' manifests.
	maxEnrolBytes = 32 << 20
	apiKeyHeader  = "X-API-Key" //nolint:gosec // G101: a header's name
)

// enrolServer is the one endpoint the local runner calls. It listens on loopback with a certificate made for it alone, whose hash the child is given, so the credential in the request reaches this process and no other user's that took the port.
type enrolServer struct {
	listener net.Listener
	server   *http.Server
	certSum  []byte
}

// startEnrolServer serves enrol to whoever holds a key validate accepts.
func startEnrolServer(validate func(ctx context.Context, key string) (*serviceaccount.ServiceAccount, error), enrol func(ctx context.Context, principal auth.Principal, credential auth.Credential, in pluginserve.EnrolInput) (*pluginserve.EnrolResult, error)) (*enrolServer, error) {
	cert, err := loopbackCertificate()
	if err != nil {
		return nil, fmt.Errorf("making the local runner's enrolment certificate: %w", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listening for the local runner: %w", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+enrolPath, func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get(apiKeyHeader)
		sa, err := validate(r.Context(), key)
		if err != nil {
			if !errors.Is(err, serviceaccount.ErrKeyNotFound) && !errors.Is(err, serviceaccount.ErrNotFound) {
				log.Error().Err(err).Msg("Could not check the local runner's credential")
			}
			http.Error(w, "not the local runner", http.StatusUnauthorized)
			return
		}
		var in pluginserve.EnrolInput
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxEnrolBytes)).Decode(&in); err != nil {
			http.Error(w, "the enrolment does not decode", http.StatusBadRequest)
			return
		}
		res, err := enrol(r.Context(), principalOf(sa), auth.Credential{Type: auth.CredentialServiceAccountAPIKey, Lookup: serviceaccount.APIKeyLookup(key)}, in)
		switch {
		case errors.Is(err, pluginserve.ErrForbidden):
			http.Error(w, err.Error(), http.StatusForbidden)
		case errors.Is(err, pluginserve.ErrInvalidEnrolment):
			http.Error(w, err.Error(), http.StatusBadRequest)
		case err != nil:
			log.Error().Err(err).Msg("Could not enrol the local runner")
			http.Error(w, "Marmot could not enrol the local runner; its log says why", http.StatusInternalServerError)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(w).Encode(res)
		}
	})
	s := &enrolServer{
		listener: listener,
		server:   &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second},
	}
	sum := sha256.Sum256(cert.Certificate[0])
	s.certSum = sum[:]
	tlsListener := tls.NewListener(listener, &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{*cert}})
	// Unguarded: net/http ends the panics of its requests
	go func() { _ = s.server.Serve(tlsListener) }()
	return s, nil
}

func (s *enrolServer) url() string { return "https://" + s.listener.Addr().String() + enrolPath }

func (s *enrolServer) stop() { _ = s.server.Close() }

// principalOf is the account with the permissions its roles give it.
func principalOf(sa *serviceaccount.ServiceAccount) auth.Principal {
	var roles, perms []string
	for _, r := range sa.Roles {
		roles = append(roles, r.Name)
		for _, p := range r.Permissions {
			perms = append(perms, p.ResourceType+":"+p.Action)
		}
	}
	return auth.NewServiceAccountPrincipal(sa.ID, sa.Name, roles, perms)
}

// loopbackCertificate makes a certificate that lives only in memory. The child checks its hash, so it is never verified by name or date.
func loopbackCertificate() (*tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, err
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "marmot local runner enrolment"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(10, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
	}, &x509.Certificate{SerialNumber: serial}, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}

// enrolWith enrols over the loopback endpoint, accepting only the certificate with this hash and never going through a proxy.
func enrolWith(url string, certSum []byte, apiKey string) pluginserve.EnrolFunc {
	client := &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			Proxy: nil,
			TLSClientConfig: &tls.Config{
				MinVersion:         tls.VersionTLS13,
				InsecureSkipVerify: true, //nolint:gosec // G402: the certificate is checked by its hash in VerifyConnection
				VerifyConnection: func(cs tls.ConnectionState) error {
					if len(cs.PeerCertificates) == 0 {
						return errors.New("no certificate")
					}
					sum := sha256.Sum256(cs.PeerCertificates[0].Raw)
					if subtle.ConstantTimeCompare(sum[:], certSum) != 1 {
						return errors.New("this is not the Marmot that started this runner")
					}
					return nil
				},
			},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return func(ctx context.Context, in pluginserve.EnrolInput) (*pluginserve.EnrolResult, error) {
		body, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set(apiKeyHeader, apiKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			return nil, fmt.Errorf("Marmot answered %d: %s", resp.StatusCode, bytes.TrimSpace(msg))
		}
		var res pluginserve.EnrolResult
		if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&res); err != nil {
			return nil, fmt.Errorf("decoding the enrolment: %w", err)
		}
		return &res, nil
	}
}
