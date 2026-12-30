package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/pkg/config"
)

func TestCanQuery(t *testing.T) {
	ctx := context.Background()
	assert.False(t, (&ToolContext{queryService: stubQuery{}}).canQuery(ctx), "no principal")
	assert.False(t, (&ToolContext{principal: stubPrincipal{admin: true}}).canQuery(ctx), "no query service")
	assert.False(t, (&ToolContext{queryService: stubQuery{}, principal: stubPrincipal{permissions: map[string]bool{"assets:view": true}}}).canQuery(ctx))
	assert.True(t, (&ToolContext{queryService: stubQuery{}, principal: stubPrincipal{permissions: map[string]bool{"assets:query": true}}}).canQuery(ctx))
	assert.True(t, (&ToolContext{queryService: stubQuery{}, principal: stubPrincipal{admin: true}}).canQuery(ctx))
}

func TestQueryDataRefusesWithoutPermission(t *testing.T) {
	tc := &ToolContext{principal: stubPrincipal{}}
	res, _, err := tc.queryData(context.Background(), nil, QueryDataInput{Source: "warehouse", Statement: "SELECT 1"})
	require.NoError(t, err)
	assert.True(t, res.IsError)
	listed, _, err := tc.listQueryableSources(context.Background(), nil, ListQueryableSourcesInput{})
	require.NoError(t, err)
	assert.True(t, listed.IsError)
	for _, r := range []*mcpsdk.CallToolResult{res, listed} {
		assert.Equal(t, "Error (permission_denied): The user may not query data. Tell them so, and that an administrator can give them the analyst role.", r.Content[0].(*mcpsdk.TextContent).Text)
	}
}

func TestAQueryToolThatIsNotOfferedIsRefusedByName(t *testing.T) {
	s := NewServer(nil, nil, nil, nil, nil, nil, nil, stubQuery{ran: func(string) { t.Error("the query ran") }}, &config.Config{}, nil, nil, nil)
	session := connect(t, s, stubPrincipal{})
	for name, args := range map[string]map[string]any{
		"query_data":             {"source": "warehouse", "statement": "SELECT 1"},
		"list_queryable_sources": {},
	} {
		res, err := session.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: name, Arguments: args})
		require.NoError(t, err, name)
		assert.True(t, res.IsError, name)
		assert.Contains(t, res.Content[0].(*mcpsdk.TextContent).Text, "an administrator can give them the analyst role", name)
	}
}

func TestInstructionsSayWhenTheUserMayNotQuery(t *testing.T) {
	const line = "This user may not query data through Marmot. An administrator can give them the analyst role. Don't work round it."
	analyst := stubPrincipal{permissions: map[string]bool{"assets:query": true}}
	for name, c := range map[string]struct {
		query dataquery.Service
		who   stubPrincipal
		want  int
	}{
		"sources, no right":   {stubQuery{sources: 3}, stubPrincipal{}, 1},
		"sources, the right":  {stubQuery{sources: 3}, analyst, 0},
		"sources, an admin":   {stubQuery{sources: 3}, stubPrincipal{admin: true}, 0},
		"no source":           {stubQuery{}, stubPrincipal{}, 0},
		"querying off":        {nil, stubPrincipal{}, 0},
		"nobody can tell now": {stubQuery{sources: 3, down: errors.New("connection refused")}, stubPrincipal{}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s := NewServer(nil, nil, nil, nil, nil, nil, nil, c.query, &config.Config{}, nil, nil, nil)
			names, instructions := listTools(t, s, c.who)
			assert.NotEmpty(t, names)
			assert.Equal(t, c.want, strings.Count(instructions, line), instructions)
			assert.NotContains(t, instructions, "assets:query")
			assert.Less(t, len(instructions), 2000, "instructions stay short")
		})
	}
}

func TestQueryToolsOnlyOfferedToQueryingPrincipals(t *testing.T) {
	tools := func(s *Server, p stubPrincipal) []string {
		server := s.CreateMCPServer(context.Background(), p, "")
		client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test", Version: "1"}, nil)
		ct, st := mcpsdk.NewInMemoryTransports()
		_, err := server.Connect(context.Background(), st, nil)
		require.NoError(t, err)
		session, err := client.Connect(context.Background(), ct, nil)
		require.NoError(t, err)
		defer session.Close()

		res, err := session.ListTools(context.Background(), nil)
		require.NoError(t, err)
		var names []string
		for _, tool := range res.Tools {
			names = append(names, tool.Name)
		}
		return names
	}

	var svc dataquery.Service = stubQuery{}
	withQuery := NewServer(nil, nil, nil, nil, nil, nil, nil, svc, &config.Config{}, nil, nil, nil)
	withoutQuery := NewServer(nil, nil, nil, nil, nil, nil, nil, nil, &config.Config{}, nil, nil, nil)
	runner := stubPrincipal{permissions: map[string]bool{"assets:query": true}}

	assert.Contains(t, tools(withQuery, runner), "query_data")
	assert.NotContains(t, tools(withQuery, stubPrincipal{}), "query_data")
	assert.NotContains(t, tools(withoutQuery, runner), "query_data")
}

