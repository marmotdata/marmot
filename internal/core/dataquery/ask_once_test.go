package dataquery

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/plugin"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// answering is a source that fails with err, at once or only when its rows are read.
type answering struct {
	QueryRunner
	err     error
	reading bool
	asked   []string
}

func (a *answering) ExecuteQuery(_ context.Context, _ string, _ map[string]any, req pluginsdk.QueryRequest) (pluginsdk.QueryStream, error) {
	a.asked = append(a.asked, req.Statement)
	if a.err != nil && !a.reading {
		return nil, a.err
	}
	return a, nil
}

func (a *answering) Recv() (*pluginsdk.QueryResultChunk, error) {
	if a.err != nil {
		return nil, a.err
	}
	return nil, io.EOF
}

func (a *answering) Close() error { return nil }

func TestQueryWarning(t *testing.T) {
	spec := []pluginsdk.ConfigField{{Name: "user", Label: "User"}, {Name: "query_database", Label: "Query Database"}}
	config := map[string]any{"user": "reader", "query_database": "shoop"}
	missing := status.Error(codes.Unknown, "user=reader:\n\tdatabase \"shoop\" does not exist.")
	ask := func(a *answering, pluginID string, config map[string]any) string {
		return QueryWarning(t.Context(), a, pluginID, config, spec, plugin.SecretRedactor([]string{"two  words."}))
	}

	want := `The source can be read, but a query to it failed just now, so check Query Database: user=reader: database "shoop" does not exist.`
	assert.Equal(t, want, ask(&answering{err: missing}, "postgresql", config))
	assert.Equal(t, want, ask(&answering{err: missing, reading: true}, "postgresql", config), "some engines answer only when the rows are read")
	assert.Equal(t, "The source can be read, but a query to it failed just now: no warehouse is set.", ask(&answering{err: errors.New("no warehouse is set")}, "snowflake", config))

	assert.Equal(t, "The source can be read, but a query to it failed just now: password [redacted] is wrong.", ask(&answering{err: errors.New("password two  words. is wrong")}, "mysql", config))
	assert.NotContains(t, ask(&answering{err: errors.New("failed to connect to `user=reader database=shoop`: shoop.example.com: connection reset by peer")}, "postgresql", config), "Query Database")

	works := &answering{}
	assert.Empty(t, ask(works, "oracle", config))
	assert.Equal(t, []string{"SELECT 1 FROM dual"}, works.asked)
	assert.Empty(t, ask(&answering{err: status.Error(codes.DeadlineExceeded, "slow")}, "snowflake", config), "a warehouse that is waking up may well answer later")

	unasked := &answering{err: missing}
	assert.Empty(t, ask(unasked, "salesforce", config), "its language has no constants")
	assert.Empty(t, ask(unasked, "databricks", config), "it would start a warehouse")
	assert.Empty(t, ask(unasked, "dremio", config), "it would start an engine")
	assert.Empty(t, unasked.asked)
}
