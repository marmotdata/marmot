package workloadidentity

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"time"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/crypto"
)

// Key storage and rotation.
//
// The keys live in one system_secrets row as a JSON key set, encrypted
// with the server's encryption key. Each key has the time it starts
// signing and, once replaced, the time it leaves the published key set.
// A graceful rotation publishes the new key at once but signs with it only
// after an overlap, so every relying party has fetched it by then; the old
// key stays published until the last token it signed has expired. An
// immediate rotation, for a key that may have leaked, signs with the new
// key at once and stops publishing the old ones, so their tokens fail.

const (
	// keySetID is the system_secrets row holding the key set.
	keySetID = "workload_identity_signing_keys"
	// legacyKeyID is the row an issuer with a single key used. It is read
	// once, to carry its key into the key set, and left as it was.
	legacyKeyID = "workload_identity_signing_key"
)

// keyRefreshInterval bounds how long a replica uses a cached key set. A
// rotation made on another replica reaches it within this interval.
const keyRefreshInterval = time.Minute

// DefaultRotationOverlap is how long a new key is published before it
// signs. Relying parties cache key sets for minutes to hours; a day is
// comfortably longer.
const DefaultRotationOverlap = 24 * time.Hour

// retireAfter is how long a replaced key stays published after the new key
// starts signing: a token signed just before must still verify until it
// expires, and a replica may sign with a cached set for a refresh interval.
const retireAfter = TokenTTL + keyRefreshInterval

// KeyStore persists the key set; auth.Repository satisfies it.
type KeyStore interface {
	GetSigningKey(ctx context.Context, key string) (string, error)
	StoreSigningKey(ctx context.Context, key, value string) error
}

// keyCreator stores a key only when none exists, so replicas starting
// together agree on the first one written. A store without it falls back
// to storing and reading back, where the last write wins.
type keyCreator interface {
	CreateSigningKey(ctx context.Context, key, value string) (bool, error)
}

// EncryptedKeyStore keeps the key set encrypted at rest. The keys forge
// every identity a system trusts, so a database dump alone must not yield
// them.
type EncryptedKeyStore struct {
	Inner     KeyStore
	Encryptor *crypto.Encryptor
}

func (e EncryptedKeyStore) GetSigningKey(ctx context.Context, key string) (string, error) {
	value, err := e.Inner.GetSigningKey(ctx, key)
	if err != nil {
		return "", err
	}
	plain, err := e.Encryptor.DecryptString(value)
	if err != nil {
		return "", fmt.Errorf("decrypting %s: %w", key, err)
	}
	return plain, nil
}

func (e EncryptedKeyStore) StoreSigningKey(ctx context.Context, key, value string) error {
	sealed, err := e.Encryptor.EncryptString(value)
	if err != nil {
		return fmt.Errorf("encrypting %s: %w", key, err)
	}
	return e.Inner.StoreSigningKey(ctx, key, sealed)
}

func (e EncryptedKeyStore) CreateSigningKey(ctx context.Context, key, value string) (bool, error) {
	creator, ok := e.Inner.(keyCreator)
	if !ok {
		return false, errors.ErrUnsupported
	}
	sealed, err := e.Encryptor.EncryptString(value)
	if err != nil {
		return false, fmt.Errorf("encrypting %s: %w", key, err)
	}
	return creator.CreateSigningKey(ctx, key, sealed)
}

// storedKey is one key as the key set row holds it.
type storedKey struct {
	PEM       string     `json:"pem"`
	CreatedAt time.Time  `json:"created_at"`
	SignsFrom time.Time  `json:"signs_from"`
	RetiresAt *time.Time `json:"retires_at,omitempty"`
}

// storedSet is the key set row. Issuer is the issuer the first key was
// made for, so a server can tell when its issuer URL has changed.
type storedSet struct {
	Issuer string      `json:"issuer"`
	Keys   []storedKey `json:"keys"`
}

// signingKey is a parsed key.
type signingKey struct {
	id        string
	private   *rsa.PrivateKey
	createdAt time.Time
	signsFrom time.Time
	retiresAt *time.Time
}

type keySet struct {
	issuer string
	keys   []signingKey
}

// signing is the key that signs at now: the newest that has started.
func (s *keySet) signing(now time.Time) *signingKey {
	var best *signingKey
	for idx := range s.keys {
		k := &s.keys[idx]
		if k.signsFrom.After(now) || k.retiresAt != nil && !k.retiresAt.After(now) {
			continue
		}
		if best == nil || k.signsFrom.After(best.signsFrom) {
			best = k
		}
	}
	return best
}

// published are the keys relying parties may verify with at now.
func (s *keySet) published(now time.Time) []signingKey {
	var out []signingKey
	for _, k := range s.keys {
		if k.retiresAt == nil || k.retiresAt.After(now) {
			out = append(out, k)
		}
	}
	return out
}

