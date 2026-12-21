package dataplex

import (
	"context"
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	ordersMRN  = "mrn://asset/table/bigquery@native/e2e-project.sales.orders"
	revenueMRN = "mrn://asset/table/bigquery@native/e2e-project.sales.daily_revenue"
	datasetMRN = "mrn://asset/dataset/bigquery@native/e2e-project.sales"
	bucketMRN  = "mrn://asset/bucket/gcs@lake/e2e-raw"
	groupMRN   = "mrn://asset/entrygroup/dataplex@z/e2e-project.us.crm"
	accountMRN = "mrn://asset/table/dataplex@z/e2e-project.us.crm.accounts"
	processMRN = "mrn://asset/process/dataplex@z/e2e-project.us.daily-revenue"
)

func baseConfig() pluginsdk.RawConfig {
	return pluginsdk.RawConfig{
		"project_ids":  []any{"e2e-project"},
		"locations":    []any{"us"},
		"zone":         "z",
		"system_zones": map[string]any{"e2e-project": "native", "gcs": "lake"},
	}
}

func discover(t *testing.T, f *fakeAPI, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	t.Helper()
	s := &Source{connect: func(context.Context, *Config) (api, error) { return f, nil }}
	return s.Discover(context.Background(), raw)
}

func byMRN(res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		out[*a.MRN] = a
	}
	return out
}

func columnsOf(t *testing.T, a pluginsdk.Asset) []pluginsdk.Column {
	t.Helper()
	raw, ok := a.Schema["columns"]
	require.True(t, ok, "asset %s has no columns", *a.MRN)
	var cols []pluginsdk.Column
	require.NoError(t, json.Unmarshal([]byte(raw), &cols))
	return cols
}

func TestDiscover_Assets(t *testing.T) {
	res, err := discover(t, catalog(t), baseConfig())
	require.NoError(t, err)
	assets := byMRN(res)

	var mrns []string
	for _, a := range res.Assets {
		mrns = append(mrns, *a.MRN)
	}
	// @dataplex is read through the glossary API, so its entries make no assets.
	assert.ElementsMatch(t, []string{datasetMRN, revenueMRN, ordersMRN, bucketMRN, groupMRN, accountMRN, processMRN}, mrns)

	orders := assets[ordersMRN]
	assert.Equal(t, "Table", orders.Type)
	assert.Equal(t, []string{"BigQuery"}, orders.Providers)
	assert.Equal(t, "orders", *orders.Name)
	assert.True(t, orders.AttachOnly, "attach_only defaults to true for native entries")
	require.NotNil(t, orders.Description)
	assert.Equal(t, "One row per order.\nLoaded & checked nightly.", *orders.Description)
	assert.Equal(t, []string{"Data Ops", "Jane Doe"}, orders.Metadata["owners"], "contact ids and email addresses are never recorded")
	assert.Equal(t, map[string]any{
		"entry_name":           bqGroup + "/entries/bigquery.googleapis.com/projects/e2e-project/datasets/sales/tables/orders",
		"entry_type":           bq + "table",
		"entry_group":          "@bigquery",
		"project":              "e2e-project",
		"location":             "us",
		"fully_qualified_name": "bigquery:e2e-project.sales.orders",
		"system":               "BigQuery",
		"platform":             "GCP",
		"resource":             "//bigquery.googleapis.com/projects/e2e-project/datasets/sales/tables/orders",
		"labels":               map[string]string{"env": "prod"},
		// api_token and the URL with a password are dropped; the column-level aspect and Dataplex's usage aspect are left out.
		"aspects": map[string]any{"data-classification": map[string]any{"level": "internal", "reviewed": true}},
	}, orders.Metadata["dataplex"])
	assert.Equal(t, []pluginsdk.Column{
		{Name: "order_id", DataType: "INT64", Nullable: false, Description: "Order key"},
		{Name: "amount", DataType: "NUMERIC", Nullable: true, Description: "Order total in GBP"},
		{Name: "shipping", DataType: "RECORD", Nullable: true},
		{Name: "shipping.city", DataType: "STRING", Nullable: true},
	}, columnsOf(t, orders))

	assert.Equal(t, "Dataset", assets[datasetMRN].Type)
	assert.True(t, assets[datasetMRN].AttachOnly)
	assert.Equal(t, "Bucket", assets[bucketMRN].Type)
	assert.Equal(t, []string{"GCS"}, assets[bucketMRN].Providers)

	group := assets[groupMRN]
	assert.Equal(t, "EntryGroup", group.Type)
	assert.Equal(t, "CRM", *group.Name)
	assert.False(t, group.AttachOnly)
	assert.Equal(t, map[string]string{"team": "sales"}, group.Metadata["dataplex"].(map[string]any)["labels"])

	account := assets[accountMRN]
	assert.Equal(t, "Table", account.Type, "a custom entry's type comes from its generic aspect")
	assert.Equal(t, []string{"Dataplex"}, account.Providers)
	assert.Equal(t, "CRM accounts", *account.Name)
	assert.Equal(t, "Customer accounts kept in the CRM", *account.Description)
	assert.False(t, account.AttachOnly)

	process := assets[processMRN]
	assert.Equal(t, "daily revenue rollup", *process.Name)
	assert.Equal(t, map[string]any{
		"process":             numLoc + "/processes/daily-revenue",
		"project":             "e2e-project",
		"location":            "us",
		"process_origin":      "BIGQUERY",
		"process_origin_name": "projects/e2e-project/locations/us",
	}, process.Metadata["dataplex"], "process attributes, which may hold SQL, are not read")
}

