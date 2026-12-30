package duckdb

import (
	"bufio"
	"context"
	"database/sql"
	"io"
	"os"
	"os/exec"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestMain also stands for another program that writes to a DuckDB file, since DuckDB's lock is one between processes.
func TestMain(m *testing.M) {
	path := os.Getenv("DUCKDB_TEST_WRITE")
	if path == "" {
		os.Exit(m.Run())
	}
	db, err := sql.Open("duckdb", path)
	if err == nil {
		_, err = db.Exec("CREATE TABLE IF NOT EXISTS written(id INTEGER)")
	}
	if err != nil {
		_, _ = os.Stdout.WriteString(err.Error() + "\n")
		os.Exit(1)
	}
	_, _ = os.Stdout.WriteString("writing\n")
	_, _ = io.Copy(io.Discard, os.Stdin)
	_ = db.Close()
	os.Exit(0)
}

// write starts another program that writes to the file, and gives what it said and how to end it.
func write(t *testing.T, path string) (string, func()) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0]) //nolint:gosec // G204: this test's own program
	cmd.Env = append(os.Environ(), "DUCKDB_TEST_WRITE="+path)
	in, err := cmd.StdinPipe()
	require.NoError(t, err)
	out, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	said, _ := bufio.NewReader(out).ReadString('\n')
	return said, func() { _ = in.Close(); _ = cmd.Wait() }
}

func ask(s *Source, path, who string, during func()) error {
	req := pluginsdk.QueryRequest{Statement: "SELECT count(*) FROM orders", MaxRows: 1, Identity: who}
	config := pluginsdk.RawConfig{"path": path}
	if _, err := s.PlanQuery(context.Background(), config, req); err != nil {
		return err
	}
	return s.ExecuteQuery(context.Background(), config, req, func(pluginsdk.QueryResultChunk) error {
		if during != nil {
			during()
		}
		return nil
	})
}

func TestCountingLetsGoOfTheFile(t *testing.T) {
	path := setupTestDatabase(t)
	s := &Source{}
	require.NoError(t, ask(s, path, "marmot", nil))
	said, end := write(t, path)
	end()
	assert.Equal(t, "writing\n", said)
}

func TestCountingLetsGoOfTheFileAfterSomebodysQuery(t *testing.T) {
	path := setupTestDatabase(t)
	s := &Source{}
	require.NoError(t, ask(s, path, "user:ada", func() {
		require.NoError(t, ask(s, path, "marmot", nil))
		said, end := write(t, path)
		end()
		assert.Contains(t, said, "lock", "her query goes on")
	}))
	said, end := write(t, path)
	end()
	assert.Equal(t, "writing\n", said)
}

func TestAFileAnotherProgramWritesIsSaidToBeBusy(t *testing.T) {
	path := setupTestDatabase(t)
	said, end := write(t, path)
	require.Equal(t, "writing\n", said)
	s := &Source{}
	assert.Equal(t, codes.Aborted, status.Code(ask(s, path, "marmot", nil)))
	end()
	require.NoError(t, ask(s, path, "marmot", nil))
}