func TestQueryDataRecordsWhoAsked(t *testing.T) {
	var clients []string
	tc := &ToolContext{
		principal:    stubPrincipal{permissions: map[string]bool{"assets:query": true}},
		queryService: stubQuery{ran: func(client string) { clients = append(clients, client) }},
	}
	args := QueryDataInput{Source: "warehouse", Statement: "SELECT 1"}
	for _, ctx := range []context.Context{context.Background(), origin.WithAssistant(context.Background())} {
		res, _, err := tc.queryData(ctx, nil, args)
		require.NoError(t, err)
		require.False(t, res.IsError)
	}
	assert.Equal(t, []string{"mcp", "assistant"}, clients, "a query Ask Marmot runs is not an AI client's")
}

func TestRenderQueryResult(t *testing.T) {
	out := renderQueryResult(&dataquery.QueryResult{
		QueryID:   "q-1",
		Columns:   []dataquery.QueryColumn{{Name: "id"}, {Name: "note"}},
		Rows:      [][]any{{1, "a|b\nc"}, {2, nil}},
		RowCount:  2,
		Truncated: true,
		Context: []dataquery.AssetContext{
			{MRN: "mrn://table/postgresql/orders", Name: "orders", Type: "Table", Description: "One row per order", Tags: []string{"pii"}},
		},
	}, "", nil)

	assert.Contains(t, out, "2 row(s), truncated")
	assert.Contains(t, out, "| id | note |")
	assert.Contains(t, out, `| 1 | a\|b c |`, "pipes are escaped and newlines flattened")
	assert.Contains(t, out, "**orders** (Table): One row per order · tags: pii")
	assert.Contains(t, out, "q-1")
	assert.NotContains(t, out, "Open in Query", "no link without a root URL")
}

func TestRenderQueryResultSingleValueAndLink(t *testing.T) {
	tc := &ToolContext{rootURL: "https://m.example"}
	link := tc.queryPageURL("shop", "SELECT count(*) AS closed_carts FROM carts WHERE closed")
	assert.Equal(t, "https://m.example/query?q=SELECT+count%28%2A%29+AS+closed_carts+FROM+carts+WHERE+closed&run=1&source=shop", link)
	assert.Empty(t, (&ToolContext{}).queryPageURL("shop", "SELECT 1"))
	assert.Empty(t, tc.queryPageURL("shop", strings.Repeat("x", maxQueryLink)), "too long a statement gets no link")

	out := renderQueryResult(&dataquery.QueryResult{QueryID: "q-2", Columns: []dataquery.QueryColumn{{Name: "closed_carts"}}, Rows: [][]any{{75}}, RowCount: 1}, link, nil)
	assert.True(t, strings.HasPrefix(out, "# Query result: 1 row(s)\n\n**closed_carts**: 75\n\n| closed_carts |\n"), "the heading and table stay first for Ask Marmot's query card")
	assert.Contains(t, out, "[Open in Query]("+link+")")

	many := renderQueryResult(&dataquery.QueryResult{Columns: []dataquery.QueryColumn{{Name: "a"}, {Name: "b"}}, Rows: [][]any{{1, 2}}, RowCount: 1}, "", nil)
	assert.NotContains(t, many, "**a**", "only a single value is given on its own")
}

func TestRenderQueryResultSaysWhichDatabaseItRanIn(t *testing.T) {
	result := &dataquery.QueryResult{Columns: []dataquery.QueryColumn{{Name: "id"}}, Rows: [][]any{{1}}, RowCount: 1}
	assert.NotContains(t, renderQueryResult(result, "", nil), "Ran in", "a source with one database needs no word on it")
	result.Database, result.Elsewhere = "shop", "orders is also in billing. To read one there, write its database too, as in billing.public.orders."
	assert.Contains(t, renderQueryResult(result, "", nil), "\nRan in the database shop. orders is also in billing. To read one there, write its database too, as in billing.public.orders.\n")
}

