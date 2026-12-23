package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/pkg/config"
)

// useEncryptionKeyFile sets the encryption key from server.encryption_key_file, making the file when there is none and nothing in the database was encrypted before. Without the setting it does nothing.
func useEncryptionKeyFile(ctx context.Context, cfg *config.Config, db *pgxpool.Pool) error {
	path := cfg.Server.EncryptionKeyFile
	if path == "" {
		return nil
	}
	// Asked before the file is looked for: another server starting now writes its file before it encrypts anything, so an encrypted database without a file is never one still being set up.
	encrypted, err := holdsEncryptedSecrets(ctx, db)
	if err != nil {
		return fmt.Errorf("checking for stored secrets before using server.encryption_key_file: %w", err)
	}
	key, err := crypto.ReadKeyFile(path)
	if errors.Is(err, crypto.ErrNoKeyFile) {
		if encrypted {
			return fmt.Errorf("server.encryption_key_file: %w, and this database already holds secrets encrypted with a key, so Marmot has not made a new one. Put the key it was used with in that file. If the key is lost, see https://marmotdata.io/docs/Configure#session-signing-key", err)
		}
		var created bool
		if key, created, err = crypto.CreateKeyFile(path); created {
			log.Info().Str("file", path).Msg("Made an encryption key. Back this file up as well as the database, because a restore needs both")
		}
	}
	if err != nil {
		return fmt.Errorf("server.encryption_key_file: %w", err)
	}
	// Only a warning, since a secret mounted by an orchestrator is often readable by more than its user.
	if info, err := os.Stat(path); err == nil && info.Mode().Perm()&0o027 != 0 {
		log.Warn().Str("file", path).Msg("Other users of this machine can read or change the encryption key file. Set its mode to 0600")
	}
	cfg.Server.EncryptionKey = key
	return nil
}

// holdsEncryptedSecrets reports whether the database was used with an encryption key. The session signing key tells: a server with an encryption key stores it encrypted. One stored in the clear may also come from a release before 0.15, which encrypted only the secrets looked at here. No signing key at all is a new database, or an administrator who deleted it to start again with a new encryption key.
func holdsEncryptedSecrets(ctx context.Context, db *pgxpool.Pool) (bool, error) {
	var stored string
	err := db.QueryRow(ctx, `SELECT value FROM system_secrets WHERE key = $1`, auth.JWTSigningKeyID).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if auth.SigningKeyIsEncrypted(stored) {
		return true, nil
	}

	var servingKeys bool
	if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM plugin_serve_keys WHERE ca_key IS NOT NULL OR signing_key IS NOT NULL)`).Scan(&servingKeys); err != nil || servingKeys {
		return servingKeys, err
	}
	rows, err := db.Query(ctx, `
		SELECT webhook_url FROM team_webhooks
		UNION ALL
		SELECT value #>> '{}' FROM ingestion_schedules, jsonb_path_query(config, '$.** ? (@.type() == "string")') AS value`)
	if err != nil {
		return false, err
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, err
	}
	for _, value := range values {
		if crypto.LooksEncrypted(value) {
			return true, nil
		}
	}
	return false, nil
}
