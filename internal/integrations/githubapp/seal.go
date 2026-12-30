package githubapp

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Purposes are bound into every sealed value as associated data, so a value sealed for one step can never be opened as another.
const (
	purposeSession  = "session"
	purposeCookie   = "cookie"
	purposeConsent  = "consent"
	purposeResult   = "result"
	purposeManifest = "manifest"
)

const (
	// GrantPrefix starts every grant this package issues, so the injector can tell them from the Cloud broker's.
	GrantPrefix = "mga1."
	hkdfGrant   = "marmot github app grant v1"
	hkdfSeal    = "marmot github app seal v1"
	// maxSealedLen bounds what open will look at. A consent token is the largest sealed value: up to maxInstallations installations of up to maxRepos repositories each.
	maxSealedLen = 4 << 20
	// maxGrantLen fits maxRepos ids in each of the read and write sets.
	maxGrantLen = 64 << 10
)

var (
	errBadSeal  = errors.New("invalid or expired value")
	errBadGrant = errors.New("invalid grant")
)

// keys seal the values the browser carries between steps and sign grants. Both come from the instance's encryption key, so only this instance can open or verify them.
type keys struct {
	grant []byte
	seal  cipher.AEAD
}

func newKeys(master []byte) (*keys, error) {
	if len(master) == 0 {
		return nil, errors.New("no encryption key")
	}
	grant, err := hkdf.Key(sha256.New, master, nil, hkdfGrant, 32)
	if err != nil {
		return nil, err
	}
	sealKey, err := hkdf.Key(sha256.New, master, nil, hkdfSeal, 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(sealKey)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &keys{grant: grant, seal: aead}, nil
}

type sealedEnvelope struct {
	Exp     int64           `json:"exp"`
	Payload json.RawMessage `json:"p"`
}

// seal encrypts v for purpose, valid until now+ttl, as base64url(nonce||ciphertext).
func (k *keys) sealValue(purpose string, v any, ttl time.Duration, now time.Time) (string, error) {
	payload, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	plain, err := json.Marshal(sealedEnvelope{Exp: now.Add(ttl).Unix(), Payload: payload})
	if err != nil {
		return "", err
	}
	nonce := make([]byte, k.seal.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(k.seal.Seal(nonce, nonce, plain, sealAD(purpose))), nil
}

// open reverses sealValue, refusing anything sealed for another purpose, tampered with or expired.
func (k *keys) open(purpose, sealed string, v any, now time.Time) error {
	if sealed == "" || len(sealed) > maxSealedLen {
		return errBadSeal
	}
	raw, err := base64.RawURLEncoding.DecodeString(sealed)
	if err != nil || len(raw) < k.seal.NonceSize()+k.seal.Overhead() {
		return errBadSeal
	}
	plain, err := k.seal.Open(nil, raw[:k.seal.NonceSize()], raw[k.seal.NonceSize():], sealAD(purpose))
	if err != nil {
		return errBadSeal
	}
	var env sealedEnvelope
	if err := json.Unmarshal(plain, &env); err != nil {
		return errBadSeal
	}
	if now.Unix() >= env.Exp {
		return errBadSeal
	}
	if err := json.Unmarshal(env.Payload, v); err != nil {
		return errBadSeal
	}
	return nil
}

func sealAD(purpose string) []byte {
	return []byte("marmot-github-app/" + purpose)
}

// Grant says this instance may mint tokens for one installation of one App, limited to the repositories the connecting user could reach.
type Grant struct {
	AppID        int64   `json:"app"`
	Installation int64   `json:"inst"`
	Account      string  `json:"acct"`
	Read         []int64 `json:"read"`
	Write        []int64 `json:"write"`
	IssuedAt     int64   `json:"iat"`
	// PersonID and Person are who connected. Grants from before they were kept have neither, and serve runs only.
	PersonID int64  `json:"pid,omitempty"`
	Person   string `json:"p,omitempty"`
}

// signGrant returns "mga1.<payload>.<mac>".
func (k *keys) signGrant(g Grant) (string, error) {
	payload, err := json.Marshal(g)
	if err != nil {
		return "", err
	}
	body := GrantPrefix + base64.RawURLEncoding.EncodeToString(payload)
	return body + "." + base64.RawURLEncoding.EncodeToString(grantMAC(k.grant, body)), nil
}

// verifyGrant checks the MAC and the shape. It says nothing about which App the grant is for: callers compare AppID with the App set up now.
func (k *keys) verifyGrant(s string) (*Grant, error) {
	if len(s) > maxGrantLen || !strings.HasPrefix(s, GrantPrefix) {
		return nil, errBadGrant
	}
	i := strings.LastIndexByte(s, '.')
	if i <= len(GrantPrefix) {
		return nil, errBadGrant
	}
	body, macEnc := s[:i], s[i+1:]
	mac, err := base64.RawURLEncoding.DecodeString(macEnc)
	if err != nil || !hmac.Equal(mac, grantMAC(k.grant, body)) {
		return nil, errBadGrant
	}
	payload, err := base64.RawURLEncoding.DecodeString(body[len(GrantPrefix):])
	if err != nil {
		return nil, errBadGrant
	}
	var g Grant
	if err := json.Unmarshal(payload, &g); err != nil {
		return nil, errBadGrant
	}
	if g.AppID <= 0 || g.Installation <= 0 || len(g.Read) == 0 || len(g.Read) > maxRepos || len(g.Write) > maxRepos {
		return nil, errBadGrant
	}
	return &g, nil
}

func grantMAC(key []byte, body string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(body))
	return m.Sum(nil)
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
