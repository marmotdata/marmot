package mssql

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckReadStatementAcceptsReads(t *testing.T) {
	for _, statement := range []string{
		"SELECT * FROM dbo.orders",
		"  select 1",
		"(SELECT 1)",
		"WITH t AS (SELECT 1 AS a) SELECT a FROM t",
		"-- a note\nSELECT 1",
		"/* outer /* nested */ still */ SELECT 1",
		"SELECT [update], [set] FROM dbo.[delete]",
		"SELECT 'DROP TABLE x; EXEC y' AS text",
		"SELECT \"insert\" FROM t",
		"SELECT 1;",
		"SELECT 1;  \n",
		"SELECT TOP 10 * FROM shop.sales.orders ORDER BY id",
		"SELECT * FROM t FOR JSON PATH",
		"SELECT * FROM t WITH (NOLOCK)",
	} {
		assert.NoError(t, checkReadStatement(statement), statement)
	}
}

func TestCheckReadStatementRefusesEverythingElse(t *testing.T) {
	for _, statement := range []string{
		"",
		"DELETE FROM t",
		"UPDATE t SET a = 1",
		"INSERT INTO t VALUES (1)",
		"EXEC sp_who",
		"SELECT 1 DELETE FROM t",
		"SELECT 1; DELETE FROM t",
		"SELECT 1; SELECT 2",
		"WITH t AS (SELECT 1 AS a) DELETE FROM t",
		"SELECT * INTO new_t FROM t",
		"SELECT 1 /* unterminated",
		"SELECT 'unterminated",
		"SELECT [unterminated",
		"SELECT * FROM OPENROWSET('SQLNCLI', 'x', 'SELECT 1')",
		"SELECT * FROM OPENQUERY(linked, 'SELECT 1')",
		"SELECT NEXT VALUE FOR dbo.seq",
		"SELECT * FROM t WITH (UPDLOCK)",
		"SELECT * FROM t WITH (TABLOCKX, HOLDLOCK)",
		"DECLARE @a INT; SELECT @a",
		"SELECT 1 WAITFOR DELAY '00:01'",
		"/* hidden */ DROP TABLE t",
		"SELECT 1 -- note\n; DROP TABLE t",
		"BEGIN TRAN SELECT 1",
		"USE master SELECT 1",
		"SET NOCOUNT ON SELECT 1",
		"SHUTDOWN",
	} {
		assert.ErrorIs(t, checkReadStatement(statement), errReadOnly, statement)
	}
}

func TestMaskTSQLBlanksQuotedText(t *testing.T) {
	masked, ok := maskTSQL("SELECT 'it''s DROP' AS [a]]b], N'x' -- DELETE\nFROM t /* EXEC */")
	require.True(t, ok)
	assert.NotContains(t, masked, "DROP")
	assert.NotContains(t, masked, "DELETE")
	assert.NotContains(t, masked, "EXEC")
	assert.Contains(t, masked, "FROM t")
}

const planSelect = `<ShowPlanXML xmlns="http://schemas.microsoft.com/sqlserver/2004/07/showplan" Version="1.599"><BatchSequence><Batch><Statements>
<StmtSimple StatementText="SELECT ..." StatementId="1" StatementType="SELECT"><QueryPlan><RelOp NodeId="0" PhysicalOp="Nested Loops">
<IndexScan><Object Database="[shop]" Schema="[sales]" Table="[orders]" Index="[PK_orders]" Alias="[o]"></Object></IndexScan>
<IndexScan><Object Database="[shop]" Schema="[sales]" Table="[orders]" Index="[IX_orders]"></Object></IndexScan>
<TableScan><Object Database="[warehouse]" Schema="[dbo]" Table="[daily]"></Object></TableScan>
</RelOp></QueryPlan></StmtSimple></Statements></Batch></BatchSequence></ShowPlanXML>`

func TestParseShowPlanListsEachObjectOnce(t *testing.T) {
	summary, err := parseShowPlan([][]byte{[]byte(planSelect)})
	require.NoError(t, err)
	assert.False(t, summary.opaque)
	assert.Equal(t, []planObject{
		{Database: "[shop]", Schema: "[sales]", Table: "[orders]"},
		{Database: "[warehouse]", Schema: "[dbo]", Table: "[daily]"},
	}, summary.objects)
}

func TestParseShowPlanRefusesAnythingButOneSelect(t *testing.T) {
	two := `<ShowPlanXML><BatchSequence><Batch><Statements>
<StmtSimple StatementType="SELECT WITHOUT QUERY"/><StmtSimple StatementType="DROP OBJECT"/>
</Statements></Batch></BatchSequence></ShowPlanXML>`
	_, err := parseShowPlan([][]byte{[]byte(two)})
	assert.ErrorIs(t, err, errReadOnly)

	into := `<ShowPlanXML><BatchSequence><Batch><Statements><StmtSimple StatementType="SELECT INTO"/></Statements></Batch></BatchSequence></ShowPlanXML>`
	_, err = parseShowPlan([][]byte{[]byte(into)})
	assert.ErrorIs(t, err, errReadOnly)

	cond := `<ShowPlanXML><BatchSequence><Batch><Statements><StmtCond/></Statements></Batch></BatchSequence></ShowPlanXML>`
	_, err = parseShowPlan([][]byte{[]byte(cond)})
	assert.ErrorIs(t, err, errReadOnly)

	_, err = parseShowPlan([][]byte{[]byte(planSelect), []byte(planSelect)})
	assert.ErrorIs(t, err, errReadOnly, "two SELECTs in one batch")

	_, err = parseShowPlan(nil)
	assert.ErrorIs(t, err, errReadOnly)
}

func TestParseShowPlanMarksWhatItCannotName(t *testing.T) {
	udf := `<ShowPlanXML><BatchSequence><Batch><Statements><StmtSimple StatementType="SELECT"><QueryPlan>
<ScalarOperator><UserDefinedFunction FunctionName="[shop].[dbo].[spend]"/></ScalarOperator>
</QueryPlan></StmtSimple></Statements></Batch></BatchSequence></ShowPlanXML>`
	summary, err := parseShowPlan([][]byte{[]byte(udf)})
	require.NoError(t, err)
	assert.True(t, summary.opaque, "a user-defined function may run a query of its own")

	remote := `<ShowPlanXML><BatchSequence><Batch><Statements><StmtSimple StatementType="SELECT"><QueryPlan>
<RelOp PhysicalOp="Remote Query"><RemoteQuery RemoteSource="linked"/></RelOp>
</QueryPlan></StmtSimple></Statements></Batch></BatchSequence></ShowPlanXML>`
	summary, err = parseShowPlan([][]byte{[]byte(remote)})
	require.NoError(t, err)
	assert.True(t, summary.opaque, "a linked server is outside the catalogue")
}

func TestQueryDatabaseFallsBack(t *testing.T) {
	assert.Equal(t, "q", (&Config{QueryDatabase: "q", Database: "d"}).queryDatabase())
	assert.Equal(t, "d", (&Config{Database: "d"}).queryDatabase())
	assert.Equal(t, "master", (&Config{}).queryDatabase())
}

func TestCheckReadStatementEndsACommentAtACarriageReturn(t *testing.T) {
	assert.Error(t, checkReadStatement("SELECT 1 --x\rDROP TABLE t"))
	assert.NoError(t, checkReadStatement("SELECT 1 -- drop it\r\nFROM t"))
}
