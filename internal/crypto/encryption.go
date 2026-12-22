package crypto

import (
	"bytes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"

	"golang.org/x/crypto/chacha20poly1305"
)

var (
	ErrInvalidCiphertext = errors.New("invalid ciphertext")
	ErrInvalidKey        = errors.New("invalid encryption key")
)

// Encryptor provides encryption/decryption operations using XChaCha20-Poly1305
type Encryptor struct {
	aead cipher.AEAD
	key  []byte
}

// NewEncryptor creates a new encryptor with the given 32-byte key
func NewEncryptor(key []byte) (*Encryptor, error) {
	if len(key) != chacha20poly1305.KeySize {
		return nil, fmt.Errorf("%w: key must be %d bytes", ErrInvalidKey, chacha20poly1305.KeySize)
	}

	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, fmt.Errorf("creating cipher: %w", err)
	}

	return &Encryptor{aead: aead, key: bytes.Clone(key)}, nil
}

// DeriveKey returns a 32-byte key for one purpose, from which neither the encryption key nor the key for another purpose can be worked out.
func (e *Encryptor) DeriveKey(purpose string) ([]byte, error) {
	if len(e.key) == 0 {
		return nil, ErrInvalidKey
	}
	return hkdf.Key(sha256.New, e.key, nil, purpose, sha256.Size)
}

// Encrypt encrypts plaintext and returns base64-encoded ciphertext with nonce prepended
func (e *Encryptor) Encrypt(plaintext []byte) (string, error) {
	// Generate random nonce
	nonce := make([]byte, e.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generating nonce: %w", err)
	}

	// Encrypt the plaintext
	ciphertext := e.aead.Seal(nonce, nonce, plaintext, nil)

	// Encode to base64 for safe storage
	return base64.StdEncoding.EncodeToString(ciphertext), nil
}

// EncryptString encrypts a string value
func (e *Encryptor) EncryptString(plaintext string) (string, error) {
	return e.Encrypt([]byte(plaintext))
}

// Decrypt decrypts base64-encoded ciphertext (with nonce prepended)
func (e *Encryptor) Decrypt(ciphertext string) ([]byte, error) {
	// Decode from base64
	data, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil {
		return nil, fmt.Errorf("decoding ciphertext: %w", err)
	}

	// Extract nonce and ciphertext
	nonceSize := e.aead.NonceSize()
	if len(data) < nonceSize {
		return nil, ErrInvalidCiphertext
	}

	nonce, ciphertextBytes := data[:nonceSize], data[nonceSize:]

	// Decrypt
	plaintext, err := e.aead.Open(nil, nonce, ciphertextBytes, nil)
	if err != nil {
		return nil, fmt.Errorf("decrypting: %w", err)
	}

	return plaintext, nil
}

// DecryptString decrypts a base64-encoded ciphertext to a string
func (e *Encryptor) DecryptString(ciphertext string) (string, error) {
	plaintext, err := e.Decrypt(ciphertext)
	if err != nil {
		return "", err
	}
	return string(plaintext), nil
}

// LooksEncrypted reports whether value has the shape of Encrypt output under any key, so callers can tell plaintext from ciphertext they cannot decrypt
func LooksEncrypted(value string) bool {
	data, err := base64.StdEncoding.DecodeString(value)
	return err == nil && len(data) >= chacha20poly1305.NonceSizeX+chacha20poly1305.Overhead
}

// GenerateKey generates a random 32-byte encryption key
func GenerateKey() ([]byte, error) {
	key := make([]byte, chacha20poly1305.KeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generating key: %w", err)
	}
	return key, nil
}

// EncodeKey encodes a key to base64 for storage
func EncodeKey(key []byte) string {
	return base64.StdEncoding.EncodeToString(key)
}

// DecodeKey decodes a base64-encoded key
func DecodeKey(encoded string) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("decoding key: %w", err)
	}
	if len(key) != chacha20poly1305.KeySize {
		return nil, fmt.Errorf("%w: decoded key must be %d bytes", ErrInvalidKey, chacha20poly1305.KeySize)
	}
	return key, nil
}
