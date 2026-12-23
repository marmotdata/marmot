package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/workloadidentity"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

func keyFileConfig(path string) *config.Config {
	cfg := &config.Config{}
	cfg.Server.EncryptionKeyFile = path
	return cfg
}

// startWith does what a start does with the key: reads or makes the file, then readies the signing key.
func startWith(t *testing.T, cfg *config.Config, db *pgxpool.Pool) error {
	t.Helper()
	if err := useEncryptionKeyFile(t.Context(), cfg, db); err != nil {
		return err
	}
	enc, err := runs.GetEncryptor(cfg)
	require.NoError(t, err)
	return auth.PrepareSigningKey(t.Context(), auth.NewPostgresRepository(db), enc)
}

func TestEncryptionKeyFileIsMadeOnceAndNeverReplaced(t *testing.T) {
	var logged bytes.Buffer
	before := log.Logger
	log.Logger = zerolog.New(&logged)
	t.Cleanup(func() { log.Logger = before })

	db := pgtest.TempDB(t)
	path := filepath.Join(t.TempDir(), "encryption.key")
	first := keyFileConfig(path)
	require.NoError(t, startWith(t, first, db))
	require.NotEmpty(t, first.Server.EncryptionKey)

	second := keyFileConfig(path)
	require.NoError(t, startWith(t, second, db))
	assert.Equal(t, first.Server.EncryptionKey, second.Server.EncryptionKey)
	assert.NotContains(t, logged.String(), first.Server.EncryptionKey)

	require.NoError(t, os.Remove(path))
	lost := keyFileConfig(path)
	err := startWith(t, lost, db)
	require.ErrorContains(t, err, "Put the key it was used with in that file")
	assert.Empty(t, lost.Server.EncryptionKey)
	assert.NoFileExists(t, path)

	// The documented way on when the key is lost for good.
	_, err = db.Exec(t.Context(), `DELETE FROM system_secrets WHERE key = 'jwt_signing_key'`)
	require.NoError(t, err)
	require.NoError(t, startWith(t, keyFileConfig(path), db))
}

// Deleting only the session signing key is not enough when another key Marmot made for itself is encrypted, because the server would fail on that one with a new key already in place.
func TestEncryptionKeyFileIsNotMadeWhileWorkloadKeysAreEncrypted(t *testing.T) {
	db := pgtest.TempDB(t)
	path := filepath.Join(t.TempDir(), "encryption.key")
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	enc, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	store := workloadidentity.EncryptedKeyStore{Inner: auth.NewPostgresRepository(db), Encryptor: enc}
	require.NoError(t, store.StoreSigningKey(t.Context(), "workload_identity_signing_keys", `{"keys":[]}`))
	require.ErrorContains(t, startWith(t, keyFileConfig(path), db), "Put the key it was used with in that file")
	assert.NoFileExists(t, path)
}

func TestEncryptionKeyFileWithAnotherKeyIsRefused(t *testing.T) {
	db := pgtest.TempDB(t)
	dir := t.TempDir()
	require.NoError(t, startWith(t, keyFileConfig(filepath.Join(dir, "one.key")), db))
	_, _, err := crypto.CreateKeyFile(filepath.Join(dir, "two.key"))
	require.NoError(t, err)
	require.ErrorIs(t, startWith(t, keyFileConfig(filepath.Join(dir, "two.key")), db), auth.ErrSigningKeyUnreadable)
}

func TestEncryptionKeyFileUnsetChangesNothing(t *testing.T) {
	cfg := &config.Config{}
	cfg.Server.EncryptionKey = "its own"
	require.NoError(t, useEncryptionKeyFile(context.Background(), cfg, nil))
	assert.Equal(t, "its own", cfg.Server.EncryptionKey)
}

// A release before 0.15 encrypted credentials and left the signing key in the clear, as one without a key still does.
func TestEncryptionKeyFileOnADatabaseWithAPlainSigningKey(t *testing.T) {
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	enc, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	sealed, err := enc.EncryptString("a password")
	require.NoError(t, err)

	const schedule = `INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression) VALUES ('warehouse', 'postgresql', $1, '')`
	for name, tc := range map[string]struct {
		insert string
		value  any
		refuse bool
	}{
		"credentials in the clear": {schedule, map[string]any{"password": "a password"}, false},
		"encrypted credentials":    {schedule, map[string]any{"auth": []any{map[string]any{"password": sealed}}}, true},
		"encrypted webhook": {`WITH team AS (INSERT INTO teams (name) VALUES ('data') RETURNING id)
			INSERT INTO team_webhooks (team_id, name, provider, webhook_url) SELECT id, 'alerts', 'slack', $1 FROM team`, sealed, true},
	} {
		t.Run(name, func(t *testing.T) {
			db := pgtest.TempDB(t)
			require.NoError(t, auth.PrepareSigningKey(t.Context(), auth.NewPostgresRepository(db), nil))
			_, err := db.Exec(t.Context(), tc.insert, tc.value)
			require.NoError(t, err)
			path := filepath.Join(t.TempDir(), "encryption.key")
			err = startWith(t, keyFileConfig(path), db)
			if tc.refuse {
				require.ErrorContains(t, err, "holds secrets that look encrypted")
				assert.NoFileExists(t, path)
				return
			}
			require.NoError(t, err)
		})
	}
}
