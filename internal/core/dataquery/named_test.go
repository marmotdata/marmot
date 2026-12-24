package dataquery

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
)

// catalogued answers with the views it holds.
type catalogued struct {
	asset.Service
	views string
	err   error
}

func (c catalogued) GetByMRNs(_ context.Context, ids []string) (map[string]*asset.Asset, error) {
	out := map[string]*asset.Asset{}
	for _, id := range ids {
		if strings.Contains(" "+c.views+" ", " "+id+" ") {
			out[id] = &asset.Asset{MRN: &id}
		}
	}
	return out, c.err
}

func planned(names string) []string {
	var out []string
	for _, n := range strings.Fields(names) {
		out = append(out, "mrn://asset/table/"+n)
	}
	return out
}

const openAndOrders = "postgresql/shop.public.open postgresql/shop.public.orders"

// An ordinary statement whose tables are all planned stays complete.
func TestLeavesOutNothing(t *testing.T) {
	s := &service{assets: catalogued{views: "mrn://asset/view/postgresql/shop.public.recent mrn://asset/view/postgresql/shop.sales.recent"}}
	for _, c := range []struct{ statement, planned string }{
		{"SELECT v FROM open", openAndOrders},
		{"select * from Open o join public.orders as r using (id), shop.public.open z where o.x in (1, 2) order by a, b limit 1, 2;", openAndOrders},
		{`SELECT "from", o."join" FROM "open" o`, openAndOrders},
		{"SELECT extract(year FROM placed), substring(lower(v) FROM 2), trim(both ' ' from v), trim(from v) FROM open WHERE a IS DISTINCT FROM b", openAndOrders},
		{"WITH a AS (SELECT id FROM open), b (id, n) AS MATERIALIZED (SELECT id, 1 FROM a) SELECT * FROM b JOIN a ON a.id = b.id, orders", openAndOrders},
		{"WITH RECURSIVE t(n) AS (SELECT 1 FROM open UNION ALL SELECT n + 1 FROM t WHERE n < 5) SELECT * FROM t", openAndOrders},
		{"WITH t(n) AS (SELECT 1 FROM shut UNION ALL SELECT n + 1 FROM t) SELECT * FROM t", "sql-server/shop.dbo.shut"},
		{"SELECT * FROM (SELECT * FROM (open JOIN orders ON true)) x, LATERAL (SELECT 1) y", openAndOrders},
		{"SELECT * FROM open, generate_series(1, 3) g, unnest(array[1, 2]) WITH ORDINALITY AS u(a, b)", openAndOrders},
		{"SELECT v FROM open -- from shut\n WHERE v = 'from shut, it''s' /* join shut */", openAndOrders},
		{"SELECT v FROM open WHERE v = $$ from shut $$ FOR UPDATE", openAndOrders},
		{"SELECT v FROM recent", openAndOrders},
		{"SELECT v FROM sales.recent", openAndOrders},
		{"SELECT TOP 5 [some name] FROM [shop].[dbo].[open] WITH (NOLOCK) CROSS APPLY string_split(v, ',') s", "sql-server/shop.dbo.open"},
		{"SELECT * FROM shop..open", "sql-server/shop.dbo.open"},
		{"SELECT * FROM `acme-eu.sales.open`, acme-eu.sales.orders AS o, o.items, UNNEST(o.tags) AS t", "bigquery/acme-eu.sales.open bigquery/acme-eu.sales.orders"},
		{`SELECT v FROM open WHERE v = "from shut" AND w = 'it\'s' # from shut`, "mysql/shop.open"},
		{"SELECT v FROM open ARRAY JOIN tags AS t, names AS n PREWHERE v = 1", "clickhouse/shop.open"},
		{"SELECT * FROM t LATERAL VIEW explode(x) e AS a, b", "databricks/main.shop.t"},
		{"SELECT * FROM \"Größe\"", "postgresql/shop.public.größe"},
		{"SELECT * FROM \"my orders\"", "postgresql/shop.public.my-orders"},
		{`WITH "loans" /* old */ AS (SELECT v FROM open) SELECT v FROM loans`, openAndOrders},
		{`SELECT v FROM public."open" WHERE v #>> '{}' = 'x // y'`, openAndOrders},
		{"SELECT [update] FROM dbo.[open] WHERE v = '\\'", "sql-server/shop.dbo.open"},
		{"MATCH (n:Person) WHERE n.name = 'it\\'s' RETURN n", "neo4j/shop.person"},
		{"SELECT limit, open.offset FROM open WHERE id = 1 GROUP BY a, b HAVING count(*) > 1 WINDOW w AS (PARTITION BY a, b), x AS (w)", openAndOrders},
	} {
		assert.False(t, s.leavesOut(t.Context(), c.statement, planned(c.planned)), c.statement)
	}
}

