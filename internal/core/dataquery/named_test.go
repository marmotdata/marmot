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

func dialectIn(names string) string {
	dialect, _, _ := strings.Cut(names, "/")
	return dialect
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
		{"SELECT v FROM open USE INDEX FOR JOIN (k) JOIN orders USE INDEX FOR ORDER BY (k) ON true GROUP BY a, b FOR UPDATE", "mysql/shop.open mysql/shop.orders"},
		{"SELECT v FROM open FOR SYSTEM_TIME AS OF 'x' ORDER BY a, b", "sql-server/shop.dbo.open"},
		{"SELECT v FROM open ORDER BY a, b FOR UPDATE OF open, orders", openAndOrders},
		{"SELECT v FROM open ORDER BY a, b FOR JSON PATH, ROOT", "sql-server/shop.dbo.open"},
		{`SELECT E'\'' , '\' FROM open WHERE v = ', shut'`, openAndOrders},
		{"WITH a AS (SELECT v FROM open WHERE v = 1 UNION ALL SELECT v FROM orders), values AS (SELECT 1) SELECT v FROM a, values, open", openAndOrders},
		{"SELECT v FROM open WHERE id = 1 UNION ALL (WITH a AS (SELECT v FROM orders) SELECT v FROM a)", openAndOrders},
		{"SELECT v FROM open UNION ALL WITH a AS (SELECT v FROM orders) SELECT v FROM a", openAndOrders},
		{"SELECT v FROM open JOIN (VALUES (1), (2)) x ON true, orders", openAndOrders},
		{"VALUES (1, 2), (3, (SELECT v FROM open)) ORDER BY 1, 2", openAndOrders},
		{"PIVOT open ON a, b USING sum(v), max(v)", "duckdb/shop.main.open"},
		{"SELECT v FROM open WHERE v = 'a\u00a0b' AND w = '’'", openAndOrders},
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
		{"SELECT 1e5, 1E-3, 2.5e+1, .5, 0xFF, 1_000, $1 FROM open WHERE a IS NOT DISTINCT FROM b AND c.is IS DISTINCT FROM 1", openAndOrders},
		{"SELECT a AS from, (SELECT b AS from) FROM open", openAndOrders},
		{"SELECT $5.5, 10d, x.a FROM open x", "sql-server/shop.dbo.open"},
		{`SELECT \N, v FROM open`, "mysql/shop.open"},
		{`SELECT v FROM open WHERE regexp_contains(v, r'^\d+\.') AND w = b'\x01'`, "bigquery/acme.shop.open"},
		{"SELECT v FROM open@primary WHERE id = 1", "cockroachdb/shop.public.open"},
		{"SELECT v FROM open@{FORCE_INDEX=idx} WHERE id = 1", "spanner/shop.open"},
		{"SELECT v FROM open@v3", "databricks/main.shop.open"},
		{"SELECT 2fa_enabled, 1st_order, o.30d_active, 7d_avg, 1.5BD FROM open o", "databricks/main.shop.open"},
		{"SELECT v FROM open # a comment", "clickhouse/shop.open"},
		{"WITH `` AS (SELECT 1) SELECT 1", "mysql/shop.open"},
		{"SELECT t.v FROM open AS t, t.items UNION ALL SELECT o.v FROM orders AS o, o.items", "bigquery/acme.shop.open bigquery/acme.shop.orders"},
		{"SELECT limit, open.offset FROM open WHERE id = 1 GROUP BY a, b HAVING count(*) > 1 WINDOW w AS (PARTITION BY a, b), x AS (w)", openAndOrders},
	} {
		assert.False(t, s.leavesOut(t.Context(), dialectIn(c.planned), c.statement, planned(c.planned)), c.statement)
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
		{"SELECT v FROM open USE INDEX FOR JOIN (k) JOIN shut ON true", "mysql/shop.open"},
		{"SELECT v FROM open IGNORE INDEX FOR ORDER BY (k), shut", "mysql/shop.open"},
		{"SELECT v FROM open o FORCE KEY FOR GROUP BY (k) STRAIGHT_JOIN shut", "mariadb/shop.open"},
		{"SELECT v FROM open FOR SYSTEM_TIME AS OF x JOIN shut ON true", "sql-server/shop.dbo.open"},
		{"SELECT v FROM open FOR SYSTEM_TIME ALL, shut", "mariadb/shop.open"},
		{"SELECT v FROM open WITH OFFSET, shut", "bigquery/acme.shop.open"},
		{"SELECT v FROM open limit JOIN shut ON true", openAndOrders},
		{"SELECT v FROM open start JOIN shut ON true", openAndOrders},
		{"SELECT v FROM open format, shut", openAndOrders},
		{"SELECT v FROM open qualify, shut", openAndOrders},
		{"SELECT v FROM open limit WITH (NOLOCK), shut", "sql-server/shop.dbo.open"},
		{"SELECT v FROM open minus WITH (NOLOCK), shut", "sql-server/shop.dbo.open"},
		{"SELECT v FROM open explain PIVOT (sum(v) FOR k IN ([1])) p, shut", "sql-server/shop.dbo.open"},
		{"SELECT v FROM shop.order by TABLESAMPLE SYSTEM (1), shut", "postgresql/shop.order"},
		{"SELECT v FROM open window TABLESAMPLE SYSTEM (1), shut", "mysql/shop.open"},
		{"SELECT v FROM open GROUP BY a, b UNION ALL SELECT v FROM open, shut", openAndOrders},
		{"SELECT v FROM open x\u00a0where JOIN shut ON true", openAndOrders},
		{"SELECT v FROM open o\u00a0JOIN shut ON true", "sql-server/shop.dbo.open"},
		{"SELECT v FROM open x→where JOIN shut ON true", "mysql/shop.open"},
		{"SELECT q.as FROM shut, open q", openAndOrders},
		{"SELECT 1 AS as FROM shut", openAndOrders},
		{"SELECT v FROM open JOIN orders x ON x.or JOIN shut ON true", openAndOrders},
		{"SELECT v FROM open JOIN .shut ON true", "mysql/shop.open"},
		{"WITH values AS (SELECT 1) SELECT v FROM open, values, shut", openAndOrders},
		{"SELECT v FROM VALUES (1), (2) x, shut", "snowflake/shop.public.open"},
		{"SELECT v FROM open, LATERAL view(1) w, shut", openAndOrders},
		{"WITH RECURSIVE x(a) AS (SELECT v FROM open) SEARCH DEPTH FIRST BY a SET o TABLE shut", openAndOrders},
		{"SELECT v FROM open UNION BY NAME TABLE shut", "duckdb/shop.main.open"},
		{"SELECT v FROM open UNION BY NAME (PIVOT shut ON k)", "duckdb/shop.main.open"},
		{"EXPLAIN (ANALYZE) TABLE shut", openAndOrders},
		{"EXPLAIN (FORMAT JSON) FROM shut", "duckdb/shop.main.open"},
		{"SELECT v FROM open ARRAY JOIN a JOIN shut USING (id)", "clickhouse/shop.open"},
		{"SELECT v FROM shop.array JOIN shut ON true", "clickhouse/shop.array"},
		{"SELECT v FROM array x JOIN shut ON true", "clickhouse/shop.array"},
		{"; SELECT v FROM shut", openAndOrders},
		{"SELECT v FROM open; DELETE FROM shut", openAndOrders},
		{"SELECT v, 1e1FROM shut", openAndOrders},
		{"SELECT v, 1eFROM shut", "sql-server/shop.dbo.open"},
		{"SELECT v, $1FROM shut", "sql-server/shop.dbo.open"},
		{"SELECT v, $1.FROM shut", "sql-server/shop.dbo.open"},
		{"SELECT v, £1FROM shut", "sql-server/shop.dbo.open"},
		{"SELECT v FROM open WHERE 1 = 1OUTER APPLY shut", "sql-server/shop.dbo.open"},
		{"SELECT 1 a#, q'[x]' b, v FROM shut", "oracle/shop.open"},
		{`SELECT arr[(SELECT length(r'a\'b') FROM shut)] FROM open`, "databricks/main.shop.open"},
		{"SELECT 1 --\r, '''a\\'b''', v FROM shop.shut", "bigquery/acme.shop.open"},
		{"SELECT v FROM open JOIN orders ON 1 <> 0x1JOIN shut ON true", "sql-server/shop.dbo.open sql-server/shop.dbo.orders"},
		{`SELECT v, \NFROM shut`, "mysql/shop.open"},
		{"SELECT as FROM shut", "clickhouse/shop.open"},
		{"SELECT q.is distinct FROM shut, open q", openAndOrders},
		{"SELECT v FROM open#2", "sql-server/shop.dbo.open"},
		{"SELECT v FROM open@far", "oracle/shop.open"},
		{"SELECT v FROM open @ far", "oracle/shop.open"},
		{"SELECT v FROM open: shut", "duckdb/shop.main.open"},
		{"SELECT q'[']', v FROM open, shut --'", "oracle/shop.open"},
		{`SELECT b'\'', '\' FROM open, shut --'`, "cockroachdb/shop.public.open"},
		{`SELECT '\'', r'\', v FROM shut --'`, "databricks/main.shop.open"},
		{`SELECT '''a\'''', v FROM shop.shut --'`, "bigquery/acme.shop.open"},
		{"WITH RECURSIVE shut AS (SELECT v FROM shut) SELECT v FROM shut", "duckdb/shop.main.open"},
		{"WITH RECURSIVE shut AS (SELECT v FROM shut UNION ALL SELECT v FROM shut) SELECT v FROM shut", "duckdb/shop.main.open"},
		{"SELECT v FROM shop.open AS o UNION ALL SELECT v FROM o.shut", "bigquery/acme.shop.open"},
		{"SELECT v FROM shop.open AS o EXCEPT DISTINCT (SELECT v FROM o.shut)", "bigquery/acme.shop.open"},
		{"SELECT max(v)\ufeffFROM shut", "sqlite/shop.open"},
		{"SELECT v FROM VALUES (1) AS t, (shut s)", "databricks/main.shop.open"},
		{"SELECT v FROM open /*!80000 , shut */ /*!99999 '*/", "mysql/shop.open"},
		{"SELECT v FROM open; DESCRIBE shut", openAndOrders},
		{"WITH x AS (DELETE FROM shut RETURNING v) SELECT v FROM x, open", openAndOrders},
		{"SELECT v FROM open JOIN orders ON open.id = 1JOIN shut ON true", openAndOrders},
		{"SELECT v FROM open --\r, shut", openAndOrders},
		{"SELECT E'\\'' , '\\' FROM open, shut --'", openAndOrders},
		{"SELECT E'a'\n'\\'', '\\' FROM open, shut --'", openAndOrders},
		{"SELECT '\\'', v AS \"\\\" FROM open, shut --\"'", openAndOrders},
		{"SELECT v FROM a-a-a-a-a-a-a-a-a-a-a-a-a-a-a-a-a-a-a-a-a-a-a-a-a-a-a-a-a-a-a-a-a-a-a.open", "bigquery/open"},
		{"SELECT v FROM open, @shut", "snowflake/shop.public.open"},
		{"SELECT v FROM open, TABLE(shut(1))", "snowflake/shop.public.open"},
		{"SELECT v FROM open o, o.shut", openAndOrders},
		{"SELECT v FROM open WHERE v = 'it", openAndOrders},
		{"SELECT v FROM", openAndOrders},
		{"DESCRIBE open", openAndOrders},
		{"SELECT v[1], \"w\" FROM open WHERE v = '\\' AND w = '$1 $2' # -- /* */ /*! */ // ", "unknown/shop.open"},
	} {
		assert.True(t, s.leavesOut(t.Context(), dialectIn(c.planned), c.statement, planned(c.planned)), c.statement)
	}
	s = &service{assets: catalogued{views: "mrn://asset/view/postgresql/shop.public.recent", err: errors.New("no catalogue")}}
	assert.True(t, s.leavesOut(t.Context(), "postgresql", "SELECT v FROM recent", planned(openAndOrders)))
}

