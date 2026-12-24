package cmd

import (
	"bytes"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

func TestSetupLinkIsForTheAddressPeopleUse(t *testing.T) {
	db := pgtest.TempDB(t)
	var logged bytes.Buffer
	before := log.Logger
	log.Logger = zerolog.New(&logged)
	t.Cleanup(func() { log.Logger = before })

	cfg := &config.Config{}
	cfg.Server.Port = 8090
	require.NoError(t, prepareSetup(t.Context(), cfg, db))
	setup := user.NewSetup(db)
	pending, err := setup.Pending(t.Context())
	require.NoError(t, err)
	assert.False(t, pending, "without the setting nothing changes")
	assert.Empty(t, logged.String())

	cfg.Auth.SetupLink = new(true)
	cfg.Auth.SetupLinkCommand = "the way to run setup-link"
	require.NoError(t, prepareSetup(t.Context(), cfg, db))
	assert.Contains(t, logged.String(), cfg.Auth.SetupLinkCommand)
	line, err := setupLink(t.Context(), cfg, db)
	require.NoError(t, err)
	assert.Regexp(t, `^Open this link to choose your password: http://127.0.0.1:8090/setup#[\w-]{43}$`, line)
	cfg.Server.TLS = &config.ServerTLSConfig{}
	line, err = setupLink(t.Context(), cfg, db)
	require.NoError(t, err)
	assert.Contains(t, line, " https://127.0.0.1:8090/setup#", "it answers nothing else")
	cfg.Server.RootURL = "https://marmot.example.com/"
	line, err = setupLink(t.Context(), cfg, db)
	require.NoError(t, err)
	assert.Contains(t, line, "https://marmot.example.com/setup#")

	_, err = db.Exec(t.Context(), `UPDATE users SET password_hash = 'set', must_change_password = false WHERE username = 'admin'`)
	require.NoError(t, err)
	line, err = setupLink(t.Context(), cfg, db)
	require.NoError(t, err)
	assert.Equal(t, "Marmot is set up. Sign in at https://marmot.example.com", line)
}

// The tables are there about a second before Prepare has run, so someone who asks for a link right after `docker compose up -d` lands here.
func TestSetupLinkBeforeTheServerIsReady(t *testing.T) {
	db := pgtest.TempDB(t)
	cfg := &config.Config{}
	cfg.Server.Port = 8080
	cfg.Auth.SetupLink = new(true)
	line, err := setupLink(t.Context(), cfg, db)
	require.NoError(t, err)
	assert.Contains(t, line, "/setup#", "nobody has chosen a password yet")
}

// With the setting turned off before the link was used nobody can sign in, so a start has to say how to go on, or give a way in.
func TestSetupTurnedOffBeforeTheClaimSaysHowToGoOn(t *testing.T) {
	db := pgtest.TempDB(t)
	cfg := &config.Config{}
	cfg.Auth.SetupLink = new(true)
	require.NoError(t, prepareSetup(t.Context(), cfg, db))

	var logged bytes.Buffer
	before := log.Logger
	log.Logger = zerolog.New(&logged)
	t.Cleanup(func() { log.Logger = before })
	cfg.Auth.SetupLink = new(false)
	require.NoError(t, prepareSetup(t.Context(), cfg, db))

	assert.Contains(t, logged.String(), setupTurnedOff)
	_, err := setupLink(t.Context(), cfg, db)
	require.EqualError(t, err, setupTurnedOff)
}

// The quick start listens on 127.0.0.1 only, which is not all that localhost can mean.
func TestSetupLinkNamesTheAddressMarmotListensOn(t *testing.T) {
	cfg := &config.Config{}
	cfg.Server.Port = 8090
	cfg.Auth.SetupLink = new(true)
	line, err := setupLink(t.Context(), cfg, pgtest.TempDB(t))
	require.NoError(t, err)
	assert.Contains(t, line, "http://127.0.0.1:8090/setup#")
}

func TestANewDatabaseHasNoKnownPassword(t *testing.T) {
	hash := func(db *pgxpool.Pool) (is *string) {
		require.NoError(t, db.QueryRow(t.Context(), `SELECT password_hash FROM users WHERE username = 'admin'`).Scan(&is))
		return is
	}
	cfg := &config.Config{}
	cfg.Server.Port = 8080

	db := pgtest.EmptyDB(t)
	require.NoError(t, postgres.NewSetup(db).WithoutFirstPassword().Initialize(t.Context()))
	assert.Nil(t, hash(db), "before anything else of the server has run")
	require.NoError(t, prepareSetup(t.Context(), cfg, db))
	line, err := setupLink(t.Context(), cfg, db)
	require.NoError(t, err)
	assert.Contains(t, line, "/setup#")

	// One in use, whose admin may have the first password still because people come in another way, or because a script signs in with it.
	db = pgtest.TempDB(t)
	before := hash(db)
	require.NotNil(t, before)
	require.NoError(t, postgres.NewSetup(db).WithoutFirstPassword().Initialize(t.Context()))
	require.NoError(t, prepareSetup(t.Context(), cfg, db))
	line, err = setupLink(t.Context(), cfg, db)
	require.NoError(t, err)
	assert.Equal(t, "Marmot is set up. Sign in at http://127.0.0.1:8080", line)
	assert.Equal(t, before, hash(db))
}
