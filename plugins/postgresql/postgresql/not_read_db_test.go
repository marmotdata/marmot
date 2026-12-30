package postgresql

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A database that is full answers later, so what Marmot has from it must stay, while one the login may not enter is not worth a word on every run.
func TestADatabaseThatCannotBeReadIsNamed(t *testing.T) {
	conn, raw, _ := testDB(t, "marmot_test_unread")
	ctx := context.Background()
	const role, full, closed = "marmot_test_unread_reader", "marmot_test_unread_full", "marmot_test_unread_closed"
	drop := func() {
		for _, q := range []string{`DROP DATABASE IF EXISTS ` + full, `DROP DATABASE IF EXISTS ` + closed, `DROP ROLE IF EXISTS ` + role} {
			_, _ = conn.Exec(context.Background(), q)
		}
	}
	drop()
	t.Cleanup(drop)
	for _, q := range []string{
		`CREATE ROLE ` + role + ` LOGIN PASSWORD 'reader'`,
		`CREATE DATABASE ` + full + ` CONNECTION LIMIT 0`,
		`CREATE DATABASE ` + closed, `REVOKE CONNECT ON DATABASE ` + closed + ` FROM PUBLIC`,
	} {
		_, err := conn.Exec(ctx, q)
		require.NoError(t, err)
	}
	raw["user"], raw["password"] = role, "reader"

	result, err := (&Source{}).Discover(ctx, raw)
	require.NoError(t, err)

	names := map[string]string{}
	for _, a := range result.Assets {
		if a.Type == "Database" {
			names[*a.Name] = *a.MRN
		}
	}
	assert.Contains(t, names, full)
	assert.Contains(t, names, closed)
	var mine []pluginsdk.NotRead
	for _, part := range result.NotRead {
		assert.NotEqual(t, names[closed], part.Under)
		if part.Under == names[full] {
			mine = append(mine, part)
		}
	}
	require.Len(t, mine, 1)
	assert.Equal(t, `The tables of the database `+full+` could not be read: too many connections for database "`+full+`".`, mine[0].Reason)
}
