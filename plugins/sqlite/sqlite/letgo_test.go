package sqlite

import (
	"database/sql"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestCountingLetsGoOfTheFile(t *testing.T) {
	config := pluginsdk.RawConfig{"path": newQueryTestDB(t)}
	s := &Source{}
	ask := func(who string, during func()) {
		req := pluginsdk.QueryRequest{Statement: "SELECT count(*) FROM orders", MaxRows: 1, Identity: who}
		_, err := s.PlanQuery(t.Context(), config, req)
		require.NoError(t, err)
		require.NoError(t, s.ExecuteQuery(t.Context(), config, req, func(pluginsdk.QueryResultChunk) error {
			during()
			return nil
		}))
	}
	ask("marmot", func() {})
	assert.Empty(t, s.query.conns)
	ask("user:ada", func() { ask("marmot", func() {}) })
	assert.Empty(t, s.query.conns, "whoever uses it last closes it")
	ask("user:ada", func() {})
	assert.Len(t, s.query.conns, 1, "a person's next query uses it again")
}

func TestAFileAnotherProgramWritesIsSaidToBeBusy(t *testing.T) {
	path := newQueryTestDB(t)
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.Exec("BEGIN EXCLUSIVE")
	require.NoError(t, err)
	req := pluginsdk.QueryRequest{Statement: "SELECT count(*) FROM orders", MaxRows: 1, Identity: "marmot"}
	_, err = (&Source{}).PlanQuery(t.Context(), pluginsdk.RawConfig{"path": path}, req)
	assert.Equal(t, codes.Aborted, status.Code(err), "%v", err)
}