func TestDiscover_Lineage(t *testing.T) {
	res, err := discover(t, catalog(t), baseConfig())
	require.NoError(t, err)
	assert.ElementsMatch(t, []pluginsdk.LineageEdge{
		{Source: groupMRN, Target: accountMRN, Type: "CONTAINS"},
		{Source: datasetMRN, Target: revenueMRN, Type: "CONTAINS"},
		{Source: datasetMRN, Target: ordersMRN, Type: "CONTAINS"},
		{Source: ordersMRN, Target: processMRN, Type: "FEEDS"},
		{Source: processMRN, Target: revenueMRN, Type: "PRODUCES"},
		{Source: ordersMRN, Target: revenueMRN, Type: "DEPENDS_ON", JobMRN: processMRN, ColumnLineage: []pluginsdk.ColumnEdge{{FromColumns: []string{"amount"}, ToColumn: "total"}}},
	}, res.Lineage)
}

func TestDiscover_LineageWithoutProcesses(t *testing.T) {
	raw := baseConfig()
	raw["include_processes"] = false
	f := catalog(t)
	res, err := discover(t, f, raw)
	require.NoError(t, err)
	assert.NotContains(t, byMRN(res), processMRN)
	var lineage []pluginsdk.LineageEdge
	for _, l := range res.Lineage {
		if l.Type != "CONTAINS" {
			lineage = append(lineage, l)
		}
	}
	assert.Equal(t, []pluginsdk.LineageEdge{
		{Source: ordersMRN, Target: revenueMRN, Type: "DEPENDS_ON", ColumnLineage: []pluginsdk.ColumnEdge{{FromColumns: []string{"amount"}, ToColumn: "total"}}},
	}, lineage)
	for _, call := range f.calls {
		assert.NotContains(t, call, "Process", "processes are not read when they are not catalogued")
	}
}

func TestDiscover_Glossary(t *testing.T) {
	res, err := discover(t, catalog(t), baseConfig())
	require.NoError(t, err)
	terms := map[string]pluginsdk.GlossaryTerm{}
	for _, tm := range res.GlossaryTerms {
		terms[tm.Name] = tm
	}
	require.Len(t, terms, 4)
	assert.Equal(t, "", terms["Commerce"].Parent)
	assert.Equal(t, "Commerce terms", terms["Commerce"].Definition)
	assert.Equal(t, "Commerce", terms["Commerce.Sales"].Parent)

	order := terms["Commerce.Order"]
	assert.Equal(t, "Commerce.Sales", order.Parent)
	assert.Equal(t, "A confirmed purchase", order.Definition)
	// The link names the table's entry with the project number and points at a column; it lands on the table.
	assert.Equal(t, []string{ordersMRN}, order.AssetMRNs)

	revenue := terms["Commerce.Revenue"]
	assert.Equal(t, "Commerce", revenue.Parent)
	assert.Equal(t, []string{revenueMRN, ordersMRN}, revenue.AssetMRNs)
	assert.Equal(t, []string{"Commerce.Order"}, revenue.RelatedTerms)
	assert.Empty(t, revenue.Synonyms)
}

