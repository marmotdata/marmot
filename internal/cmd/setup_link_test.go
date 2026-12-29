package cmd

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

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

func TestANewDatabaseTakesThePasswordFromAFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "password")
	read := func() (string, error) { return hashAdminPassword(file) }
	db := pgtest.EmptyDB(t)
	start := func() error { return postgres.NewSetup(db).WithFirstPassword(read).Initialize(t.Context()) }

	require.ErrorIs(t, start(), fs.ErrNotExist)
	notText := "auth.admin_password_file: the file " + file + " is not plain text: save the password on one line without tabs, as UTF-8 without a byte order mark"
	for content, want := range map[string]string{
		"\n":                             "auth.admin_password_file: the file " + file + " is empty: put the password for admin in it",
		"\ufeffchosen by a machine":      notText,
		"c\x00h\x00o\x00s\x00e\x00n\x00": notText,
		"\xff\xfec\x00h\x00o\x00s\x00":   notText,
		"too few":                        "auth.admin_password_file: the password in " + file + " must be at least 8 characters",
	} {
		require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
		require.EqualError(t, start(), want)
	}
	require.NoError(t, os.WriteFile(file, []byte("chosen by a machine\n"), 0o600))
	require.NoError(t, start())
	var hash string
	var change bool
	require.NoError(t, db.QueryRow(t.Context(), `SELECT password_hash, must_change_password FROM users WHERE username = 'admin'`).Scan(&hash, &change))
	require.NoError(t, bcrypt.CompareHashAndPassword([]byte(hash), []byte("chosen by a machine")))
	assert.False(t, change, "it was chosen for this Marmot")
	line, err := setupLink(t.Context(), &config.Config{}, db)
	require.NoError(t, err)
	assert.Contains(t, line, "Marmot is set up")

	require.NoError(t, os.Remove(file))
	require.NoError(t, start(), "it counts only for a new database")
}

func TestAPasswordFileTheDatabaseDoesNotNeedIsSaid(t *testing.T) {
	db := pgtest.EmptyDB(t)
	conn := db.Config().ConnConfig
	cfg := &config.Config{}
	cfg.Database.Host, cfg.Database.Port, cfg.Database.Name = conn.Host, int(conn.Port), conn.Database
	cfg.Database.User, cfg.Database.Password, cfg.Database.SSLMode = conn.User, conn.Password, "disable"
	cfg.Database.MaxConns = 2
	cfg.Auth.AdminPasswordFile = filepath.Join(t.TempDir(), "password")
	require.NoError(t, os.WriteFile(cfg.Auth.AdminPasswordFile, []byte("chosen by a machine"), 0o600))

	before := log.Logger
	t.Cleanup(func() { log.Logger = before })
	start := func() string {
		var said bytes.Buffer
		log.Logger = zerolog.New(&said)
		pool, err := initializeDatabase(t.Context(), cfg)
		require.NoError(t, err)
		pool.Close()
		return said.String()
	}
	const unused = "auth.admin_password_file" + passwordUnusedHas
	assert.NotContains(t, start(), unused)
	assert.Equal(t, 1, strings.Count(start(), unused))
	cfg.Auth.AdminPasswordFile = ""
	assert.NotContains(t, start(), unused)

	cfg.Auth.AdminPassword = "another password of mine"
	said := start()
	assert.Equal(t, 1, strings.Count(said, "auth.admin_password"+passwordUnusedHas))
	assert.NotContains(t, said, cfg.Auth.AdminPassword)
	var hash string
	require.NoError(t, db.QueryRow(t.Context(), `SELECT password_hash FROM users WHERE username = 'admin'`).Scan(&hash))
	require.NoError(t, bcrypt.CompareHashAndPassword([]byte(hash), []byte("chosen by a machine")), "changing it later resets nothing")
}

func TestANewDatabaseTakesThePasswordFromTheEnvironment(t *testing.T) {
	db := pgtest.EmptyDB(t)
	cfg := &config.Config{}
	cfg.Auth.FirstVisitorSetup = true
	start := func() error {
		_, hash := firstPassword(cfg)
		return postgres.NewSetup(db).WithFirstPassword(hash).Initialize(t.Context())
	}
	for password, want := range map[string]string{
		"too few":                  "auth.admin_password: the password must be at least 8 characters",
		strings.Repeat("ab", 37):   "auth.admin_password: the password must be at most 72 bytes",
		"on two lines\nof the one": "auth.admin_password: the password is not plain text: put it on one line without tabs",
	} {
		cfg.Auth.AdminPassword = password
		require.EqualError(t, start(), want)
	}
	cfg.Auth.AdminPassword = "chosen by a person"
	require.NoError(t, start())
	var hash string
	var change bool
	require.NoError(t, db.QueryRow(t.Context(), `SELECT password_hash, must_change_password FROM users WHERE username = 'admin'`).Scan(&hash, &change))
	require.NoError(t, bcrypt.CompareHashAndPassword([]byte(hash), []byte("chosen by a person")))
	assert.False(t, change)
	_, known, err := user.NewSetup(db).Open(t.Context())
	require.NoError(t, err)
	assert.False(t, known, "there is nothing to set up")
}

func TestAnEmptyPasswordVariableIsSaid(t *testing.T) {
	before := log.Logger
	t.Cleanup(func() { log.Logger = before })
	var said bytes.Buffer
	log.Logger = zerolog.New(&said)
	t.Setenv(passwordVariable, "a password of my own")
	firstPassword(&config.Config{})
	assert.Empty(t, said.String())
	t.Setenv(passwordVariable, "")
	_, hash := firstPassword(&config.Config{})
	assert.Nil(t, hash)
	assert.Contains(t, said.String(), passwordVariable+" is empty")
}

