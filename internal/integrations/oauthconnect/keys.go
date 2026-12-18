package oauthconnect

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

// purposeFlow is bound into the sealed flow cookie as associated data, so nothing sealed for another use opens as one.
const purposeFlow = "flow"

const (
	maxSealedLen = 8 << 10
	maxGrantLen  = 1 << 10
)

var errBad = errors.New("invalid or expired value")

// keys seal the flow cookie and sign grants, both with keys derived from the instance's encryption key, so only this instance can open or verify them.
type keys struct {
	grant []byte
	aead  cipher.AEAD
}

func newKeys(master []byte) (*keys, error) {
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
	return &keys{grant: grant, aead: aead}, nil
}

type envelope struct {
	Exp     int64           `json:"exp"`
	Payload json.RawMessage `json:"p"`
}

func (k *keys) seal(purpose string, v any, ttl time.Duration, now time.Time) (string, error) {
	payload, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	plain, err := json.Marshal(envelope{Exp: now.Add(ttl).Unix(), Payload: payload})
	if err != nil {
		return "", err
	}
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(k.aead.Seal(nonce, nonce, plain, []byte("marmot-oauth-connect/"+purpose))), nil
}

func (k *keys) open(purpose, sealed string, v any, now time.Time) error {
	if sealed == "" || len(sealed) > maxSealedLen {
		return errBad
	}
	raw, err := base64.RawURLEncoding.DecodeString(sealed)
	if err != nil || len(raw) < k.aead.NonceSize()+k.aead.Overhead() {
		return errBad
	}
	plain, err := k.aead.Open(nil, raw[:k.aead.NonceSize()], raw[k.aead.NonceSize():], []byte("marmot-oauth-connect/"+purpose))
	if err != nil {
		return errBad
	}
	var env envelope
	if json.Unmarshal(plain, &env) != nil || now.Unix() >= env.Exp {
		return errBad
	}
	if json.Unmarshal(env.Payload, v) != nil {
		return errBad
	}
	return nil
}

// grantClaims say which connection a pipeline's setting uses, and which plugin and setting it was made for, so a grant copied into another plugin's or setting's config is refused.
type grantClaims struct {
	Connection string `json:"c"`
	PluginID   string `json:"p"`
	Field      string `json:"f"`
}

// signGrant returns "moa1.<payload>.<mac>".
func (k *keys) signGrant(g grantClaims) (string, error) {
	payload, err := json.Marshal(g)
	if err != nil {
		return "", err
	}
	body := GrantPrefix + base64.RawURLEncoding.EncodeToString(payload)
	return body + "." + base64.RawURLEncoding.EncodeToString(k.mac(body)), nil
}

func (k *keys) verifyGrant(s string) (*grantClaims, error) {
	if len(s) > maxGrantLen || !strings.HasPrefix(s, GrantPrefix) {
		return nil, errBad
	}
	i := strings.LastIndexByte(s, '.')
	if i <= len(GrantPrefix) {
		return nil, errBad
	}
	body, macText := s[:i], s[i+1:]
	mac, err := base64.RawURLEncoding.DecodeString(macText)
	if err != nil || !hmac.Equal(mac, k.mac(body)) {
		return nil, errBad
	}
	payload, err := base64.RawURLEncoding.DecodeString(body[len(GrantPrefix):])
	if err != nil {
		return nil, errBad
	}
	var g grantClaims
	if json.Unmarshal(payload, &g) != nil || g.Connection == "" || g.PluginID == "" || g.Field == "" {
		return nil, errBad
	}
	return &g, nil
}

func (k *keys) mac(body string) []byte {
	m := hmac.New(sha256.New, k.grant)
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
