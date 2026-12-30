package mssql

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func calls(t *testing.T, statement string) []string {
	t.Helper()
	words, err := syntax.read(statement)
	require.NoError(t, err, statement)
	return words.opaqueCalls()
}

func TestRefusedFunctions(t *testing.T) {
	refused := func(statement string) bool { return checkReadStatement(statement) != nil }
	refusesEveryVariation(t, syntax, refused, "select * from {sys} . {fn_get_audit_file} ( 'a' , # , # )", "select * from {fn_trace_gettable} ( 'a' , # )", "select top ( # ) {fn_trace_gettable} ( a ) from t",
		"select a from t cross apply {sys} . {fn_xe_file_target_read_file} ( a , # , # , # ) b", "select * from sys . {dm_os_file_exists} ( 'a' )")
	assert.True(t, refused("SELECT * FROM sys.\uff26n_trace_gettable('a', 1)"), "wide letters")
	refusesNothingEveryday(t, refused, "SELECT fn_trace_gettable FROM t", "SELECT 'sys.fn_get_audit_file(1)' FROM t", "WITH fn_get_audit_file (a) AS (SELECT 1) SELECT a FROM fn_get_audit_file", "SELECT * FROM (VALUES (1)) AS fn_trace_gettable (a)", "SELECT * FROM (SELECT 1) fn_dump_dblog (a)")
}

func TestUseOfAModel(t *testing.T) {
	for _, statement := range []string{
		"SELECT TOP (5) id FROM t ORDER BY VECTOR_DISTANCE('cosine', v, AI_GENERATE_EMBEDDINGS(N'a' USE MODEL m))",
		"SELECT AI_GENERATE_EMBEDDINGS(CONCAT(a, (b)) USE MODEL m PARAMETERS TRY_CONVERT(json, N'{}')) FROM t",
	} {
		assert.NoError(t, checkReadStatement(statement), statement)
		assert.NotEmpty(t, calls(t, statement), statement)
	}
	for _, statement := range []string{
		"SELECT 1 USE model", "SELECT AI_GENERATE_EMBEDDINGS(a USE MODEL m) FROM t USE model", "SELECT AI_GENERATE_EMBEDDINGS(a) USE model", "SELECT AI_GENERATE_EMBEDDINGS(a USE master) FROM t",
		"SELECT ABS(a USE MODEL m)", "SELECT AI_GENERATE_EMBEDDINGS(a USE MODEL m DELETE t)", ") USE model", "SELECT 1) USE model",
	} {
		assert.Error(t, checkReadStatement(statement), statement)
	}
}

func TestCallsThatNeedTheWholeSource(t *testing.T) {
	for _, statement := range []string{
		"SELECT OBJECT_DEFINITION(OBJECT_ID('dbo.v'))",
		"SELECT [OBJECT_DEFINITION](5)",
		"SELECT * FROM t, forceseek(OBJECT_DEFINITION(id))",
		"SELECT OBJECT_DEFINITION(id) FROM t WITH (FORCESEEK (ix (id)))",
		"SELECT * FROM t WITH (FORCESEEK (ix (id))) CROSS APPLY fn_dblog(id, id)",
		"SELECT TOP (5) id FROM t ORDER BY VECTOR_DISTANCE('cosine', v, AI_GENERATE_EMBEDDINGS(N'a' USE MODEL m))",
		"SELECT TOP (5) OBJECT_DEFINITION(id) FROM t",
		"SELECT TOP (SELECT MAX(a) FROM t) OBJECT_DEFINITION(id) FROM t",
		"SELECT text FROM sys.dm_exec_requests r CROSS APPLY sys.dm_exec_sql_text(r.sql_handle)",
		"SELECT * FROM [sys].[dm_exec_sql_text](0x01)",
		"SELECT * FROM master.sys.dm_exec_sql_text(0x01)",
		"SELECT * FROM fn_dblog(NULL, NULL)",
		"SELECT * FROM ::fn_dblog(NULL, NULL)",
		"SELECT * FROM fn_dblog(nolock)",
		"SELECT * FROM \uff53ys.dm_exec_sql_text(0x01)",
		"SELECT * FROM CHANGETABLE(CHANGES dbo.t, 0) AS c",
		"SELECT OBJECT_DEFINITION(snapshot) FROM (SELECT OBJECT_ID('dbo.v') AS snapshot) q",
		"SELECT 1, IDENT_CURRENT(nowait) FROM q (NOLOCK)",
		"SELECT * FROM q JOIN r ON IDENT_CURRENT(nowait) = 1",
		"SELECT * FROM q WHERE a = 1 AND IDENT_CURRENT(nowait) = 1",
		"SELECT * FROM q WHERE a IS DISTINCT FROM IDENT_CURRENT(nowait)",
		"SELECT TRIM('a' FROM OBJECT_DEFINITION(nowait)) FROM q",
		"SELECT * FROM q CROSS APPLY (VALUES (OBJECT_DEFINITION(nowait))) v (a)",
		"SELECT * FROM q GROUP BY a, IDENT_CURRENT(nowait) ORDER BY IDENT_CURRENT(nowait)",
		"SELECT * FROM (SELECT 1 AS a) x CROSS APPLY sys.dm_exec_sql_text(a) y",
	} {
		assert.NotEmpty(t, calls(t, statement), statement)
	}
}

