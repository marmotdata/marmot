package snowflake

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Token kinds the SQL API takes in X-Snowflake-Authorization-Token-Type.
const (
	tokenKeyPair = "KEYPAIR_JWT"               //nolint:gosec // G101: a header value naming the kind of token, not a credential
	tokenPAT     = "PROGRAMMATIC_ACCESS_TOKEN" //nolint:gosec // G101: a header value naming the kind of token, not a credential
	tokenOAuth   = "OAUTH"
)

// staticToken is a programmatic access token or an OAuth access token, sent as it is.
type staticToken struct {
	value string
	kind  string
}

func (s staticToken) token(time.Time) (string, string, error) { return s.value, s.kind, nil }

// keyPair signs the short-lived JWTs of Snowflake's key-pair authentication with the user's RSA private key.
type keyPair struct {
	key         *rsa.PrivateKey
	qualified   string
	fingerprint string

	mu      sync.Mutex
	cached  string
	expires time.Time
}

// jwtLifetime is how long each JWT is valid; Snowflake accepts at most an hour.
const jwtLifetime = 59 * time.Minute

func newKeyPair(pemText, account, user string) (*keyPair, error) {
	key, err := parsePrivateKey(pemText)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("encoding the public key: %w", err)
	}
	sum := sha256.Sum256(der)
	return &keyPair{
		key:         key,
		qualified:   jwtAccount(account) + "." + strings.ToUpper(user),
		fingerprint: "SHA256:" + base64.StdEncoding.EncodeToString(sum[:]),
	}, nil
}

func (k *keyPair) token(now time.Time) (string, string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.cached != "" && now.Before(k.expires.Add(-5*time.Minute)) {
		return k.cached, tokenKeyPair, nil
	}
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{
		"iss": k.qualified + "." + k.fingerprint,
		"sub": k.qualified,
		"iat": now.Unix(),
		"exp": now.Add(jwtLifetime).Unix(),
	})
	signing := b64(header) + "." + b64(claims)
	digest := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(nil, k.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", "", fmt.Errorf("signing the key-pair JWT: %w", err)
	}
	k.cached = signing + "." + b64(sig)
	k.expires = now.Add(jwtLifetime)
	return k.cached, tokenKeyPair, nil
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// jwtAccount is the account part of a key-pair JWT: the identifier in upper case, without the region and cloud that follow an account locator.
func jwtAccount(account string) string {
	account = strings.TrimSuffix(strings.ToLower(account), ".snowflakecomputing.com")
	if i := strings.Index(account, "."); i >= 0 {
		account = account[:i]
	}
	return strings.ToUpper(account)
}

var errEncryptedKey = errors.New("the private key is encrypted; give the key unencrypted (PKCS#8 or PKCS#1 PEM), stored as a secret")

// parsePrivateKey reads an unencrypted RSA private key in PKCS#8 or PKCS#1 PEM. A key pasted with literal \n sequences in place of line breaks is accepted too.
func parsePrivateKey(text string) (*rsa.PrivateKey, error) {
	text = strings.TrimSpace(text)
	if !strings.Contains(text, "\n") && strings.Contains(text, `\n`) {
		text = strings.ReplaceAll(text, `\n`, "\n")
	}
	block, _ := pem.Decode([]byte(text))
	if block == nil {
		return nil, errors.New("the private key is not PEM encoded")
	}
	switch block.Type {
	case "ENCRYPTED PRIVATE KEY":
		return nil, errEncryptedKey
	case "RSA PRIVATE KEY":
		return x509.ParsePKCS1PrivateKey(block.Bytes)
	case "PRIVATE KEY":
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("parsing the private key: %w", err)
		}
		key, ok := parsed.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("the private key is not an RSA key, which Snowflake key-pair authentication needs")
		}
		return key, nil
	}
	return nil, fmt.Errorf("the private key is a %q PEM block, not a private key", block.Type)
}
