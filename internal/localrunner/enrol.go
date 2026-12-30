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
	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

const (
	enrolPath    = "/api/v1/query/serve/enrol"
	identityPath = "/api/v1/query/serve/identity"
	// connectionPath gives a call the token of a pipeline that signs in through a connection.
	connectionPath = "/api/v1/query/serve/connection"
	// maxIdentityBytes bounds an ask for a token, which holds a nonce and an audience.
	maxIdentityBytes = 4 << 10
	// maxEnrolBytes bounds an enrolment, which holds up to a hundred sources' manifests.
	maxEnrolBytes = 32 << 20
	apiKeyHeader  = "X-API-Key" //nolint:gosec // G101: a header's name
)

// errNoConnection refuses the local runner a connection's token, like errNoIdentity.
var errNoConnection = errors.New("no GitHub token for this call")

// errNoIdentity refuses the local runner a token. It says no more, since what it wraps is for the server's log.
var errNoIdentity = errors.New("no identity token for this call")

// identityAsk is what the local runner asks for a token with: the nonce of the tool call it is for.
type identityAsk struct {
	Nonce    []byte `json:"nonce"`
	Audience string `json:"audience"`
}

type identityAnswer struct {
	Token string `json:"token"`
}

type connectionAsk struct {
	Nonce []byte `json:"nonce"`
}

type connectionAnswer struct {
	Token   string `json:"token"`
	AppSlug string `json:"app_slug,omitempty"`
	// Refused is why there is no token, in words for whoever asked for the tool, and names nobody.
	Refused *connectionRefusal `json:"refused,omitempty"`
}

type connectionRefusal struct {
	Reason     githubconnect.Reason `json:"reason"`
	Message    string               `json:"message"`
	Missing    []string             `json:"missing,omitempty"`
	RetryAfter time.Duration        `json:"retry_after,omitempty"`
}

// enrolServer is what the local runner calls, to enrol and to ask for a token during a tool call. It listens on loopback with a certificate made for it alone, whose hash the child is given, so the credential in the request reaches this process and no other user's that took the port.
type enrolServer struct {
	listener net.Listener
	server   *http.Server
	certSum  []byte
}

