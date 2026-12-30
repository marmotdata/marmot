package pgtest

import (
	"context"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOnlyWhatIsLeftIsDropped(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("MARMOT_TEST_POSTGRES_DSN not set")
	}
	ctx := context.Background()
	connect := func(database string) *pgx.Conn {
		config, err := pgx.ParseConfig(dsn)
		require.NoError(t, err)
		if database != "" {
			config.Database = database
		}
		conn, err := pgx.ConnectConfig(ctx, config)
		require.NoError(t, err)
		return conn
	}
	admin := connect("")
	defer admin.Close(ctx)
	// Not this package's own names, as tests of others run beside this one.
	prefix := "marmot_lefttest_" + randomHex(4) + "_"
	exec := func(sql string) {
		_, err := admin.Exec(ctx, sql)
		require.NoError(t, err)
	}
	for _, name := range []string{"idle", "used", "other"} {
		exec("CREATE DATABASE " + prefix + name)
		defer func() { _, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+prefix+name+" WITH (FORCE)") }()
	}
	used := connect(prefix + "used")
	defer used.Close(ctx)
	there := func() []string {
		rows, err := admin.Query(ctx, `SELECT replace(datname, $1, '') FROM pg_database WHERE starts_with(datname, $1) ORDER BY 1`, prefix)
		require.NoError(t, err)
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		return names
	}
	names := "^" + prefix + "(idle|used)$"
	all := []string{"idle", "other", "used"}

	dropLeft(ctx, admin, names, time.Hour)
	assert.Equal(t, all, there(), "none is an hour old")

	busy := connect("")
	defer busy.Close(ctx)
	_, err := busy.Exec(ctx, `SELECT pg_advisory_lock(hashtext($1))`, names)
	require.NoError(t, err)
	dropLeft(ctx, admin, names, 0)
	assert.Equal(t, all, there(), "another process is at it")
	_, err = busy.Exec(ctx, `SELECT pg_advisory_unlock(hashtext($1))`, names)
	require.NoError(t, err)

	dropLeft(ctx, admin, names, 0)
	assert.Equal(t, []string{"other", "used"}, there())
}

func TestOnlyThisPackagesNamesAreItsOwn(t *testing.T) {
	own := regexp.MustCompile(ownNames)
	for _, name := range []string{"marmot_test_" + randomHex(4), "marmot_test_template_" + randomHex(4)} {
		assert.Regexp(t, own, name)
	}
	for _, name := range []string{"postgres", "marmot", "marmot_test_pg_ordinary", "marmot_test_", "marmot_test_0123456789", "my_marmot_test_01234567"} {
		assert.NotRegexp(t, own, name)
	}
}
