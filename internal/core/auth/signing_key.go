package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/crypto"
)

// sealedSigningKeyPrefix marks a stored JWT signing key that is encrypted with the server encryption key, so a reader can tell it from a key stored in the clear by an older release or by a server without an encryption key.
const sealedSigningKeyPrefix = "enc:v1:"

// ErrSigningKeyUnreadable is returned when the stored JWT signing key is encrypted and this server has no encryption key or a different one, in which case the stored key is left as it is rather than replaced.
var ErrSigningKeyUnreadable = errors.New("the stored JWT signing key is encrypted and cannot be decrypted with this server's encryption key")

// signingKeyCreator stores a key only when none exists, so replicas starting together agree on the first one written; a repository without it falls back to storing, where the last write wins.
type signingKeyCreator interface {
	CreateSigningKey(ctx context.Context, key, value string) (bool, error)
}

// signingKeySwapper replaces a stored key only while it still holds the value the caller read.
type signingKeySwapper interface {
	ReplaceSigningKey(ctx context.Context, key, old, value string) (bool, error)
}

// WithSigningKeyEncryptor keeps the JWT signing key encrypted at rest with enc, which is the server encryption key; with nil the key is stored in the clear as before.
func WithSigningKeyEncryptor(enc *crypto.Encryptor) ServiceOption {
	return func(s *service) { s.encryptor = enc }
}

// SigningKeyIsEncrypted reports whether a stored JWT signing key was encrypted with a server encryption key.
func SigningKeyIsEncrypted(stored string) bool {
	return strings.HasPrefix(stored, sealedSigningKeyPrefix)
}

// openSigningKey returns the signing key a stored value holds, whether it was stored encrypted or in the clear.
func openSigningKey(stored string, enc *crypto.Encryptor) ([]byte, error) {
	sealed, ok := strings.CutPrefix(stored, sealedSigningKeyPrefix)
	if !ok {
		return []byte(stored), nil
	}
	if enc == nil {
		return nil, fmt.Errorf("%w: server.encryption_key is not set", ErrSigningKeyUnreadable)
	}
	key, err := enc.Decrypt(sealed)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSigningKeyUnreadable, err)
	}
	return key, nil
}

// sealSigningKey returns the value to store for key, encrypted when enc is set.
func sealSigningKey(key string, enc *crypto.Encryptor) (string, error) {
	if enc == nil {
		return key, nil
	}
	sealed, err := enc.EncryptString(key)
	if err != nil {
		return "", fmt.Errorf("encrypting the signing key: %w", err)
	}
	return sealedSigningKeyPrefix + sealed, nil
}

// loadSigningKey returns the signing key and the value stored for it, creating and storing a new key when there is none.
func loadSigningKey(ctx context.Context, repo Repository, enc *crypto.Encryptor) ([]byte, string, error) {
	stored, err := repo.GetSigningKey(ctx, JWTSigningKeyID)
	if err == nil {
		key, err := openSigningKey(stored, enc)
		return key, stored, err
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, "", fmt.Errorf("querying signing key: %w", err)
	}

	randomBytes := make([]byte, 32)
	if _, err := rand.Read(randomBytes); err != nil {
		return nil, "", fmt.Errorf("generating random bytes: %w", err)
	}
	key := base64.URLEncoding.EncodeToString(randomBytes)
	stored, err = sealSigningKey(key, enc)
	if err != nil {
		return nil, "", err
	}

	creator, ok := repo.(signingKeyCreator)
	if !ok {
		if err := repo.StoreSigningKey(ctx, JWTSigningKeyID, stored); err != nil {
			return nil, "", fmt.Errorf("storing signing key: %w", err)
		}
		return []byte(key), stored, nil
	}
	created, err := creator.CreateSigningKey(ctx, JWTSigningKeyID, stored)
	if err != nil {
		return nil, "", fmt.Errorf("storing signing key: %w", err)
	}
	if created {
		return []byte(key), stored, nil
	}
	// Another replica stored a key first, so use that one.
	stored, err = repo.GetSigningKey(ctx, JWTSigningKeyID)
	if err != nil {
		return nil, "", fmt.Errorf("querying signing key: %w", err)
	}
	k, err := openSigningKey(stored, enc)
	return k, stored, err
}

// PrepareSigningKey readies the JWT signing key when the server starts: it creates one if there is none, encrypts a key stored in the clear when enc is set and warns once when enc is nil. Encrypting keeps the key itself, so sessions carry on, and replicas running it together all end with the same key; a stored key that cannot be decrypted with enc is reported, never replaced.
func PrepareSigningKey(ctx context.Context, repo Repository, enc *crypto.Encryptor) error {
	key, stored, err := loadSigningKey(ctx, repo, enc)
	if err != nil {
		return err
	}
	if enc == nil {
		log.Warn().Msg("The JWT signing key is stored unencrypted because server.encryption_key is not set, so anyone who can read the database can sign tokens for any user")
		return nil
	}
	if SigningKeyIsEncrypted(stored) {
		return nil
	}

	sealed, err := sealSigningKey(string(key), enc)
	if err != nil {
		return err
	}
	if swapper, ok := repo.(signingKeySwapper); ok {
		swapped, err := swapper.ReplaceSigningKey(ctx, JWTSigningKeyID, stored, sealed)
		if err != nil {
			return fmt.Errorf("encrypting the stored signing key: %w", err)
		}
		if !swapped {
			log.Info().Msg("Left the stored JWT signing key as it was because another replica changed it first")
			return nil
		}
	} else if err := repo.StoreSigningKey(ctx, JWTSigningKeyID, sealed); err != nil {
		return fmt.Errorf("encrypting the stored signing key: %w", err)
	}
	log.Info().Msg("Encrypted the stored JWT signing key with the server encryption key")
	return nil
}
