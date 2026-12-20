package airbyte

import (
	"context"
	"fmt"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func baseConfig(url string) pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"api_url": url, "client_id": "client", "client_secret": "secret"}
}

func TestValidateDefaults(t *testing.T) {
	cfg, err := parseConfig(pluginsdk.RawConfig{"client_id": "c", "client_secret": "s"})
	require.NoError(t, err)
	assert.Equal(t, defaultAPIURL, cfg.APIURL)
	assert.Equal(t, defaultPageSize, cfg.PageSize)
	assert.True(t, cfg.IncludeColumnLineage)

	cfg, err = parseConfig(pluginsdk.RawConfig{"api_token": "t", "include_column_lineage": false, "api_url": "https://airbyte.example.com/api/public/v1/"})
	require.NoError(t, err)
	assert.False(t, cfg.IncludeColumnLineage)
	assert.Equal(t, "https://airbyte.example.com/api/public/v1", cfg.APIURL)
}

func TestValidateRefuses(t *testing.T) {
	for name, raw := range map[string]pluginsdk.RawConfig{
		"no credentials":       {},
		"both kinds":           {"client_id": "c", "client_secret": "s", "api_token": "t"},
		"id without secret":    {"client_id": "c"},
		"bad scheme":           {"api_token": "t", "api_url": "ftp://airbyte"},
		"credentials in URL":   {"api_token": "t", "api_url": "https://user:pass@airbyte"},
		"bad workspace":        {"api_token": "t", "workspaces": []any{"analytics"}},
		"bad tools connection": {"api_token": "t", "tools": map[string]any{"connections": []any{"x"}}},
		"page size":            {"api_token": "t", "page_size": 500},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseConfig(raw)
			assert.Error(t, err)
		})
	}
}

func TestConfigSpec(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateConfigSpec(Meta().ConfigSpec))
	for _, f := range Meta().ConfigSpec {
		if f.Name == "client_secret" || f.Name == "api_token" {
			assert.True(t, f.Sensitive, f.Name)
		}
	}
}

func discover(t *testing.T, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	t.Helper()
	return (&Source{}).Discover(context.Background(), raw)
}

func TestDiscover(t *testing.T) {
	f, srv := newFake(t)
	result, err := discover(t, baseConfig(srv.URL))
	require.NoError(t, err)

	byMRN := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		byMRN[*a.MRN] = a
	}
	pipelineMRN := "mrn://asset/pipeline/airbyte/" + connID
	require.Len(t, byMRN, 4)
	ws := byMRN["mrn://asset/workspace/airbyte/"+wsID]
	assert.Equal(t, "Analytics", *ws.Name)
	assert.Equal(t, map[string]any{"workspace_id": wsID, "data_residency": "auto"}, ws.Metadata)
	src := byMRN["mrn://asset/source/airbyte/"+srcID]
	assert.Equal(t, "Shop DB", *src.Name)
	assert.Equal(t, "postgres", src.Metadata["connector_type"])
	assert.Equal(t, "2024-06-09T21:50:30Z", src.Metadata["created_at"])
	_, hasConfig := src.Metadata["configuration"]
	assert.False(t, hasConfig, "connector configuration never goes into metadata")
	dst := byMRN["mrn://asset/destination/airbyte/"+dstID]
	assert.Equal(t, "snowflake", dst.Metadata["connector_type"])

	p := byMRN[pipelineMRN]
	assert.Equal(t, "Pipeline", p.Type)
	assert.Equal(t, "Shop to warehouse", *p.Name)
	assert.Equal(t, "active", p.Metadata["status"])
	assert.Equal(t, "cron", p.Metadata["schedule_type"])
	assert.Equal(t, "shop_", p.Metadata["prefix"])
	assert.Equal(t, []string{"finance"}, p.Metadata["airbyte_tags"])
	assert.Equal(t, 2, p.Metadata["stream_count"])
	streams := p.Metadata["streams"].([]StreamFields)
	assert.Equal(t, "customers", streams[0].Name)
	assert.Equal(t, []string{"id", "email", "total"}, streams[1].SelectedFields)
	assert.Equal(t, []string{"hashing"}, streams[1].Mappers)

	edges := map[string]pluginsdk.LineageEdge{}
	for _, e := range result.Lineage {
		key := e.Source + " -" + e.Type + "-> " + e.Target
		_, dup := edges[key]
		require.False(t, dup, "edge %s sent twice", key)
		edges[key] = e
	}
	ordersSrc := "mrn://asset/table/postgresql@host=shop-db.example.com:5432/shop.public.orders"
	ordersDst := "mrn://asset/table/snowflake/analytics.raw.shop_orders"
	for _, key := range []string{
		"mrn://asset/workspace/airbyte/" + wsID + " -CONTAINS-> mrn://asset/source/airbyte/" + srcID,
		"mrn://asset/workspace/airbyte/" + wsID + " -CONTAINS-> mrn://asset/destination/airbyte/" + dstID,
		"mrn://asset/workspace/airbyte/" + wsID + " -CONTAINS-> " + pipelineMRN,
		"mrn://asset/source/airbyte/" + srcID + " -FEEDS-> " + pipelineMRN,
		pipelineMRN + " -PRODUCES-> mrn://asset/destination/airbyte/" + dstID,
		ordersSrc + " -FEEDS-> " + pipelineMRN,
		"mrn://asset/table/postgresql@host=shop-db.example.com:5432/shop.public.customers -FEEDS-> " + pipelineMRN,
		pipelineMRN + " -PRODUCES-> " + ordersDst,
		pipelineMRN + " -PRODUCES-> mrn://asset/table/snowflake/analytics.raw.shop_customers",
		ordersSrc + " -DEPENDS_ON-> " + ordersDst,
	} {
		assert.Contains(t, edges, key)
	}
	assert.Len(t, edges, 10)
	columns := edges[ordersSrc+" -DEPENDS_ON-> "+ordersDst]
	assert.Equal(t, pipelineMRN, columns.JobMRN)
	assert.Equal(t, []pluginsdk.ColumnEdge{
		{FromColumns: []string{"id"}, ToColumn: "ID"},
		{FromColumns: []string{"email"}, ToColumn: "EMAIL_HASHED"},
		{FromColumns: []string{"total"}, ToColumn: "TOTAL"},
	}, columns.ColumnLineage)
	assert.Equal(t, 1, f.tokens, "one token serves the whole run")
	assert.Equal(t, []string{"POST /applications/token"}, f.writes, "discovery only reads after signing in")
}