func TestOrdinaryCallsNeedNothingMore(t *testing.T) {
	for _, statement := range []string{
		"SELECT COUNT(*), SUM(a), ROUND(AVG(CAST(b AS decimal(10, 2))), 2) FROM dbo.orders WITH (NOLOCK) GROUP BY c HAVING (COUNT(*) > 1)",
		"SELECT * FROM orders (NOLOCK) JOIN dbo.users u (nolock, readpast) ON (u.id = orders.user_id)",
		"SELECT * FROM dm_sales (NOLOCK)",
		"SELECT ROWCOUNT_BIG(), CRYPT_GEN_RANDOM(4) FROM orders o WITH (NOLOCK, FORCESEEK (ix_status (status, id))) JOIN users WITH (FORCESEEK (ix (a))) ON 1 = 1",
		"SELECT * FROM a (NOLOCK), dbo.b x (NOLOCK) INNER JOIN shop..c AS y (NOLOCK) ON x.id = y.id LEFT JOIN d (NOLOCK) ON d.id = y.id WHERE EXISTS (SELECT 1 FROM e (NOLOCK))",
		"SELECT {fn NOW()}, {fn UCASE(name)}, SESSION_CONTEXT(N'tenant') FROM t",
		"SELECT CONVERT(varchar(10), GETDATE(), 120), CONVERT ([nvarchar] (5), a), DATEADD(day, -7, SYSDATETIME()), DATEDIFF(day, a, b), ISNULL(a, ''), IIF(a > 1, 'x', 'y') FROM t",
		"SELECT TOP (10) LEFT(name, 3), LEN(name) FROM t ORDER BY LEN(name) OFFSET (5) ROWS FETCH NEXT (5) ROWS ONLY",
		"WITH a (x, y) AS (SELECT 1, 2), b (z) AS (SELECT x FROM a) SELECT * FROM a, b",
		"SELECT * FROM (VALUES (1, 'a'), (2, 'b')) AS v (id, name)",
		"SELECT * FROM (VALUES (1, 'a')) v (id, name) WHERE id IN (1, 2) AND (name LIKE ('a%') OR NOT (id = 1))",
		"SELECT ROW_NUMBER() OVER (PARTITION BY a ORDER BY b), SUM(a) OVER (ORDER BY b ROWS BETWEEN 6 PRECEDING AND CURRENT ROW), PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY a) OVER (PARTITION BY b) FROM t",
		"SELECT STUFF((SELECT ',' + name FROM t FOR XML PATH(''), TYPE).value('.', 'nvarchar(max)'), 1, 1, '') FROM u",
		"SELECT id, name FROM t FOR JSON PATH, ROOT('rows'), INCLUDE_NULL_VALUES",
		"SELECT id, name FROM t FOR XML RAW('row'), ROOT('rows'), XMLSCHEMA('urn:rows'), ELEMENTS XSINIL",
		"SELECT a.b.value('(/x)[1]', 'int'), n.c.query('.') FROM t a CROSS APPLY a.b.nodes('/x') AS n(c)",
		"SELECT * FROM t PIVOT (SUM(amount) FOR month IN ([jan], [feb])) AS p",
		"SELECT a, SUM(b) FROM t GROUP BY GROUPING SETS ((a), ()) OPTION (MAXDOP 1, RECOMPILE)",
		"SELECT a, SUM(b) FROM t GROUP BY ROLLUP (a)",
		"SELECT j.* FROM t CROSS APPLY OPENJSON(doc) WITH (id int '$.id', name nvarchar(50) '$.name', price decimal(10, 2)) AS j",
		"SELECT value FROM STRING_SPLIT('a,b', ',')",
		"SELECT geography::Point(1, 2, 4326).STDistance(place) FROM t",
		"SELECT dbo.spend(id) FROM t",
		"SELECT * FROM shop.dbo.orders_of(5)",
		"SELECT DB_NAME(), SUSER_SNAME(), OBJECT_NAME(5), @@VERSION",
		"SELECT * FROM t WITH (INDEX(ix_a), NOLOCK) WHERE EXISTS (SELECT 1 FROM u WHERE u.id = t.id)",
	} {
		assert.NoError(t, checkReadStatement(statement), statement)
		assert.Empty(t, calls(t, statement), statement)
	}
}

func TestParseShowPlanMarksAnObjectWithoutATable(t *testing.T) {
	summary, err := parseShowPlan([][]byte{[]byte(`<ShowPlanXML><BatchSequence><Batch><Statements><StmtSimple StatementType="SELECT"><QueryPlan>
<RelOp PhysicalOp="Table-valued function"><TableValuedFunction><Object Schema="[sys]"/></TableValuedFunction></RelOp>
</QueryPlan></StmtSimple></Statements></Batch></BatchSequence></ShowPlanXML>`)})
	require.NoError(t, err)
	assert.True(t, summary.opaque)
}
