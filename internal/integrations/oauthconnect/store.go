package oauthconnect

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/crypto"
)

// store keeps OAuth apps and connections, every secret encrypted with the instance's encryption key the way the GitHub App's are.
type store struct {
	db  *pgxpool.Pool
	enc *crypto.Encryptor
}

type app struct {
	clientID     string
	clientSecret string
}

type connection struct {
	clientID     string
	refreshToken string
	accessToken  string
	expiresAt    *time.Time
}

func (s *store) app(ctx context.Context, pluginID, field string) (*app, error) {
	var a app
	var secret string
	err := s.db.QueryRow(ctx, `SELECT client_id, client_secret FROM community_oauth_apps WHERE plugin_id = $1 AND token_field = $2`, pluginID, field).Scan(&a.clientID, &secret)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the OAuth app of %s: %w", pluginID, err)
	}
	if a.clientSecret, err = s.enc.DecryptString(secret); err != nil {
		return nil, fmt.Errorf("reading the OAuth app of %s: the client secret cannot be decrypted with this Marmot's encryption key", pluginID)
	}
	return &a, nil
}

func (s *store) putApp(ctx context.Context, pluginID, field, clientID, clientSecret, actor string) error {
	secret, err := s.enc.EncryptString(clientSecret)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Connections made through another app cannot be refreshed with this one.
		if _, err := tx.Exec(ctx, `DELETE FROM community_oauth_connections WHERE plugin_id = $1 AND token_field = $2 AND client_id <> $3`, pluginID, field, clientID); err != nil {
			return fmt.Errorf("saving the OAuth app of %s: %w", pluginID, err)
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO community_oauth_apps (plugin_id, token_field, client_id, client_secret, updated_by, updated_at)
			VALUES ($1, $2, $3, $4, $5, NOW())
			ON CONFLICT (plugin_id, token_field) DO UPDATE SET client_id = EXCLUDED.client_id, client_secret = EXCLUDED.client_secret, updated_by = EXCLUDED.updated_by, updated_at = NOW()`,
			pluginID, field, clientID, secret, actor)
		if err != nil {
			return fmt.Errorf("saving the OAuth app of %s: %w", pluginID, err)
		}
		return nil
	})
}

func (s *store) deleteApp(ctx context.Context, pluginID, field string) error {
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM community_oauth_connections WHERE plugin_id = $1 AND token_field = $2`, pluginID, field); err != nil {
			return fmt.Errorf("removing the OAuth connections of %s: %w", pluginID, err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM community_oauth_apps WHERE plugin_id = $1 AND token_field = $2`, pluginID, field); err != nil {
			return fmt.Errorf("removing the OAuth app of %s: %w", pluginID, err)
		}
		return nil
	})
}

func (s *store) encrypt(v string) (string, error) {
	if v == "" {
		return "", nil
	}
	return s.enc.EncryptString(v)
}

func (s *store) decrypt(v string) (string, error) {
	if v == "" {
		return "", nil
	}
	return s.enc.DecryptString(v)
}

func expiry(tok *tokenResponse, now time.Time) *time.Time {
	if tok.ExpiresIn <= 0 {
		return nil
	}
	t := now.Add(time.Duration(tok.ExpiresIn) * time.Second)
	return &t
}

func (s *store) putConnection(ctx context.Context, pluginID, field, clientID string, tok *tokenResponse, now time.Time, actor string) (string, error) {
	refresh, err := s.encrypt(tok.RefreshToken)
	if err != nil {
		return "", err
	}
	access, err := s.encrypt(tok.AccessToken)
	if err != nil {
		return "", err
	}
	id := uuid.NewString()
	_, err = s.db.Exec(ctx, `
		INSERT INTO community_oauth_connections (id, plugin_id, token_field, client_id, refresh_token, access_token, expires_at, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		id, pluginID, field, clientID, refresh, access, expiry(tok, now), actor)
	if err != nil {
		return "", fmt.Errorf("saving the OAuth connection of %s: %w", pluginID, err)
	}
	return id, nil
}

// withConnection locks a connection's row for fn, which returns new tokens to store or nil to keep the row as it is. The connection belongs to the first pipeline that uses it: scheduleID claims an unclaimed one, and a connection another pipeline claimed is refused, as is a claimed one used with no pipeline, such as by a test of settings not yet saved.
func (s *store) withConnection(ctx context.Context, id, scheduleID, pluginID, field string, now time.Time, fn func(*connection) (*tokenResponse, error)) error {
	if _, err := uuid.Parse(id); err != nil {
		return fmt.Errorf("%w: connect %s's %s sign-in again", ErrConnection, pluginID, field)
	}
	return pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		var c connection
		var refresh, access string
		var owner *string
		err := tx.QueryRow(ctx, `SELECT client_id, refresh_token, access_token, expires_at, schedule_id::text FROM community_oauth_connections WHERE id = $1 AND plugin_id = $2 AND token_field = $3 FOR UPDATE`, id, pluginID, field).
			Scan(&c.clientID, &refresh, &access, &c.expiresAt, &owner)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: the connection was removed; connect %s's %s sign-in again", ErrConnection, pluginID, field)
		}
		if err != nil {
			return fmt.Errorf("reading the OAuth connection of %s: %w", pluginID, err)
		}
		switch {
		case owner != nil && *owner != scheduleID:
			return fmt.Errorf("%w: this connection was made for another pipeline; connect %s's %s sign-in again for this one", ErrConnection, pluginID, field)
		case owner == nil && scheduleID != "":
			if _, err := uuid.Parse(scheduleID); err != nil {
				return fmt.Errorf("%w: the pipeline's ID %q is not valid", ErrConnection, scheduleID)
			}
			if _, err := tx.Exec(ctx, `UPDATE community_oauth_connections SET schedule_id = $2 WHERE id = $1`, id, scheduleID); err != nil {
				return fmt.Errorf("binding the OAuth connection of %s to its pipeline: %w", pluginID, err)
			}
		}
		if c.refreshToken, err = s.decrypt(refresh); err != nil {
			return fmt.Errorf("%w: it cannot be decrypted with this Marmot's encryption key", ErrConnection)
		}
		if c.accessToken, err = s.decrypt(access); err != nil {
			return fmt.Errorf("%w: it cannot be decrypted with this Marmot's encryption key", ErrConnection)
		}
		tok, err := fn(&c)
		if err != nil || tok == nil {
			return err
		}
		if refresh, err = s.encrypt(tok.RefreshToken); err != nil {
			return err
		}
		if access, err = s.encrypt(tok.AccessToken); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE community_oauth_connections SET refresh_token = $2, access_token = $3, expires_at = $4, updated_at = NOW() WHERE id = $1`, id, refresh, access, expiry(tok, now))
		return err
	})
}
