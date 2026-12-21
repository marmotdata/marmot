package atlas

import (
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const sqlServer = "sqlsrv01.database.windows.net"

// purviewFake is an Azure SQL database as Purview's scanner records it: the database, a table with columns, owner and expert contacts that hold only Entra object IDs, and a copy activity with a column mapping into a Data Lake file.
func purviewFake() *fakeAtlas {
	f := newFake()
	f.add(map[string]any{
		"guid": "pv-db", "typeName": "azure_sql_db", "status": "ACTIVE", "collectionId": "finance",
		"attributes": map[string]any{"qualifiedName": "mssql://" + sqlServer + "/shop", "name": "shop"},
	})
	cols := []map[string]any{
		{"guid": "pv-c1", "typeName": "azure_sql_column", "status": "ACTIVE", "attributes": map[string]any{"qualifiedName": "mssql://" + sqlServer + "/shop/sales/orders#id", "name": "id", "data_type": "int"}},
		{"guid": "pv-c2", "typeName": "azure_sql_column", "status": "ACTIVE", "attributes": map[string]any{"qualifiedName": "mssql://" + sqlServer + "/shop/sales/orders#amount", "name": "amount", "data_type": "money", "userDescription": "Order total"}},
	}
	f.add(map[string]any{
		"guid": "pv-orders", "typeName": "azure_sql_table", "status": "ACTIVE", "collectionId": "finance",
		"attributes": map[string]any{
			"qualifiedName": "mssql://" + sqlServer + "/shop/sales/orders", "name": "orders",
			"owner": "3fa85f64-5717-4562-b3fc-2c963f66afa6", "userDescription": "Orders from the web shop",
		},
		"relationshipAttributes": map[string]any{
			"columns": []any{
				map[string]any{"guid": "pv-c1", "typeName": "azure_sql_column", "displayText": "id"},
				map[string]any{"guid": "pv-c2", "typeName": "azure_sql_column", "displayText": "amount"},
			},
			"inputToProcesses": []any{ref("pv-copy", "azure_data_factory_copy_activity", "adf://copy-orders")},
		},
		"contacts": map[string]any{
			"Owner":  []any{map[string]any{"id": "3fa85f64-5717-4562-b3fc-2c963f66afa6", "info": "jane.doe@contoso.com"}},
			"Expert": []any{map[string]any{"id": "9b2e4c11-0000-4000-8000-00000000e001", "info": "SQL expert"}},
		},
		"classifications": []any{map[string]any{"typeName": "MICROSOFT.FINANCIAL.CREDIT_CARD_NUMBER"}},
		"meanings":        []any{map[string]any{"termGuid": "pv-term", "displayText": "Order"}},
	}, cols...)
	f.add(map[string]any{
		"guid": "pv-copy", "typeName": "azure_data_factory_copy_activity", "status": "ACTIVE",
		"attributes": map[string]any{
			"qualifiedName": "adf://copy-orders", "name": "Copy orders",
			"inputs":        []any{ref("pv-orders", "azure_sql_table", "mssql://"+sqlServer+"/shop/sales/orders")},
			"outputs":       []any{ref("pv-file", "azure_datalake_gen2_path", "https://lake.dfs.core.windows.net/raw/orders.parquet")},
			"columnMapping": `[{"DatasetMapping":{"Source":"mssql://` + sqlServer + `/shop/sales/orders","Sink":"https://lake.dfs.core.windows.net/raw/orders.parquet"},"ColumnMapping":[{"Source":"id","Sink":"order_id"},{"Source":"amount","Sink":"amount"}]}]`,
		},
	})
	f.purviewHits = []map[string]any{
		{"id": "pv-db", "entityType": "azure_sql_db", "qualifiedName": "mssql://" + sqlServer + "/shop"},
		{"id": "pv-orders", "entityType": "azure_sql_table", "qualifiedName": "mssql://" + sqlServer + "/shop/sales/orders"},
		{"id": "pv-c1", "entityType": "azure_sql_column"},
	}
	return f
}

func TestPurview_SQLTableLandsOnTheSQLServerPluginsAsset(t *testing.T) {
	f := purviewFake()
	cred := &staticCredential{}
	res, err := discoverPurview(t, f, cred, pluginsdk.RawConfig{
		"collections": []string{"finance"}, "type_names": []string{"azure_sql_table", "azure_sql_db"}, "include_glossary": false,
	})
	require.NoError(t, err)

	// Without a system_zones entry the server's address is a host hint, which Marmot resolves through plugins/mssql's zone binding.
	table := findAsset(res, "mrn://asset/table/sql-server@host="+sqlServer+":1433/shop.sales.orders")
	require.NotNil(t, table, "%v", mrns(res))
	assert.Equal(t, []string{"SQL Server"}, table.Providers)
	assert.Equal(t, "Orders from the web shop", *table.Description)
	assert.Equal(t, []string{"MICROSOFT.FINANCIAL.CREDIT_CARD_NUMBER"}, table.Tags)
	assert.NotContains(t, table.Metadata, "owners", "an owner that is an object ID is left out")
	assert.Equal(t, "finance", table.Metadata["atlas"].(map[string]any)["collection"])
	assert.NotContains(t, table.Metadata["atlas"], "cluster")
	assert.NotContains(t, table.Schema["columns"], "jane.doe")
	assert.Contains(t, table.Schema["columns"], `"column_name":"amount"`)
	assert.Contains(t, table.Schema["columns"], `"description":"Order total"`)

	db := "mrn://asset/database/sql-server@host=" + sqlServer + ":1433/shop"
	require.NotNil(t, findAsset(res, db))
	assert.NotNil(t, findEdge(res, db, *table.MRN, "CONTAINS"))

	proc := "mrn://asset/process/purview/adf:--copy-orders"
	require.NotNil(t, findAsset(res, proc), "%v", mrns(res))
	file := "mrn://asset/path/purview/https:--lake.dfs.core.windows.net-raw-orders.parquet"
	assert.NotNil(t, findEdge(res, *table.MRN, proc, "FEEDS"))
	assert.NotNil(t, findEdge(res, proc, file, "PRODUCES"))
	col := findEdge(res, *table.MRN, file, "DEPENDS_ON")
	require.NotNil(t, col, "%v", res.Lineage)
	assert.Equal(t, proc, col.JobMRN)
	assert.Equal(t, []pluginsdk.ColumnEdge{{FromColumns: []string{"id"}, ToColumn: "order_id"}, {FromColumns: []string{"amount"}, ToColumn: "amount"}}, col.ColumnLineage)

	// Contacts carry only Entra object IDs and notes, so nothing of them is recorded anywhere.
	all, err := json.Marshal(res)
	require.NoError(t, err)
	for _, v := range []string{"3fa85f64", "9b2e4c11", "jane.doe", "SQL expert"} {
		assert.NotContains(t, string(all), v)
	}

	assert.Equal(t, []string{purviewScope}, cred.scopes)
	search := f.requestsTo("/datamap/api/search/query")
	require.Len(t, search, 1)
	assert.Equal(t, []string{purviewAPIVersion}, search[0].query["api-version"])
	assert.Equal(t, "Bearer purview-token", search[0].auth)
	assert.Equal(t, map[string]any{"and": []any{
		map[string]any{"or": []any{map[string]any{"entityType": "azure_sql_table"}, map[string]any{"entityType": "azure_sql_db"}}},
		map[string]any{"collectionId": "finance"},
	}}, search[0].body["filter"])
	bulk := f.requestsTo("/datamap/api/atlas/v2/entity/bulk")
	require.NotEmpty(t, bulk)
	assert.Equal(t, []string{purviewAPIVersion}, bulk[0].query["api-version"])
	assert.NotContains(t, bulk[0].query["guid"], "pv-c1", "columns found by the search are read with their table")
}

func TestPurview_SystemZonesPlaceTheServer(t *testing.T) {
	res, err := discoverPurview(t, purviewFake(), &staticCredential{}, pluginsdk.RawConfig{"system_zones": map[string]any{sqlServer: "prod"}, "include_glossary": false})
	require.NoError(t, err)
	assert.NotNil(t, findAsset(res, "mrn://asset/table/sql-server@prod/shop.sales.orders"), "%v", mrns(res))
	assert.NotNil(t, findAsset(res, "mrn://asset/database/sql-server@prod/shop"))
}

func TestPurview_GlossaryAndMeanings(t *testing.T) {
	f := purviewFake()
	f.glossaries = []map[string]any{{"guid": "pv-g", "name": "Glossary", "qualifiedName": "Glossary"}}
	f.terms["pv-g"] = []map[string]any{{"guid": "pv-term", "name": "Order", "qualifiedName": "Order@Glossary", "longDescription": "<p>A purchase</p>", "status": "Approved"}}
	res, err := discoverPurview(t, f, &staticCredential{}, pluginsdk.RawConfig{"system_zones": map[string]any{sqlServer: "prod"}})
	require.NoError(t, err)
	var order *pluginsdk.GlossaryTerm
	for i := range res.GlossaryTerms {
		if res.GlossaryTerms[i].Name == "Glossary.Order" {
			order = &res.GlossaryTerms[i]
		}
	}
	require.NotNil(t, order)
	assert.Equal(t, "Glossary", order.Parent)
	assert.Equal(t, "<p>A purchase</p>", order.Definition)
	assert.Empty(t, order.Description)
	assert.Equal(t, []string{"mrn://asset/table/sql-server@prod/shop.sales.orders"}, order.AssetMRNs)
	glossary := f.requestsTo("/datamap/api/atlas/v2/glossary")
	require.Len(t, glossary, 1)
	assert.Equal(t, []string{purviewAPIVersion}, glossary[0].query["api-version"])
}