func TestDiscoverWithoutColumnLineage(t *testing.T) {
	_, srv := newFake(t)
	raw := baseConfig(srv.URL)
	raw["include_column_lineage"] = false
	result, err := discover(t, raw)
	require.NoError(t, err)
	for _, e := range result.Lineage {
		assert.NotEqual(t, "DEPENDS_ON", e.Type)
	}
}

func TestDiscoverPaginates(t *testing.T) {
	f, srv := newFake(t)
	for i := range 4 {
		f.workspaces = append(f.workspaces, map[string]any{"workspaceId": fmt.Sprintf("00000000-0000-4000-8000-00000000000%d", i), "name": fmt.Sprintf("ws%d", i)})
	}
	raw := baseConfig(srv.URL)
	raw["page_size"] = 2
	result, err := discover(t, raw)
	require.NoError(t, err)
	n := 0
	for _, a := range result.Assets {
		if a.Type == typeWorkspace {
			n++
		}
	}
	assert.Equal(t, 5, n)
	var pages []string
	for _, r := range f.requests {
		if strings.HasPrefix(r, "GET /workspaces") {
			pages = append(pages, r)
		}
	}
	assert.Equal(t, []string{"GET /workspaces?limit=2&offset=0", "GET /workspaces?limit=2&offset=2", "GET /workspaces?limit=2&offset=4"}, pages)
}

func TestDiscoverWorkspaceFilter(t *testing.T) {
	f, srv := newFake(t)
	raw := baseConfig(srv.URL)
	raw["workspaces"] = []any{wsID}
	_, err := discover(t, raw)
	require.NoError(t, err)
	assert.Contains(t, f.requests, "GET /connections?limit=100&offset=0&workspaceIds="+wsID)

	raw["workspaces"] = []any{"99999999-9999-4999-8999-999999999999"}
	_, err = discover(t, raw)
	require.ErrorContains(t, err, "not visible")
}

// A list that fails fails the run, rather than sending what was read so far (R-PLUGIN-8).
func TestDiscoverFailsOnPartialRead(t *testing.T) {
	f, srv := newFake(t)
	f.failPath, f.failStatus = "/destinations", 403
	_, err := discover(t, baseConfig(srv.URL))
	require.ErrorContains(t, err, "listing destinations")
}

func TestDiscoverFailsOnUnlistedSource(t *testing.T) {
	f, srv := newFake(t)
	f.sources = nil
	_, err := discover(t, baseConfig(srv.URL))
	require.ErrorContains(t, err, "did not list")
}

func TestStaticToken(t *testing.T) {
	f, srv := newFake(t)
	_, err := discover(t, pluginsdk.RawConfig{"api_url": srv.URL, "api_token": "static"})
	require.NoError(t, err)
	assert.Equal(t, 0, f.tokens)
}

func TestBadCredentials(t *testing.T) {
	_, srv := newFake(t)
	raw := baseConfig(srv.URL)
	raw["client_secret"] = "wrong"
	_, err := discover(t, raw)
	require.ErrorContains(t, err, "signing in")
	assert.NotContains(t, err.Error(), "wrong")
}

func TestColumnLineageMappers(t *testing.T) {
	to, _ := destinationDataset("postgres", configMap{"host": "h", "database": "d", "schema": "s"}, namespaceRule{}, streamRef{Name: "t"})
	s := stream{
		SelectedFields: []selectedField{{FieldPath: []string{"id"}}, {FieldPath: []string{"Name"}}, {FieldPath: []string{"secret"}}, {FieldPath: []string{"address", "city"}}, {FieldPath: []string{"address", "zip"}}},
		Mappers: []mapper{
			{Type: "field-renaming", MapperConfiguration: map[string]any{"originalFieldName": "Name", "newFieldName": "full-name"}},
			{Type: "field-filtering", MapperConfiguration: map[string]any{"targetField": "secret"}},
			{Type: "row-filtering", MapperConfiguration: map[string]any{}},
		},
	}
	assert.Equal(t, []pluginsdk.ColumnEdge{
		{FromColumns: []string{"id"}, ToColumn: "id"},
		{FromColumns: []string{"Name"}, ToColumn: "full_name"},
		{FromColumns: []string{"address"}, ToColumn: "address"},
	}, columnLineage(s, to))
	assert.Nil(t, columnLineage(stream{}, to), "every field synced: the API does not list them")
}

func TestCreatedAt(t *testing.T) {
	assert.Equal(t, "2024-06-09T21:50:30Z", createdAt(1717969830))
	assert.Equal(t, "2024-06-09T21:50:30Z", createdAt(1717969830000))
	assert.Equal(t, "", createdAt(0))
}