// A term linked to an entry the run did not import is resolved through the entry's fully qualified name.
func TestDiscover_GlossaryLinkOutsideTheRun(t *testing.T) {
	raw := baseConfig()
	raw["entry_groups"] = []any{"crm"}
	res, err := discover(t, catalog(t), raw)
	require.NoError(t, err)
	for _, tm := range res.GlossaryTerms {
		if tm.Name == "Commerce.Revenue" {
			assert.Equal(t, []string{revenueMRN, ordersMRN}, tm.AssetMRNs)
		}
	}
}

func TestDiscover_AttachOnlyOff(t *testing.T) {
	raw := baseConfig()
	raw["attach_only"] = false
	res, err := discover(t, catalog(t), raw)
	require.NoError(t, err)
	for _, a := range res.Assets {
		assert.False(t, a.AttachOnly, *a.MRN)
	}
}

func TestDiscover_ExplicitEntryGroups(t *testing.T) {
	raw := baseConfig()
	// @pubsub has no resources in this location, so Dataplex has no such group there: it is skipped.
	raw["entry_groups"] = []any{"@pubsub", "@cloud_storage"}
	raw["include_lineage"] = false
	raw["include_glossary"] = false
	res, err := discover(t, catalog(t), raw)
	require.NoError(t, err)
	require.Len(t, res.Assets, 1)
	assert.Equal(t, bucketMRN, *res.Assets[0].MRN)

	// A custom group that does not exist is a mistake, not an empty group.
	raw["entry_groups"] = []any{"missing"}
	_, err = discover(t, catalog(t), raw)
	require.Error(t, err)
}

// Any failed read fails the run, so a partial read never withdraws assets.
func TestDiscover_FailsOnPartialReads(t *testing.T) {
	for _, failOn := range []string{"listEntryGroups", "listEntries " + gcsGroup, "getEntry " + crmGroup, "listTerms", "lookupEntryLinks", "searchLinks", "linkProcesses", "getProcess"} {
		t.Run(failOn, func(t *testing.T) {
			f := catalog(t)
			f.failOn = failOn
			_, err := discover(t, f, baseConfig())
			require.Error(t, err)
			assert.Contains(t, err.Error(), "permission denied")
		})
	}
}

// Two runs over an unchanged catalog send the same result.
func TestDiscover_Idempotent(t *testing.T) {
	a, err := discover(t, catalog(t), baseConfig())
	require.NoError(t, err)
	b, err := discover(t, catalog(t), baseConfig())
	require.NoError(t, err)
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	assert.JSONEq(t, string(ja), string(jb))
}

func TestValidate(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(baseConfig())
	require.NoError(t, err)

	for name, change := range map[string]func(pluginsdk.RawConfig){
		"no projects":     func(r pluginsdk.RawConfig) { delete(r, "project_ids") },
		"no locations":    func(r pluginsdk.RawConfig) { r["locations"] = []any{} },
		"bad project":     func(r pluginsdk.RawConfig) { r["project_ids"] = []any{"Bad Project!"} },
		"bad location":    func(r pluginsdk.RawConfig) { r["locations"] = []any{"us/../x"} },
		"bad entry group": func(r pluginsdk.RawConfig) { r["entry_groups"] = []any{"a/b"} },
		"auth off with key": func(r pluginsdk.RawConfig) {
			r["disable_auth"] = true
			r["credentials"] = map[string]any{"credentials_json": "{}"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			raw := baseConfig()
			change(raw)
			_, err := s.Validate(raw)
			assert.Error(t, err)
		})
	}
}

func TestParseConfig_Defaults(t *testing.T) {
	cfg, err := parseConfig(baseConfig())
	require.NoError(t, err)
	assert.True(t, cfg.AttachOnly)
	assert.True(t, cfg.IncludeGlossary)
	assert.True(t, cfg.IncludeLineage)
	assert.True(t, cfg.IncludeProcesses)
}

func TestHTMLToText(t *testing.T) {
	assert.Equal(t, "Title\nLine one\nLine <two>", htmlToText("<h1>Title</h1><div>Line   one<br/>Line &lt;two&gt;</div>"))
}