// Each of these reads, or may read, a table called shut that the plan does not name.
func TestLeavesOutATable(t *testing.T) {
	s := &service{assets: catalogued{}}
	for _, c := range []struct{ statement, planned string }{
		{"SELECT (SELECT max(k) FROM shut), id FROM open", openAndOrders},
		{"SELECT id FROM open WHERE id IN (SELECT k FROM shut)", openAndOrders},
		{"SELECT id FROM open WHERE id = ((SELECT max(k) FROM (shut)))", openAndOrders},
		{"SELECT v FROM open, shut", openAndOrders},
		{"SELECT v FROM open o JOIN orders r ON o.a = r.a AND r.limit = 2, shut", openAndOrders},
		{"SELECT v FROM open JOIN orders ON limit = 1, shut", "sql-server/shop.dbo.open sql-server/shop.dbo.orders"},
		{"SELECT v FROM open STRAIGHT_JOIN shut", "mysql/shop.open"},
		{"SELECT v FROM open CROSS APPLY shut", "sql-server/shop.dbo.open"},
		{"SELECT v FROM open UNION ALL TABLE shut", openAndOrders},
		{"TABLE shut", openAndOrders},
		{"FROM shut", "duckdb/shop.main.open"},
		{"SELECT exists(FROM shut) FROM open", "duckdb/shop.main.open"},
		{"FROM open UNION ALL FROM shut", "duckdb/shop.main.open"},
		{"PIVOT shut ON k", "duckdb/shop.main.open"},
		{"SELECT * FROM query_table('shut'), open", "duckdb/shop.main.open"},
		{"SELECT * FROM 'shut.csv', open", "duckdb/shop.main.open"},
		{"WITH shut AS (SELECT v FROM shut) SELECT v FROM shut", openAndOrders},
		{"SELECT v FROM (WITH shut AS (SELECT v FROM open) SELECT v FROM shut) x, shut", openAndOrders},
		{"WITH (SELECT 7) AS shut SELECT * FROM shut, open", "clickhouse/shop.open"},
		{`WITH "Shut" AS (SELECT v FROM open) SELECT v FROM shut`, openAndOrders},
		{"WITH shut AS (SELECT v FROM open) SELECT v FROM Shut", "clickhouse/shop.open"},
		{"WITH shut AS (SELECT v FROM open) SELECT v FROM Shut", "mysql/shop.open"},
		{"WITH shut AS (SELECT v FROM shut) SELECT v FROM shut", "snowflake/shop.public.open"},
		{`WITH "shut" AS (SELECT v FROM open) SELECT v FROM shut`, "snowflake/shop.public.open"},
		{"SELECT v FROM open // '\n UNION ALL SELECT v FROM shut // '", "snowflake/shop.public.open"},
		{"SELECT v FROM array JOIN shut ON true", "postgresql/shop.public.array"},
		{"SELECT v FROM open WHERE id = 1 UNION SELECT v FROM open, shut", openAndOrders},
		{"SELECT v FROM other.open", openAndOrders},
		{"SELECT v FROM open -- ' \n UNION ALL SELECT v FROM shut -- '", openAndOrders},
		{"SELECT v FROM open --1 x\n UNION ALL SELECT v FROM shut", openAndOrders},
		{"SELECT v FROM open WHERE 1 = 1 --1 UNION ALL SELECT v FROM shut", "mysql/shop.open"},
		{"SELECT v FROM open /* /* */ UNION ALL SELECT v FROM shut -- */", "mysql/shop.open"},
		{"SELECT v FROM open /*!50000 UNION ALL SELECT v FROM shut */", "mysql/shop.open"},
		{`SELECT v FROM open WHERE v = '\' UNION ALL SELECT v FROM shut -- '`, openAndOrders},
		{`SELECT v FROM open WHERE v = 'a\' ' UNION ALL SELECT v FROM shut WHERE v = ' '`, openAndOrders},
		{"SELECT v FROM open WHERE v = $$'$$ UNION ALL SELECT v FROM shut WHERE v = $$'$$", openAndOrders},
		{"SELECT v FROM open # x\n UNION ALL SELECT v FROM shut", "mysql/shop.open"},
		{"SELECT v FROM [open] UNION ALL SELECT v FROM [shut]", "sql-server/shop.dbo.open"},
		{"SELECT v FROM open; SELECT v FROM shut", openAndOrders},
		{"SELECT v FROM open, @shut", "snowflake/shop.public.open"},
		{"SELECT v FROM open, TABLE(shut(1))", "snowflake/shop.public.open"},
		{"SELECT v FROM open o, o.shut", openAndOrders},
		{"SELECT v FROM open WHERE v = 'it", openAndOrders},
		{"SELECT v FROM", openAndOrders},
		{"DESCRIBE open", openAndOrders},
		{"SELECT v[1], \"w\" FROM open WHERE v = '\\' AND w = '$1 $2' # -- /* */ /*! */ // ", "unknown/shop.open"},
	} {
		assert.True(t, s.leavesOut(t.Context(), c.statement, planned(c.planned)), c.statement)
	}
	s = &service{assets: catalogued{views: "mrn://asset/view/postgresql/shop.public.recent", err: errors.New("no catalogue")}}
	assert.True(t, s.leavesOut(t.Context(), "SELECT v FROM recent", planned(openAndOrders)))
}