// startEnrolServer serves enrol, mint and connect to whoever holds a key validate accepts.
func startEnrolServer(validate func(ctx context.Context, key string) (*serviceaccount.ServiceAccount, error), enrol func(ctx context.Context, principal auth.Principal, credential auth.Credential, in pluginserve.EnrolInput) (*pluginserve.EnrolResult, error), mint pluginserve.MintIdentityFunc, connect pluginserve.MintConnectionFunc) (*enrolServer, error) {
	cert, err := loopbackCertificate()
	if err != nil {
		return nil, fmt.Errorf("making the local runner's enrolment certificate: %w", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listening for the local runner: %w", err)
	}
	// caller is whose key a request holds, or nil once it has been answered.
	caller := func(w http.ResponseWriter, r *http.Request) *serviceaccount.ServiceAccount {
		sa, err := validate(r.Context(), r.Header.Get(apiKeyHeader))
		if err != nil {
			if !errors.Is(err, serviceaccount.ErrKeyNotFound) && !errors.Is(err, serviceaccount.ErrNotFound) {
				log.Error().Err(err).Msg("Could not check the local runner's credential")
			}
			http.Error(w, "not the local runner", http.StatusUnauthorized)
			return nil
		}
		return sa
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+enrolPath, func(w http.ResponseWriter, r *http.Request) {
		sa := caller(w, r)
		if sa == nil {
			return
		}
		var in pluginserve.EnrolInput
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxEnrolBytes)).Decode(&in); err != nil {
			http.Error(w, "the enrolment does not decode", http.StatusBadRequest)
			return
		}
		res, err := enrol(r.Context(), principalOf(sa), auth.Credential{Type: auth.CredentialServiceAccountAPIKey, Lookup: serviceaccount.APIKeyLookup(r.Header.Get(apiKeyHeader))}, in)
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
	mux.HandleFunc("POST "+identityPath, func(w http.ResponseWriter, r *http.Request) {
		if caller(w, r) == nil {
			return
		}
		var ask identityAsk
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxIdentityBytes)).Decode(&ask); err != nil {
			http.Error(w, "the request does not decode", http.StatusBadRequest)
			return
		}
		token, err := mint(r.Context(), ask.Nonce, ask.Audience)
		switch {
		case errors.Is(err, errNoIdentity):
			log.Warn().Err(err).Msg("Refused the local runner an identity token")
			http.Error(w, errNoIdentity.Error(), http.StatusForbidden)
		case err != nil:
			log.Error().Err(err).Msg("Could not mint an identity token for the local runner")
			http.Error(w, "Marmot could not mint an identity token; its log says why", http.StatusInternalServerError)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(w).Encode(identityAnswer{Token: token})
		}
	})
	mux.HandleFunc("POST "+connectionPath, func(w http.ResponseWriter, r *http.Request) {
		if caller(w, r) == nil {
			return
		}
		var ask connectionAsk
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxIdentityBytes)).Decode(&ask); err != nil {
			http.Error(w, "the request does not decode", http.StatusBadRequest)
			return
		}
		answer := func(a connectionAnswer) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(w).Encode(a)
		}
		token, err := connect(r.Context(), ask.Nonce)
		var refused *githubconnect.Error
		switch {
		case errors.As(err, &refused):
			log.Info().Err(err).Msg("A tool call was given no GitHub token")
			answer(connectionAnswer{Refused: &connectionRefusal{Reason: refused.Reason, Message: refused.Message, Missing: refused.Missing, RetryAfter: refused.RetryAfter}})
		case errors.Is(err, errNoConnection):
			log.Warn().Err(err).Msg("Refused the local runner a GitHub token")
			http.Error(w, errNoConnection.Error(), http.StatusForbidden)
		case err != nil:
			log.Error().Err(err).Msg("Could not get the local runner a GitHub token")
			http.Error(w, "Marmot could not sign in to GitHub; its log says why", http.StatusInternalServerError)
		default:
			answer(connectionAnswer{Token: token.Value, AppSlug: token.AppSlug})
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

func (s *enrolServer) url(path string) string { return "https://" + s.listener.Addr().String() + path }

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

// pinnedClient accepts only the certificate with this hash and never goes through a proxy.
func pinnedClient(certSum []byte) *http.Client {
	return &http.Client{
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
}

// answered is what the server said instead of what it was asked for.
type answered struct {
	status int
	said   string
}

func (a *answered) Error() string { return fmt.Sprintf("Marmot answered %d: %s", a.status, a.said) }

// post asks the server that started this runner for something with the runner's key.
func post(ctx context.Context, client *http.Client, url, apiKey string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set(apiKeyHeader, apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return &answered{resp.StatusCode, string(bytes.TrimSpace(msg))}
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
}

// enrolWith enrols over the loopback endpoint.
func enrolWith(url string, certSum []byte, apiKey string) pluginserve.EnrolFunc {
	client := pinnedClient(certSum)
	return func(ctx context.Context, in pluginserve.EnrolInput) (*pluginserve.EnrolResult, error) {
		var res pluginserve.EnrolResult
		if err := post(ctx, client, url, apiKey, in, &res); err != nil {
			return nil, err
		}
		return &res, nil
	}
}

// mintWith asks for a call's tokens over the loopback endpoint.
func mintWith(url string, certSum []byte, apiKey string) pluginserve.MintIdentityFunc {
	client := pinnedClient(certSum)
	return func(ctx context.Context, nonce []byte, audience string) (string, error) {
		var res identityAnswer
		if err := post(ctx, client, url, apiKey, identityAsk{Nonce: nonce, Audience: audience}, &res); err != nil {
			return "", err
		}
		if res.Token == "" {
			return "", errors.New("the answer holds no identity token")
		}
		return res.Token, nil
	}
}

// connectWith asks for the token of a call to a pipeline that signs in through a connection.
func connectWith(url string, certSum []byte, apiKey string) pluginserve.MintConnectionFunc {
	client := pinnedClient(certSum)
	return func(ctx context.Context, nonce []byte) (*pluginserve.ConnectionToken, error) {
		var res connectionAnswer
		err := post(ctx, client, url, apiKey, connectionAsk{Nonce: nonce}, &res)
		var no *answered
		if errors.As(err, &no) && no.said != "" {
			return nil, errors.New(no.said)
		}
		if err != nil {
			return nil, err
		}
		if no := res.Refused; no != nil {
			return nil, &githubconnect.Error{Op: "tool token", Status: http.StatusForbidden, Reason: no.Reason, Message: no.Message, Missing: no.Missing, RetryAfter: no.RetryAfter}
		}
		if res.Token == "" {
			return nil, errors.New("the answer holds no GitHub token")
		}
		return &pluginserve.ConnectionToken{Value: res.Token, AppSlug: res.AppSlug}, nil
	}
}
