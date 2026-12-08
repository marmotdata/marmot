package githubapp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/crypto"
)

// settingsKey holds the App in instance_settings.
const settingsKey = "integrations.github_app"

// record is the App as stored. The client secret and private key are encrypted with the instance's encryption key; everything else is public on GitHub anyway. An AppID of zero means no App is set up.
type record struct {
	AppID        int64     `json:"app_id"`
	Slug         string    `json:"slug"`
	Name         string    `json:"name"`
	Owner        string    `json:"owner"`
	OwnerType    string    `json:"owner_type,omitempty"`
	HTMLURL      string    `json:"html_url"`
	ClientID     string    `json:"client_id"`
	ClientSecret string    `json:"client_secret"`
	PrivateKey   string    `json:"private_key"`
	SetUpBy      string    `json:"set_up_by,omitempty"`
	SetUpAt      time.Time `json:"set_up_at"`
}

// secrets are a record's decrypted credentials, held only in memory.
type secrets struct {
	clientSecret string
	privateKey   []byte
}

type store struct {
	settings settings.Store
	enc      *crypto.Encryptor
}

func (s *store) get(ctx context.Context) (*record, error) {
	var rec record
	found, err := s.settings.Get(ctx, settingsKey, &rec)
	if err != nil {
		return nil, err
	}
	if !found || rec.AppID <= 0 {
		return nil, nil
	}
	return &rec, nil
}

func (s *store) secrets(rec *record) (*secrets, error) {
	clientSecret, err := s.enc.DecryptString(rec.ClientSecret)
	if err != nil {
		return nil, errors.New("decrypting the GitHub App's client secret failed; was the encryption key changed?")
	}
	key, err := s.enc.Decrypt(rec.PrivateKey)
	if err != nil {
		return nil, errors.New("decrypting the GitHub App's private key failed; was the encryption key changed?")
	}
	return &secrets{clientSecret: clientSecret, privateKey: key}, nil
}

func (s *store) put(ctx context.Context, rec record, sec secrets, by string) error {
	var err error
	if rec.ClientSecret, err = s.enc.EncryptString(sec.clientSecret); err != nil {
		return fmt.Errorf("encrypting the client secret: %w", err)
	}
	if rec.PrivateKey, err = s.enc.Encrypt(sec.privateKey); err != nil {
		return fmt.Errorf("encrypting the private key: %w", err)
	}
	rec.SetUpBy = by
	return s.settings.Set(ctx, settingsKey, rec, by)
}

func (s *store) remove(ctx context.Context, by string) error {
	return s.settings.Set(ctx, settingsKey, record{}, by)
}
