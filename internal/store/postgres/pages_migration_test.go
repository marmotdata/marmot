package postgres_test

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// The pages migration goes down to nothing left of it and up again.
func TestPagesMigrationBothWays(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	found, err := filepath.Glob("migrations/*[0-9]_pages.sql")
	require.NoError(t, err)
	require.Len(t, found, 1)
	number, _, _ := strings.Cut(filepath.Base(found[0]), "_")
	version, err := strconv.ParseInt(number, 10, 32)
	require.NoError(t, err)

	left := func() (n int) {
		require.NoError(t, db.QueryRow(ctx, `
			SELECT (SELECT count(*) FROM pg_tables WHERE tablename IN ('pages', 'page_takes', 'page_versions'))
				+ (SELECT count(*) FROM permissions p JOIN role_permissions rp ON rp.permission_id = p.id JOIN roles r ON r.id = rp.role_id
					WHERE p.name IN ('view_pages', 'manage_pages') AND r.name IN ('admin', 'user'))`).Scan(&n))
		return n
	}
	require.Equal(t, 7, left())
	migrateTo(t, db, int32(version-1)) //nolint:gosec // a small number
	require.Zero(t, left())
	migrateTo(t, db, 0)
	require.Equal(t, 7, left())
}