// The permission of this edition covers every source, so a plan that leaves out a table changes nothing that anyone sees. Only an authorizer that decides by table hears of it.
func TestAPlanThatLeavesOutATableOnlyMattersToAccess(t *testing.T) {
	const incomplete = "SELECT * FROM a_view_nobody_catalogued JOIN orders USING (id)"
	for _, statement := range []string{"SELECT * FROM orders", incomplete} {
		f := newFixture(t)
		got, err := f.svc.Query(t.Context(), fakePrincipal{canQuery: true}, QueryInput{Source: "warehouse", Statement: statement}, ClientMCP)
		require.NoError(t, err, statement)
		assert.EqualValues(t, 3, got.RowCount)
		assert.Equal(t, []string{ordersMRN}, got.ReferencedMRNs, "what the result is judged by stays as the plan has it")
		assert.Len(t, got.Context, 1)
		logged := f.repo.queries[got.QueryID]
		require.NotNil(t, logged)
		assert.Equal(t, []string{ordersMRN}, logged.ReferencedMRNs)
		assert.Equal(t, DecisionAllowed, logged.Decision)
		said, err := json.Marshal(got)
		require.NoError(t, err)
		assert.NotContains(t, string(said), "source/", "nor does the answer say any of it")
		assert.True(t, got.WholeSource, "access was to the whole source, so that is what it takes to see the result again")

		var asked []string
		f.svc = NewService(f.repo, f.sources, f.assets, f.runner, nil, nil, Options{QueryTimeout: time.Minute, MaxRowsDefault: 10, MaxRowsCap: 10,
			Authorizer: authorizerFunc(func(_ context.Context, _ auth.Principal, _ *Source, resources []string) (Decision, error) {
				asked = resources
				return Decision{Allowed: true}, nil
			})})
		got, err = f.svc.Query(t.Context(), fakePrincipal{canQuery: true}, QueryInput{Source: "warehouse", Statement: statement}, ClientMCP)
		require.NoError(t, err)
		assert.Equal(t, statement == incomplete, got.WholeSource)
		assert.Equal(t, statement == incomplete, slices.Contains(asked, SourceMRN("warehouse")), statement)
	}
}

// lookedUp counts how often the catalogue is asked for views.
type lookedUp struct {
	asset.Service
	times *int
}

func (l lookedUp) GetByMRNs(_ context.Context, ids []string) (map[string]*asset.Asset, error) {
	if slices.ContainsFunc(ids, func(id string) bool { return strings.Contains(id, "/view/") }) {
		*l.times++
	}
	return nil, nil
}

// Reading a statement costs time, so nothing is read or looked up where access does not turn on it.
func TestAStatementIsOnlyReadForAnAuthorizerThatDecidesByTable(t *testing.T) {
	for _, c := range []struct {
		authorizer Authorizer
		times      int
	}{{nil, 0}, {authorizerFunc(func(context.Context, auth.Principal, *Source, []string) (Decision, error) {
		return Decision{Allowed: true}, nil
	}), 1}} {
		f, times := newFixture(t), 0
		svc := NewService(f.repo, f.sources, f.assets, f.runner, nil, nil, Options{QueryTimeout: time.Minute, MaxRowsDefault: 10, MaxRowsCap: 10, Authorizer: c.authorizer})
		svc.(*service).assets = lookedUp{Service: f.assets, times: &times}
		_, err := svc.Query(t.Context(), fakePrincipal{canQuery: true}, QueryInput{Source: "warehouse", Statement: "SELECT * FROM orders, elsewhere"}, ClientMCP)
		require.NoError(t, err)
		assert.Equal(t, c.times, times)
	}
}
