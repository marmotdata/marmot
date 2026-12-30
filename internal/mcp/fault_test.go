package mcp

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/pkg/config"
)

func TestAToolThatPanicsAnswersWithAnError(t *testing.T) {
	var logged bytes.Buffer
	before := log.Logger
	log.Logger = zerolog.New(&logged)
	t.Cleanup(func() { log.Logger = before })

	var broken atomic.Bool
	broken.Store(true)
	s := NewServer(nil, nil, nil, nil, nil, nil, nil, stubQuery{ran: func(string) {
		if broken.Load() {
			panic("no such plan: SELECT salary FROM people")
		}
	}}, &config.Config{}, nil, nil, nil)
	p := stubPrincipal{permissions: map[string]bool{"assets:query": true}}
	// The handler and options of internal/api/v1/mcp
	handler := mcpsdk.NewStreamableHTTPHandler(func(r *http.Request) *mcpsdk.Server { return s.CreateMCPServer(r.Context(), p, "") }, &mcpsdk.StreamableHTTPOptions{Stateless: true})
	web := httptest.NewServer(handler)
	defer web.Close()
	c, err := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "x", Version: "1"}, nil).Connect(context.Background(), &mcpsdk.StreamableClientTransport{Endpoint: web.URL, MaxRetries: -1, DisableStandaloneSSE: true}, nil)
	require.NoError(t, err)
	call := func() *mcpsdk.CallToolResult {
		t.Helper()
		res, err := c.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "query_data", Arguments: map[string]any{"source": "warehouse", "statement": "SELECT salary FROM people"}})
		require.NoError(t, err, "a tool's error and not the protocol's")
		return res
	}

	res := call()
	assert.True(t, res.IsError)
	said := res.Content[0].(*mcpsdk.TextContent).Text
	assert.Contains(t, said, "Something went wrong inside Marmot")
	for _, inner := range []string{"salary", "panic", "goroutine", ".go"} {
		assert.NotContains(t, said, inner)
	}
	assert.Equal(t, 1, strings.Count(logged.String(), `"stack"`))
	assert.Contains(t, logged.String(), `"tool":"query_data"`)
	assert.NotContains(t, logged.String(), "salary")

	broken.Store(false)
	assert.False(t, call().IsError, "the next call is answered")
}

// faultyQuery is a query service that broke during the query and ended it.
type faultyQuery struct{ stubQuery }

func (faultyQuery) Query(context.Context, auth.Principal, dataquery.QueryInput, string) (*dataquery.QueryResult, error) {
	return nil, fault.Err
}

func TestAQueryThatBreaksInsideMarmotIsNotBlamedOnTheStatement(t *testing.T) {
	tc := &ToolContext{queryService: faultyQuery{}, principal: stubPrincipal{admin: true}}
	res, _, err := tc.queryData(context.Background(), nil, QueryDataInput{Source: "warehouse", Statement: "SELECT 1"})
	require.NoError(t, err)
	assert.True(t, res.IsError)
	said := res.Content[0].(*mcpsdk.TextContent).Text
	assert.Contains(t, said, "Something went wrong inside Marmot")
	assert.NotContains(t, said, "dialect")
}