func (s *keySet) encode() (string, error) {
	out := storedSet{Issuer: s.issuer}
	for _, k := range s.keys {
		encoded, err := encodeKey(k.private)
		if err != nil {
			return "", err
		}
		out.Keys = append(out.Keys, storedKey{PEM: encoded, CreatedAt: k.createdAt, SignsFrom: k.signsFrom, RetiresAt: k.retiresAt})
	}
	data, err := json.Marshal(out)
	if err != nil {
		return "", fmt.Errorf("encoding the key set: %w", err)
	}
	return string(data), nil
}

func decodeKeySet(value string) (*keySet, error) {
	var stored storedSet
	if err := json.Unmarshal([]byte(value), &stored); err != nil {
		return nil, fmt.Errorf("parsing the workload identity key set: %w", err)
	}
	set := &keySet{issuer: stored.Issuer}
	for _, k := range stored.Keys {
		private, err := parseKey(k.PEM)
		if err != nil {
			return nil, err
		}
		set.keys = append(set.keys, signingKey{
			id: keyIDFor(&private.PublicKey), private: private,
			createdAt: k.CreatedAt, signsFrom: k.SignsFrom, retiresAt: k.RetiresAt,
		})
	}
	if len(set.keys) == 0 {
		return nil, errors.New("the workload identity key set holds no key")
	}
	return set, nil
}

// keySet returns the cached key set, re-reading it every
// keyRefreshInterval and creating it when none exists.
func (i *Issuer) keySet(ctx context.Context) (*keySet, error) {
	i.mu.RLock()
	set, fresh := i.set, i.now().Sub(i.loadedAt) < keyRefreshInterval
	i.mu.RUnlock()
	if set != nil && fresh {
		return set, nil
	}

	i.mu.Lock()
	defer i.mu.Unlock()
	if i.set != nil && i.now().Sub(i.loadedAt) < keyRefreshInterval {
		return i.set, nil
	}
	set, err := i.load(ctx)
	if errors.Is(err, auth.ErrNotFound) {
		set, err = i.create(ctx)
	}
	if err != nil {
		if i.set != nil {
			// A transient store error must not stop minting; keep the cached set.
			return i.set, nil
		}
		return nil, fmt.Errorf("%w: %v", ErrNoKeyAvailable, err)
	}
	i.set, i.loadedAt = set, i.now()
	return set, nil
}

func (i *Issuer) load(ctx context.Context) (*keySet, error) {
	value, err := i.keys.GetSigningKey(ctx, keySetID)
	if err != nil {
		return nil, err
	}
	return decodeKeySet(value)
}

// create makes the key set from the legacy single key when there is one,
// or a new key, and returns what the row holds afterwards, which is
// another replica's set when one raced.
func (i *Issuer) create(ctx context.Context) (*keySet, error) {
	now := i.now()
	var key *rsa.PrivateKey
	legacy, err := i.keys.GetSigningKey(ctx, legacyKeyID)
	switch {
	case err == nil:
		if key, err = parseKey(legacy); err != nil {
			return nil, fmt.Errorf("reading the previous signing key: %w", err)
		}
	case errors.Is(err, auth.ErrNotFound):
		if key, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			return nil, fmt.Errorf("generating key: %w", err)
		}
	default:
		return nil, err
	}
	set := &keySet{issuer: i.issuer, keys: []signingKey{{id: keyIDFor(&key.PublicKey), private: key, createdAt: now, signsFrom: now}}}
	encoded, err := set.encode()
	if err != nil {
		return nil, err
	}
	err = errors.ErrUnsupported
	if creator, can := i.keys.(keyCreator); can {
		_, err = creator.CreateSigningKey(ctx, keySetID, encoded)
	}
	if errors.Is(err, errors.ErrUnsupported) {
		err = i.keys.StoreSigningKey(ctx, keySetID, encoded)
	}
	if err != nil {
		return nil, fmt.Errorf("storing the key set: %w", err)
	}
	stored, err := i.load(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading back the key set: %w", err)
	}
	return stored, nil
}