func TestAStartSaysThatTheSetupPageIsOpen(t *testing.T) {
	db := pgtest.EmptyDB(t)
	require.NoError(t, postgres.NewSetup(db).WithoutFirstPassword().Initialize(t.Context()))
	cfg := &config.Config{}
	before := log.Logger
	t.Cleanup(func() { log.Logger = before })
	start := func() string {
		var said bytes.Buffer
		log.Logger = zerolog.New(&said)
		require.NoError(t, prepareSetup(t.Context(), cfg, db))
		return said.String()
	}
	const open = "For the next 30 minutes whoever opens it first chooses the password"
	assert.NotContains(t, start(), open)
	cfg.Auth.FirstVisitorSetup = true
	assert.Contains(t, start(), open)
	_, err := db.Exec(t.Context(), `UPDATE system_secrets SET created_at = NOW() - INTERVAL '29 minutes 30 seconds' WHERE key = 'setup_open'`)
	require.NoError(t, err)
	assert.Contains(t, start(), "For the next minute whoever opens it first")
	_, err = db.Exec(t.Context(), `UPDATE system_secrets SET created_at = NOW() - INTERVAL '31 minutes' WHERE key = 'setup_open'`)
	require.NoError(t, err)
	assert.NotContains(t, start(), "whoever opens it first")
}

func TestAPasswordGivenAfterTheFirstStartCounts(t *testing.T) {
	db := pgtest.EmptyDB(t)
	conn := db.Config().ConnConfig
	cfg := &config.Config{}
	cfg.Database.Host, cfg.Database.Port, cfg.Database.Name = conn.Host, int(conn.Port), conn.Database
	cfg.Database.User, cfg.Database.Password, cfg.Database.SSLMode = conn.User, conn.Password, "disable"
	cfg.Database.MaxConns = 2
	before := log.Logger
	t.Cleanup(func() { log.Logger = before })
	start := func() (string, error) {
		var said bytes.Buffer
		log.Logger = zerolog.New(&said)
		pool, err := initializeDatabase(t.Context(), cfg)
		if err == nil {
			pool.Close()
		}
		return said.String(), err
	}
	_, err := start()
	require.NoError(t, err)

	cfg.Auth.AdminPassword = "too few"
	_, err = start()
	require.EqualError(t, err, "auth.admin_password: the password must be at least 8 characters")
	cfg.Auth.AdminPassword = "chosen by a person"
	said, err := start()
	require.NoError(t, err)
	assert.Contains(t, said, "now has the one in auth.admin_password")
	assert.NotContains(t, said, cfg.Auth.AdminPassword)
	pending, err := user.NewSetup(db).Pending(t.Context())
	require.NoError(t, err)
	assert.False(t, pending)
	said, err = start()
	require.NoError(t, err)
	assert.Contains(t, said, "auth.admin_password"+passwordUnusedHas)
}

// A Marmot that 0.16.3 made has the password admin, which the operator who gives another one takes to be gone.
func TestAGivenPasswordReplacesTheDocumentedOneWhateverSetupLinkSays(t *testing.T) {
	for name, link := range map[string]*bool{"unset": nil, "on": new(true), "off": new(false)} {
		t.Run(name, func(t *testing.T) {
			db := pgtest.TempDB(t)
			cfg := &config.Config{}
			cfg.Auth.SetupLink = link
			cfg.Auth.AdminPassword = "chosen by a person"
			before := log.Logger
			t.Cleanup(func() { log.Logger = before })
			var said bytes.Buffer
			log.Logger = zerolog.New(&said)
			setting, hash := firstPassword(cfg)
			require.NoError(t, setGivenPassword(t.Context(), db, setting, hash))
			require.NoError(t, prepareSetup(t.Context(), cfg, db))
			var stored string
			require.NoError(t, db.QueryRow(t.Context(), `SELECT password_hash FROM users WHERE username = 'admin'`).Scan(&stored))
			require.NoError(t, bcrypt.CompareHashAndPassword([]byte(stored), []byte("chosen by a person")))
			assert.Contains(t, said.String(), "admin still had the password from the documentation and now has the one in auth.admin_password")
			assert.NotContains(t, said.String(), cfg.Auth.AdminPassword)
		})
	}
}

func TestAnUnusedPasswordSaysWhichReasonItWas(t *testing.T) {
	db := pgtest.EmptyDB(t)
	require.NoError(t, postgres.NewSetup(db).WithoutFirstPassword().Initialize(t.Context()))
	before := log.Logger
	t.Cleanup(func() { log.Logger = before })
	never := func() (string, error) { return "", errors.New("the password was asked for") }
	for _, step := range []struct{ change, said string }{
		{`WITH u AS (INSERT INTO users (username, name) VALUES ('mary', 'Mary') RETURNING id) INSERT INTO user_roles (user_id, role_id) SELECT u.id, r.id FROM u, roles r WHERE r.name = 'admin'`, passwordUnusedOther},
		{`UPDATE users SET password_hash = 'chosen' WHERE username = 'admin'`, passwordUnusedHas},
		{`UPDATE users SET active = false WHERE username = 'admin'`, passwordUnusedNone},
	} {
		_, err := db.Exec(t.Context(), step.change)
		require.NoError(t, err)
		var said bytes.Buffer
		log.Logger = zerolog.New(&said)
		require.NoError(t, setGivenPassword(t.Context(), db, "auth.admin_password", never))
		assert.Contains(t, said.String(), "auth.admin_password"+step.said)
	}
}
