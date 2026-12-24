package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestInitMakesThePasswordOnceAndNeverPrintsIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "database-password")
	var said bytes.Buffer
	initCmd.SetOut(&said)
	t.Cleanup(func() { initCmd.SetOut(nil) })
	require.NoError(t, initCmd.RunE(initCmd, []string{path}))
	first, err := os.ReadFile(path) //nolint:gosec // G304: this test's own file
	require.NoError(t, err)
	require.NoError(t, initCmd.RunE(initCmd, []string{path}))
	second, err := os.ReadFile(path) //nolint:gosec // G304: this test's own file
	require.NoError(t, err)
	assert.Equal(t, first, second)
	assert.NotContains(t, said.String(), strings.TrimSpace(string(first)))
	assert.Equal(t, 1, strings.Count(said.String(), "\n"), "a second run says nothing")
}

// A password file that no longer matches the database says which file to put right.
func TestARefusedPasswordNamesItsFile(t *testing.T) {
	cfg := pgtest.TempDB(t).Config().ConnConfig.Copy()
	cfg.Password = "hunter2-refused"
	conn, err := pgxpool.ParseConfig("")
	require.NoError(t, err)
	conn.ConnConfig = cfg
	pool, err := pgxpool.NewWithConfig(t.Context(), conn)
	require.NoError(t, err)
	defer pool.Close()

	err = waitForDatabase(t.Context(), pool, "/run/marmot/database-password")
	require.ErrorContains(t, err, "refused the password in /run/marmot/database-password")
	assert.NotContains(t, err.Error(), "hunter2")
	err = waitForDatabase(t.Context(), pool, "")
	require.ErrorContains(t, err, "pinging database")
}