// The assistant's query checks read these lines, so their words are the same there.
func TestRenderQueryResultTellsNullFromEmptyText(t *testing.T) {
	columns := func(names ...string) []dataquery.QueryColumn {
		var out []dataquery.QueryColumn
		for _, n := range names {
			out = append(out, dataquery.QueryColumn{Name: n})
		}
		return out
	}
	out := renderQueryResult(&dataquery.QueryResult{Columns: columns("kind", "a|b", "both", "n"), Rows: [][]any{{"", nil, "", 1}, {"Tour", nil, nil, 2}}, RowCount: 2}, "", nil)
	assert.Contains(t, out, "|  |  |  | 1 |\n", "the table itself is as before")
	assert.Contains(t, out, "\nColumns with NULL, shown as an empty cell: `a|b`, `both`\n")
	assert.Contains(t, out, "\nColumns with empty text, shown as an empty cell: `kind`, `both`\n")

	full := renderQueryResult(&dataquery.QueryResult{Columns: columns("n"), Rows: [][]any{{0}}, RowCount: 1}, "", nil)
	assert.NotContains(t, full, "empty cell")
}

// stubQuery satisfies dataquery.Service for tool registration tests.
type stubQuery struct {
	dataquery.Service
	// ran hears which client each query was recorded for.
	ran func(client string)
	// sources is how many answer queries, and down why nobody can tell.
	sources int
	down    error
}

func (s stubQuery) Query(_ context.Context, _ auth.Principal, _ dataquery.QueryInput, client string) (*dataquery.QueryResult, error) {
	s.ran(client)
	return &dataquery.QueryResult{}, nil
}

// ListSources gives as many sources as there are, and the error of a store that is down.
func (s stubQuery) ListSources(_ context.Context, f dataquery.SourceFilter) ([]*dataquery.Source, int, error) {
	if s.down != nil {
		return nil, 0, s.down
	}
	return make([]*dataquery.Source, min(s.sources, f.Limit)), s.sources, nil
}

// Admits mirrors the OSS authorizer, which lets in anyone holding assets:query.
func (stubQuery) Admits(_ context.Context, p auth.Principal) bool {
	return p != nil && (p.IsAdmin() || p.HasPermission("assets", "query"))
}

type whyless struct {
	stubQuery
	err error
}

func (w whyless) Query(context.Context, auth.Principal, dataquery.QueryInput, string) (*dataquery.QueryResult, error) {
	return nil, w.err
}

// A key that may not see pipelines gets the same words, and the same way on, for a source that is switched off as for one that is not there.
func TestASourceSwitchedOffReadsAsMissingToWhoMayNotSeeIt(t *testing.T) {
	key := auth.NewServiceAccountPrincipal("1", "key", nil, []string{"assets:view", "assets:query"})
	var said []string
	for _, why := range []*pipelinetools.Why{{Cause: pipelinetools.CauseMissing}, {Cause: pipelinetools.CauseQueriesOff}, {Cause: pipelinetools.CauseQueriesOff, Served: true}, {Cause: pipelinetools.CauseNoQueries, Plugin: "Kafka", Served: true}} {
		why.Pipeline, why.ID = "wharehouse", "7"
		tc := &ToolContext{queryService: whyless{err: why.For(key)}, principal: key}
		res, _, err := tc.queryData(t.Context(), nil, QueryDataInput{Source: "wharehouse", Statement: "SELECT 1"})
		require.NoError(t, err)
		answer, err := json.Marshal(res)
		require.NoError(t, err)
		said = append(said, string(answer))
	}
	for _, s := range said {
		assert.Equal(t, said[0], s)
	}
}

func TestAWrongSourceNameLeadsToTheRightOnes(t *testing.T) {
	for cause, back := range map[pipelinetools.Cause]bool{pipelinetools.CauseMissing: true, pipelinetools.CauseQueriesOff: false} {
		tc := &ToolContext{queryService: whyless{err: &pipelinetools.Why{Cause: cause, Pipeline: "wharehouse"}}, principal: stubPrincipal{admin: true}}
		for _, ctx := range []context.Context{t.Context(), origin.WithAssistant(t.Context())} {
			res, _, err := tc.queryData(ctx, nil, QueryDataInput{Source: "wharehouse", Statement: "SELECT 1"})
			require.NoError(t, err)
			said := res.Content[0].(*mcpsdk.TextContent).Text
			assert.Contains(t, said, "wharehouse")
			assert.Equal(t, back, strings.Contains(said, "Call list_queryable_sources"), said)
		}
	}
}