// Rotate adds a new signing key. A graceful rotation publishes it now and
// signs with it after overlap (DefaultRotationOverlap when zero), keeping
// the current keys published until their last tokens expire. An immediate
// one signs with the new key at once and withdraws every other key, so
// tokens they signed stop verifying: use it when a key may have leaked.
// Keys already retired are dropped.
func (i *Issuer) Rotate(ctx context.Context, immediate bool, overlap time.Duration) (KeyInfo, error) {
	if overlap <= 0 {
		overlap = DefaultRotationOverlap
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	set, err := i.load(ctx)
	if errors.Is(err, auth.ErrNotFound) {
		set, err = i.create(ctx)
	}
	if err != nil {
		return KeyInfo{}, fmt.Errorf("loading the key set: %w", err)
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return KeyInfo{}, fmt.Errorf("generating key: %w", err)
	}
	now := i.now()
	next := signingKey{id: keyIDFor(&key.PublicKey), private: key, createdAt: now, signsFrom: now.Add(overlap)}
	if immediate {
		next.signsFrom = now
	}
	retire := next.signsFrom.Add(retireAfter)
	if immediate {
		retire = now
	}
	kept := []signingKey{}
	for _, k := range set.published(now) {
		if k.retiresAt == nil || k.retiresAt.After(retire) {
			at := retire
			k.retiresAt = &at
		}
		if k.retiresAt.After(now) {
			kept = append(kept, k)
		}
	}
	kept = append(kept, next)
	set.keys = kept
	encoded, err := set.encode()
	if err != nil {
		return KeyInfo{}, err
	}
	if err := i.keys.StoreSigningKey(ctx, keySetID, encoded); err != nil {
		return KeyInfo{}, fmt.Errorf("storing the key set: %w", err)
	}
	i.set, i.loadedAt = set, now
	return next.info(now), nil
}

// KeyInfo describes a key without its private part.
type KeyInfo struct {
	ID        string     `json:"id"`
	CreatedAt time.Time  `json:"created_at"`
	SignsFrom time.Time  `json:"signs_from"`
	RetiresAt *time.Time `json:"retires_at,omitempty"`
	// State is "next" before the key signs, "signing" while it does, and
	// "retiring" while it is published only to verify tokens it signed.
	State string `json:"state"`
} // @name WorkloadIdentityKey

func (k signingKey) info(now time.Time) KeyInfo {
	state := "signing"
	switch {
	case k.signsFrom.After(now):
		state = "next"
	case k.retiresAt != nil:
		state = "retiring"
	}
	return KeyInfo{ID: k.id, CreatedAt: k.createdAt, SignsFrom: k.signsFrom, RetiresAt: k.retiresAt, State: state}
}

// Keys lists the published keys, oldest first.
func (i *Issuer) Keys(ctx context.Context) ([]KeyInfo, error) {
	set, err := i.keySet(ctx)
	if err != nil {
		return nil, err
	}
	now := i.now()
	out := []KeyInfo{}
	for _, k := range set.published(now) {
		out = append(out, k.info(now))
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].SignsFrom.Before(out[b].SignsFrom) })
	return out, nil
}

// StoredIssuer is the issuer URL the key set was made for, which differs
// from IssuerURL when the server's issuer has changed since.
func (i *Issuer) StoredIssuer(ctx context.Context) (string, error) {
	set, err := i.keySet(ctx)
	if err != nil {
		return "", err
	}
	return set.issuer, nil
}

// JWK is one RSA public key in JSON Web Key form.
type JWK struct {
	KeyType   string `json:"kty"`
	Use       string `json:"use"`
	KeyID     string `json:"kid"`
	Algorithm string `json:"alg"`
	Modulus   string `json:"n"`
	Exponent  string `json:"e"`
}

// JWKS is the key set served at /.well-known/jwks.json.
type JWKS struct {
	Keys []JWK `json:"keys"`
}

// JWKS returns the published public keys: the signing key, a next key
// during a graceful rotation, and replaced keys until they retire.
func (i *Issuer) JWKS(ctx context.Context) (*JWKS, error) {
	set, err := i.keySet(ctx)
	if err != nil {
		return nil, err
	}
	out := &JWKS{Keys: []JWK{}}
	for _, k := range set.published(i.now()) {
		out.Keys = append(out.Keys, JWK{
			KeyType:   "RSA",
			Use:       "sig",
			KeyID:     k.id,
			Algorithm: "RS256",
			Modulus:   base64.RawURLEncoding.EncodeToString(k.private.N.Bytes()),
			Exponent:  base64.RawURLEncoding.EncodeToString(big.NewInt(int64(k.private.E)).Bytes()),
		})
	}
	return out, nil
}

func encodeKey(key *rsa.PrivateKey) (string, error) {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", fmt.Errorf("encoding key: %w", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), nil
}

func parseKey(pemText string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return nil, fmt.Errorf("workload identity key is not PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parsing workload identity key: %w", err)
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("workload identity key is not RSA")
	}
	return key, nil
}

// keyIDFor derives the kid from the public key so replicas agree on it.
func keyIDFor(pub *rsa.PublicKey) string {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		// Cannot happen for a parsed or generated RSA key.
		panic(fmt.Sprintf("marshaling RSA public key: %v", err))
	}
	sum := sha256.Sum256(der)
	return base64.RawURLEncoding.EncodeToString(sum[:16])
}
