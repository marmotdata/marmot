package index

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha512"
	"crypto/x509"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// trustedKeysJSON holds the public keys the plugin index may be signed with. Two can be listed while the signing key is rotated.
//
//go:embed trusted_keys.json
var trustedKeysJSON []byte

// PublicKey is a key the index may be signed with: an ed25519.PublicKey or an ECDSA P-384 *ecdsa.PublicKey.
type PublicKey struct {
	ID  string           `json:"key_id"`
	Key crypto.PublicKey `json:"public_key"`
}

// Signature is the detached signature published beside the index, over the index's exact bytes.
type Signature struct {
	KeyID     string `json:"key_id"`
	Signature []byte `json:"signature"`
}

// ErrUntrusted means the index was not signed by a trusted key.
var ErrUntrusted = errors.New("plugin index signature is not from a trusted key")

// ParsePublicKey decodes a base64 raw Ed25519 public key or a base64 PKIX Ed25519 or ECDSA P-384 public key.
func ParsePublicKey(encoded string) (crypto.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, fmt.Errorf("decoding public key: %w", err)
	}
	if len(raw) == ed25519.PublicKeySize {
		return ed25519.PublicKey(raw), nil
	}
	parsed, err := x509.ParsePKIXPublicKey(raw)
	if err != nil {
		return nil, errors.New("public key is not a raw Ed25519 or PKIX Ed25519 or ECDSA P-384 key")
	}
	switch pub := parsed.(type) {
	case ed25519.PublicKey:
		return pub, nil
	case *ecdsa.PublicKey:
		if pub.Curve != elliptic.P384() {
			return nil, errors.New("ECDSA public key must use curve P-384")
		}
		return pub, nil
	default:
		return nil, errors.New("public key must be Ed25519 or ECDSA P-384")
	}
}

// TrustedKeys returns the keys built into this binary.
func TrustedKeys() ([]PublicKey, error) {
	var raw []struct {
		ID  string `json:"key_id"`
		Key string `json:"public_key"`
	}
	if err := json.Unmarshal(trustedKeysJSON, &raw); err != nil {
		return nil, fmt.Errorf("parsing trusted plugin index keys: %w", err)
	}
	keys := make([]PublicKey, 0, len(raw))
	for _, k := range raw {
		key, err := ParsePublicKey(k.Key)
		if err != nil {
			return nil, fmt.Errorf("trusted plugin index key %s: %w", k.ID, err)
		}
		keys = append(keys, PublicKey{ID: k.ID, Key: key})
	}
	return keys, nil
}

func verifySignature(pub crypto.PublicKey, data, sig []byte) bool {
	switch key := pub.(type) {
	case ed25519.PublicKey:
		return len(key) == ed25519.PublicKeySize && ed25519.Verify(key, data, sig)
	case *ecdsa.PublicKey:
		if key == nil || key.Curve != elliptic.P384() {
			return false
		}
		digest := sha512.Sum384(data)
		return ecdsa.VerifyASN1(key, digest[:], sig)
	default:
		return false
	}
}

// Verify checks the signature over data against keys and only then parses the index.
func Verify(data, signature []byte, keys []PublicKey) (*Index, error) {
	var sig Signature
	if err := json.Unmarshal(signature, &sig); err != nil {
		return nil, fmt.Errorf("parsing plugin index signature: %w", err)
	}
	trusted := false
	for _, k := range keys {
		if k.ID == sig.KeyID && verifySignature(k.Key, data, sig.Signature) {
			trusted = true
			break
		}
	}
	if !trusted {
		return nil, ErrUntrusted
	}

	var idx Index
	if err := json.Unmarshal(data, &idx); err != nil {
		return nil, fmt.Errorf("parsing plugin index: %w", err)
	}
	if idx.Version <= 0 {
		return nil, fmt.Errorf("plugin index has no version")
	}
	if idx.Expires.IsZero() {
		return nil, fmt.Errorf("plugin index has no expiry")
	}
	// Only core plugins have versions in the index. A namespaced name there would read as the Marmot project vouching for a community plugin's version, which the index never does, so it is dropped whatever the signature.
	for name := range idx.Plugins {
		if strings.Contains(name, "/") {
			delete(idx.Plugins, name)
		}
	}
	return &idx, nil
}

// Sign produces the detached signature for an index with an Ed25519 or ECDSA P-384 signer, for the tool that publishes it.
func Sign(data []byte, keyID string, key crypto.Signer) ([]byte, error) {
	if key == nil {
		return nil, errors.New("signing key is nil")
	}
	var (
		sig []byte
		err error
	)
	switch pub := key.Public().(type) {
	case ed25519.PublicKey:
		sig, err = key.Sign(rand.Reader, data, crypto.Hash(0))
	case *ecdsa.PublicKey:
		if pub.Curve != elliptic.P384() {
			return nil, errors.New("plugin index ECDSA signing key must use curve P-384")
		}
		digest := sha512.Sum384(data)
		sig, err = key.Sign(rand.Reader, digest[:], crypto.SHA384)
	default:
		return nil, errors.New("plugin index signing key must be Ed25519 or ECDSA P-384")
	}
	if err != nil {
		return nil, fmt.Errorf("signing plugin index: %w", err)
	}
	return json.Marshal(Signature{KeyID: keyID, Signature: sig})
}