// Only WITH gives a name to a query, and only where it reaches.
func TestAWindowHidesNoTable(t *testing.T) {
	s := &service{assets: catalogued{}}
	for _, open := range []string{
		"postgresql/shop.public.open", "cockroachdb/shop.public.open", "redshift/shop.public.open", "snowflake/shop.public.open", "duckdb/shop.main.open", "mysql/shop.open", "mariadb/shop.open", "sqlite/shop.open",
		"oracle/shop.open", "clickhouse/shop.open", "sql-server/shop.dbo.open", "databricks/main.shop.open", "trino/hive.shop.open", "bigquery/acme.shop.open",
	} {
		for _, statement := range []string{
			"SELECT v FROM shut WINDOW shut AS (ORDER BY id)",
			"SELECT sum(id) OVER shut FROM shut WINDOW shut AS (ORDER BY id)",
			"SELECT v FROM open WHERE id IN (SELECT id FROM shut WINDOW shut AS (ORDER BY id))",
			"SELECT v FROM open WINDOW w AS (ORDER BY id), shut AS (w) UNION ALL SELECT v FROM shut",
			"SELECT v FROM open GROUP BY v WITH ROLLUP WINDOW w AS (ORDER BY v), shut AS (w) UNION ALL SELECT v FROM shut",
			"SELECT name FROM open GROUP BY name WITH ROLLUP WINDOW w AS (ORDER BY name), shut AS (w) UNION ALL SELECT name FROM shut",
			"SELECT v FROM open GROUP BY ALL WITH ROLLUP WINDOW w AS (ORDER BY v), shut AS (w) UNION ALL SELECT v FROM shut",
			"SELECT v FROM open GROUP BY v WITH TOTALS WINDOW w AS (ORDER BY v), shut AS (w) UNION ALL SELECT v FROM shut",
			"SELECT v FROM open WHERE at::timestamp with time zone < now() WINDOW w AS (ORDER BY id), shut AS (w) UNION ALL SELECT v FROM shut",
			"SELECT (WITH shut AS (SELECT 1 AS id) SELECT max(id) FROM shut), v FROM open, shut",
			"SELECT v FROM (WITH shut AS (SELECT 1 AS v) SELECT v FROM shut) x UNION ALL SELECT v FROM open JOIN shut ON 1 = 1",
		} {
			assert.True(t, s.leavesOut(t.Context(), dialectIn(open), statement, planned(open)), "%s: %s", open, statement)
		}
		for _, statement := range []string{
			"SELECT v FROM open WINDOW open AS (ORDER BY id)",
			"SELECT name FROM open GROUP BY name WITH ROLLUP ORDER BY name",
			"SELECT v FROM open UNION DISTINCT WITH shut AS (SELECT 1 AS v) SELECT v FROM shut",
			"SELECT v FROM open EXCEPT DISTINCT WITH shut AS (SELECT 1 AS v) SELECT v FROM shut",
			"SELECT v FROM open UNION ALL BY NAME WITH shut AS (SELECT 1 AS v) SELECT v FROM shut",
			"SELECT (WITH shut AS (SELECT 1 AS id) SELECT max(id) FROM shut), v FROM open",
		} {
			assert.False(t, s.leavesOut(t.Context(), dialectIn(open), statement, planned(open)), "%s: %s", open, statement)
		}
	}
}

