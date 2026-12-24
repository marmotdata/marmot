package datapage

import (
	"bytes"
	"compress/gzip"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/chacha20poly1305"

	"github.com/marmotdata/marmot/internal/crypto"
)

// ErrNoKey means the server has no encryption key, without which no page is kept.
var ErrNoKey = errors.New("pages need the server's encryption key")

// maxStored is the most a take or a page's parts hold before they are compressed.
const maxStored = 2 << 20

// ErrTooBig is a result too large to keep on a page.
var ErrTooBig = errors.New("the results are too large for a page")

// sealer compresses and encrypts what a page holds, bound to the page and the record it belongs to, so nobody who can write to the database can pass one page's results off as another's.
type sealer struct {
	aead cipher.AEAD
}

// newSealer returns nil without a key.
func newSealer(enc *crypto.Encryptor) (*sealer, error) {
	if enc == nil {
		return nil, nil //nolint:nilnil // a server without a key keeps no pages, which every use checks
	}
	key, err := enc.DeriveKey("pages")
	if err != nil {
		return nil, fmt.Errorf("deriving the key for pages: %w", err)
	}
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, fmt.Errorf("deriving the key for pages: %w", err)
	}
	return &sealer{aead: aead}, nil
}

func (s *sealer) seal(v any, belongsTo string) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("writing a page: %w", err)
	}
	if len(raw) > maxStored {
		return nil, ErrTooBig
	}
	var packed bytes.Buffer
	z := gzip.NewWriter(&packed)
	if _, err := z.Write(raw); err != nil {
		return nil, fmt.Errorf("compressing a page: %w", err)
	}
	if err := z.Close(); err != nil {
		return nil, fmt.Errorf("compressing a page: %w", err)
	}
	nonce := make([]byte, s.aead.NonceSize(), s.aead.NonceSize()+packed.Len()+s.aead.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("sealing a page: %w", err)
	}
	return s.aead.Seal(nonce, nonce, packed.Bytes(), []byte(belongsTo)), nil
}

func (s *sealer) open(sealed []byte, belongsTo string, v any) error {
	n := s.aead.NonceSize()
	if len(sealed) < n {
		return crypto.ErrInvalidCiphertext
	}
	packed, err := s.aead.Open(nil, sealed[:n], sealed[n:], []byte(belongsTo))
	if err != nil {
		return fmt.Errorf("opening a page: %w", err)
	}
	z, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return fmt.Errorf("opening a page: %w", err)
	}
	raw, err := io.ReadAll(io.LimitReader(z, maxStored+1))
	if err != nil {
		return fmt.Errorf("opening a page: %w", err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("reading a page: %w", err)
	}
	return nil
}
