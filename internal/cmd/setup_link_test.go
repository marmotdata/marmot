package cmd

import (
	"bytes"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/user"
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

	cfg.Auth.SetupLink = true
	cfg.Auth.SetupLinkCommand = "the way to run setup-link"
	require.NoError(t, prepareSetup(t.Context(), cfg, db))
	assert.Contains(t, logged.String(), cfg.Auth.SetupLinkCommand)
	line, err := setupLink(t.Context(), cfg, db)
	require.NoError(t, err)
	assert.Regexp(t, `^Open this link to choose your password: http://127.0.0.1:8090/setup#[\w-]{43}$`, line)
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
	cfg.Auth.SetupLink = true
	line, err := setupLink(t.Context(), cfg, db)
	require.NoError(t, err)
	assert.Contains(t, line, "/setup#", "nobody has chosen a password yet")
}

// With the setting turned off before the link was used nobody can sign in, so a start has to say how to go on, or give a way in.
func TestSetupTurnedOffBeforeTheClaimSaysHowToGoOn(t *testing.T) {
	db := pgtest.TempDB(t)
	cfg := &config.Config{}
	cfg.Auth.SetupLink = true
	require.NoError(t, prepareSetup(t.Context(), cfg, db))

	var logged bytes.Buffer
	before := log.Logger
	log.Logger = zerolog.New(&logged)
	t.Cleanup(func() { log.Logger = before })
	cfg.Auth.SetupLink = false
	require.NoError(t, prepareSetup(t.Context(), cfg, db))

	assert.Contains(t, logged.String(), setupTurnedOff)
	_, err := setupLink(t.Context(), cfg, db)
	require.EqualError(t, err, setupTurnedOff)
}

// The quick start listens on 127.0.0.1 only, which is not all that localhost can mean.
func TestSetupLinkNamesTheAddressMarmotListensOn(t *testing.T) {
	cfg := &config.Config{}
	cfg.Server.Port = 8090
	cfg.Auth.SetupLink = true
	line, err := setupLink(t.Context(), cfg, pgtest.TempDB(t))
	require.NoError(t, err)
	assert.Contains(t, line, "http://127.0.0.1:8090/setup#")
}
