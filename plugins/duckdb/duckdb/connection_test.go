package duckdb

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// makeFile writes a database with one table under a name the driver may misread.
func makeFile(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain")
	db, err := sql.Open("duckdb", plain)
	require.NoError(t, err)
	_, err = db.Exec("CREATE TABLE orders (id INTEGER); INSERT INTO orders VALUES (7)")
	require.NoError(t, err)
	require.NoError(t, db.Close())
	path := filepath.Join(dir, name)
	require.NoError(t, os.Rename(plain, path))
	return path
}

func TestOpenReadOnly_NoFileNameChangesTheSettings(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{
		"shop.db", "shop#1.db", "memory.d#b", "main.d#b", `it's "odd"#.db`,
	} {
		t.Run(name, func(t *testing.T) {
			path := makeFile(t, name)
			db, err := openReadOnly(path)
			require.NoError(t, err)
			defer db.Close()
			again, err := openReadOnly(path)
			require.NoError(t, err)
			defer again.Close()
			require.NoError(t, again.PingContext(ctx))

			// Two connections at once, as the pool opens for data queries
			for range 2 {
				conn, err := db.Conn(ctx)
				require.NoError(t, err)
				defer conn.Close()

				var id int
				require.NoError(t, conn.QueryRowContext(ctx, "SELECT id FROM orders").Scan(&id))
				assert.Equal(t, 7, id)
				for _, statement := range []string{
					"INSERT INTO orders VALUES (8)",
					"CREATE TABLE other (id INTEGER)",
					"SELECT * FROM read_text('/etc/hostname')",
					"ATTACH '" + filepath.Join(t.TempDir(), "new.db") + "'",
					"ATTACH ':memory:' AS other",
					"SET enable_external_access = true",
					"SET lock_configuration = false",
				} {
					_, err := conn.ExecContext(ctx, statement)
					require.Error(t, err, statement)
				}
			}
		})
	}
}

func TestDiscover_ReadsAFileWithAHashInItsName(t *testing.T) {
	result, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"path": makeFile(t, "shop#1.db")})
	require.NoError(t, err)

	require.Len(t, result.Assets, 1)
	assert.Equal(t, "orders", *result.Assets[0].Name)
}

func TestOpenReadOnly_TakesNoSettingsFromThePath(t *testing.T) {
	_, err := openReadOnly(makeFile(t, "shop.db") + "?access_mode=read_write&enable_external_access=true")
	require.ErrorContains(t, err, "?")
}

func TestExecuteQuery_LeavesTheFileAsItIs(t *testing.T) {
	path := makeFile(t, "shop#1.db")
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	raw := pluginsdk.RawConfig{"path": path}
	for _, statement := range []string{
		`SELECT E'\''; DELETE FROM orders; SELECT 1 --'`,
		"SELECT $$'$$; USE memory; DETACH shop_1; SELECT 1 --'",
		"SELECT 1 /* /* */ ' */; DROP TABLE orders; SELECT 1 --'",
	} {
		s := &Source{}
		_, err := s.PlanQuery(context.Background(), raw, pluginsdk.QueryRequest{Statement: statement})
		require.ErrorIs(t, err, errReadOnly)
		err = s.ExecuteQuery(context.Background(), raw, pluginsdk.QueryRequest{Statement: statement}, func(pluginsdk.QueryResultChunk) error { return nil })
		require.ErrorIs(t, err, errReadOnly)
	}
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

func TestOpenReadOnly_RemovesItsLink(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	db, err := openReadOnly(makeFile(t, "shop#1.db"))
	require.NoError(t, err)
	require.NoError(t, db.Ping())
	require.NoError(t, db.Close())
	left, err := os.ReadDir(os.TempDir())
	require.NoError(t, err)
	for _, entry := range left {
		assert.NotContains(t, entry.Name(), "marmot-duckdb-")
	}
}

func TestOpenReadOnly_ReadsWhatIsNotYetInTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shop.db")
	writer, err := sql.Open("duckdb", path)
	require.NoError(t, err)
	for _, statement := range []string{"SET wal_autocheckpoint = '1TB'", "CREATE TABLE orders (id INTEGER)", "CHECKPOINT", "INSERT INTO orders VALUES (7)"} {
		_, err = writer.Exec(statement)
		require.NoError(t, err)
	}
	// A copy taken while the writer is at work, which leaves its last change beside the file
	copied := filepath.Join(t.TempDir(), "shop#1.db")
	for _, suffix := range []string{"", ".wal"} {
		data, err := os.ReadFile(path + suffix)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(copied+suffix, data, 0o600))
	}
	require.NoError(t, writer.Close())

	db, err := openReadOnly(copied)
	require.NoError(t, err)
	defer db.Close()
	var id int
	require.NoError(t, db.QueryRow("SELECT id FROM orders").Scan(&id))
	assert.Equal(t, 7, id)
}

func TestOpenReadOnly_MakesNoFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing#1.db")
	_, err := openReadOnly(path)
	require.Error(t, err)
	assert.NoFileExists(t, path)
}
