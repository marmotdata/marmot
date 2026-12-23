package postgresql

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	sqllineage "github.com/marmotdata/plugin-sdk/lineage/sql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestViewLineage_Integration runs the view column-lineage path end-to-end
// against a real PostgreSQL. Point MARMOT_TEST_PG_DSN at any reachable
// instance; the default is the testenv service (docker compose service
// "postgres" exposed on localhost:5433 with airflow/airflow credentials).
// The test creates and drops its own schema so it is safe to run against
// a persistent instance.
func TestViewLineage_Integration(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_PG_DSN")
	if dsn == "" {
		dsn = "postgres://airflow:airflow@localhost:5433/airflow?sslmode=disable"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Skipf("skipping: postgres not reachable at %s (%v). Bring up testenv: `docker compose -f testenv/docker-compose.yml up -d postgres`", dsn, err)
	}
	defer conn.Close(context.Background())

	const schemaName = "marmot_test_cll"
	// Fresh schema every run.
	_, err = conn.Exec(ctx, `DROP SCHEMA IF EXISTS `+schemaName+` CASCADE`)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `CREATE SCHEMA `+schemaName)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `DROP SCHEMA IF EXISTS `+schemaName+` CASCADE`)
	})

	_, err = conn.Exec(ctx, `
        CREATE TABLE `+schemaName+`.orders (
            id INT PRIMARY KEY,
            customer_id INT,
            total NUMERIC
        );
        CREATE VIEW `+schemaName+`.orders_by_customer AS
            SELECT customer_id,
                   SUM(total) AS total_spend,
                   COUNT(*)  AS n
            FROM `+schemaName+`.orders
            GROUP BY customer_id;
    `)
	require.NoError(t, err)

	// Talk to the same instance via the plugin's own connection path so
	// the code under test uses its production wiring.
	cc := conn.Config()
	src := &Source{
		config: &Config{
			Host:                 cc.Host,
			Port:                 int(cc.Port),
			User:                 cc.User,
			Password:             cc.Password,
			SSLMode:              "disable",
			IncludeColumns:       true,
			ExcludeSystemSchemas: true,
		},
	}
	require.NoError(t, src.initConnection(ctx, cc.Database))
	t.Cleanup(src.closeConnection)

	assets, err := src.discoverTablesAndViews(ctx, cc.Database)
	require.NoError(t, err)

	edges, err := src.discoverViewLineage(ctx, cc.Database, assets)
	require.NoError(t, err)

	viewEdge := findEdgeByTargetSuffix(edges, "orders_by_customer", "orders")
	require.NotNil(t, viewEdge, "expected view→orders lineage edge; got %d edges", len(edges))
	require.Equal(t, "DEPENDS_ON", viewEdge.Type)
	require.NotEmpty(t, viewEdge.ColumnLineage, "expected column-level lineage on view edge")

	byTarget := map[string]pluginsdk.ColumnEdge{}
	for _, ce := range viewEdge.ColumnLineage {
		byTarget[ce.ToColumn] = ce
	}

	if got, ok := byTarget["customer_id"]; assert.True(t, ok, "missing customer_id edge; got %v", byTarget) {
		assert.Equal(t, []string{"customer_id"}, got.FromColumns)
		assert.Empty(t, got.Transform, "customer_id is a plain projection, no transform")
	}
	if got, ok := byTarget["total_spend"]; assert.True(t, ok, "missing total_spend edge; got %v", byTarget) {
		assert.Equal(t, []string{"total"}, got.FromColumns)
		assert.Equal(t, "expression", got.Transform)
	}
}

// TestViewLineage_PostgresDialectRegistered guards the blank import of the
// postgres dialect: lineage/sql registers none itself, so without it every
// view would silently fall back to table-only lineage.
func TestViewLineage_PostgresDialectRegistered(t *testing.T) {
	require.True(t, sqllineage.Supported("postgres"))

	mrn := "mrn://asset/table/postgresql/shop.public.orders"
	assetIdx := map[schemaTable]*pluginsdk.Asset{
		{schema: "public", table: "orders"}: {
			MRN:    &mrn,
			Schema: map[string]string{"columns": `[{"column_name":"customer_id","data_type":"integer"},{"column_name":"total","data_type":"numeric"}]`},
		},
	}

	var extractor sqllineage.Extractor
	got, err := extractor.Extract(context.Background(), sqllineage.ExtractRequest{
		SQL:             "SELECT customer_id, sum(total) AS total_spend FROM public.orders GROUP BY customer_id",
		Dialect:         "postgres",
		DefaultDatabase: "shop",
		DefaultSchema:   "public",
		Sources:         buildExtractSources(assetIdx, "shop"),
	})
	require.NoError(t, err)
	assert.ElementsMatch(t, []pluginsdk.ColumnEdge{
		{FromColumns: []string{"customer_id"}, ToColumn: "customer_id", Confidence: 1},
		{FromColumns: []string{"total"}, ToColumn: "total_spend", Transform: "expression", Confidence: 1},
	}, got[mrn])
}

func findEdgeByTargetSuffix(edges []pluginsdk.LineageEdge, targetContains, sourceContains string) *pluginsdk.LineageEdge {
	for i := range edges {
		e := &edges[i]
		if strings.Contains(e.Target, targetContains) && strings.Contains(e.Source, sourceContains) {
			return e
		}
	}
	return nil
}