// The default permission covers every source, so a plan that leaves out a table changes nothing that anyone sees. Only an authorizer that decides by table hears of it.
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

func TestReadingAStatementHasAnEnd(t *testing.T) {
	names := planned(openAndOrders)
	_, sure := notNamed(t.Context(), "postgresql", "SELECT v FROM open WHERE id IN (1"+strings.Repeat(", 1", 10_000)+")", names)
	assert.True(t, sure)
	_, sure = notNamed(t.Context(), "postgresql", "SELECT v FROM open WHERE id IN (1"+strings.Repeat(", 1", maxRead/3)+")", names)
	assert.False(t, sure, "too long")
	_, sure = notNamed(t.Context(), "postgresql", `SELECT '\' FROM open WHERE id IN (1`+strings.Repeat(", 1", maxRead/6)+")", names)
	assert.False(t, sure, "too long to read twice")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, sure = notNamed(ctx, "postgresql", "SELECT v FROM open", names)
	assert.False(t, sure)
}

func TestTheDialectIsThatOfThePlugin(t *testing.T) {
	assert.Equal(t, "sql-server", dialectOf("mssql"))
	assert.Equal(t, "postgresql", dialectOf("timescale"))
	assert.Equal(t, "trino", dialectOf("trino"))
	// Comments do not nest in Trino, whichever system the tables it names are in
	missing, _ := notNamed(t.Context(), "trino", "SELECT v FROM open /* /* */ , shut -- */", planned(openAndOrders))
	assert.NotEmpty(t, missing)
}
