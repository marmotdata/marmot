package marquez

import (
	"context"
	"encoding/json"
	"sort"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	mrnOrders    = "mrn://asset/table/postgresql@host=shop-db:5432/shop.public.orders"
	mrnCustomers = "mrn://asset/table/postgresql@host=shop-db:5432/shop.public.customers"
	mrnSummary   = "mrn://asset/table/postgresql@host=warehouse:5432/analytics.public.order_summary"
	mrnEvents    = "mrn://asset/topic/kafka@host=broker:9092/orders.events"
	mrnBuild     = "mrn://asset/task/airflow/shop-etl.orders_dag.build_order_summary"
	mrnStream    = "mrn://asset/job/flink/shop-etl.orders_stream"
	mrnCompact   = "mrn://asset/job/spark/shop-etl.nightly_app.compact_orders"
	mrnNightly   = "mrn://asset/job/openlineage/shop-etl.nightly_app"
	mrnNSEtl     = "mrn://asset/namespace/marquez/shop-etl"
)

func discover(t *testing.T, f *fake, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	res, err := (&Source{}).Discover(context.Background(), f.config(extra))
	require.NoError(t, err)
	return res
}

func byMRN(res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edgeSet(res *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range res.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	sort.Strings(out)
	return out
}

func TestValidate(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{})
	assert.Error(t, err, "url is required")
	_, err = s.Validate(pluginsdk.RawConfig{"url": "ftp://marquez:5000"})
	assert.Error(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"url": "http://marquez:5000", "page_size": 5000})
	assert.Error(t, err)
	_, err = s.Validate(pluginsdk.RawConfig{"url": "http://marquez:5000"})
	assert.NoError(t, err)

	cfg, err := loadConfig(pluginsdk.RawConfig{"url": "http://marquez:5000"})
	require.NoError(t, err)
	assert.True(t, cfg.IncludeJobs)
	assert.True(t, cfg.IncludeColumnLineage)
	assert.Equal(t, defaultPageSize, cfg.PageSize)
	cfg, err = loadConfig(pluginsdk.RawConfig{"url": "http://marquez:5000", "include_jobs": false})
	require.NoError(t, err)
	assert.False(t, cfg.IncludeJobs)
}

func TestDiscoverImportsTheFixture(t *testing.T) {
	f := newFake(t)
	// A page size of 1 makes every list take several pages.
	res := discover(t, f, map[string]any{"page_size": 1})
	assets := byMRN(res)

	var mrns []string
	for m := range assets {
		mrns = append(mrns, m)
	}
	assert.ElementsMatch(t, []string{
		"mrn://asset/namespace/marquez/default",
		"mrn://asset/namespace/marquez/kafka:--broker:9092",
		"mrn://asset/namespace/marquez/postgres:--shop-db:5432",
		"mrn://asset/namespace/marquez/postgres:--warehouse:5432",
		mrnNSEtl,
		mrnOrders, mrnCustomers, mrnSummary, mrnEvents,
		mrnBuild, mrnStream, mrnCompact, mrnNightly,
	}, mrns)

	orders := assets[mrnOrders]
	assert.Equal(t, "orders", *orders.Name)
	assert.Equal(t, "Table", orders.Type)
	assert.Equal(t, []string{"PostgreSQL"}, orders.Providers)
	assert.Equal(t, "Customer orders", *orders.Description, "the documentation facet wins over Marquez's own description")
	assert.Equal(t, []string{"SENSITIVE"}, orders.Tags)
	assert.Equal(t, map[string]any{
		"namespace":        "postgres://shop-db:5432",
		"openlineage_name": "shop.public.orders",
		"marquez_type":     "DB_TABLE",
		"source_name":      "postgres://shop-db:5432",
		"owner":            "team:orders",
		"owners":           []string{"team:orders"},
		"data_source":      "postgres://shop-db:5432/shop",
	}, orders.Metadata)
	assert.JSONEq(t, `[{"column_name":"id","data_type":"integer","description":"Order id"},{"column_name":"customer_id","data_type":"integer"},{"column_name":"amount","data_type":"numeric(10,2)","description":"Order total"}]`, orders.Schema["columns"])
	assert.Equal(t, []string{"mrn://asset/table/postgresql/postgres:--shop-db:5432.shop.public.orders"}, orders.PreviousMRNs, "the MRN releases before 0.13 gave the table")

	customers := assets[mrnCustomers]
	assert.Nil(t, customers.Description)
	assert.JSONEq(t, `[{"column_name":"id","data_type":"integer"},{"column_name":"region","data_type":"text","tags":["PII"]}]`, customers.Schema["columns"])
	assert.NotContains(t, customers.Metadata, "source_name", "Marquez's default source says nothing")

	assert.Equal(t, "Topic", assets[mrnEvents].Type)

	build := assets[mrnBuild]
	assert.Equal(t, "build_order_summary", *build.Name)
	assert.Equal(t, "Task", build.Type)
	assert.Equal(t, []string{"Airflow"}, build.Providers)
	assert.Equal(t, "Builds the daily order summary", *build.Description)
	assert.Equal(t, "INSERT INTO analytics.public.order_summary SELECT ...", *build.Query)
	assert.Equal(t, []pluginsdk.AssetExternalLink{{Name: "Source code", URL: "https://git.example.com/shop/etl/blob/main/dags/orders.py"}}, build.ExternalLinks)
	assert.Equal(t, map[string]any{
		"namespace":            "shop-etl",
		"job_name":             "orders_dag.build_order_summary",
		"job_type":             "Task",
		"marquez_type":         "BATCH",
		"location":             "https://git.example.com/shop/etl/blob/main/dags/orders.py",
		"source_code_url":      "https://git.example.com/shop/etl/blob/main/dags/orders.py",
		"source_code_repo_url": "https://git.example.com/shop/etl.git",
		"source_code_path":     "dags/orders.py",
		"source_code_version":  "4f2a9c1",
		"source_code_branch":   "main",
		"processing_type":      "BATCH",
		"integration":          "AIRFLOW",
	}, build.Metadata)
	for k := range build.Metadata {
		assert.NotContains(t, []string{"state", "latest_run", "run_id"}, k, "the latest run drifts")
	}

	stream := assets[mrnStream]
	assert.Equal(t, "STREAM", stream.Metadata["marquez_type"])
	assert.Equal(t, []string{"Flink"}, stream.Providers)

	compact := assets[mrnCompact]
	assert.Equal(t, "compact_orders", *compact.Name)
	assert.Equal(t, []string{"Spark"}, compact.Providers, "the producer comes from the latest run's parent facet")
	assert.Equal(t, "nightly_app", compact.Metadata["parent_job"])

	assert.Equal(t, sortedCopy([]string{
		mrnCustomers + " -DEPENDS_ON-> " + mrnSummary,
		mrnCustomers + " -FEEDS-> " + mrnBuild,
		mrnNSEtl + " -CONTAINS-> " + mrnNightly,
		mrnNSEtl + " -CONTAINS-> " + mrnCompact,
		mrnNSEtl + " -CONTAINS-> " + mrnStream,
		mrnNSEtl + " -CONTAINS-> " + mrnBuild,
		mrnNightly + " -CONTAINS-> " + mrnCompact,
		mrnOrders + " -DEPENDS_ON-> " + mrnSummary,
		mrnOrders + " -FEEDS-> " + mrnStream,
		mrnOrders + " -FEEDS-> " + mrnBuild,
		mrnBuild + " -PRODUCES-> " + mrnSummary,
		mrnStream + " -PRODUCES-> " + mrnEvents,
	}), edgeSet(res))

	for _, e := range res.Lineage {
		if e.Type != edgeDependsOn {
			continue
		}
		assert.Equal(t, mrnBuild, e.JobMRN)
		cols, _ := json.Marshal(e.ColumnLineage)
		switch e.Source {
		case mrnCustomers:
			assert.JSONEq(t, `[{"from_columns":["region"],"to_column":"region"}]`, string(cols), "an IDENTITY copy carries no transform")
		case mrnOrders:
			assert.JSONEq(t, `[{"from_columns":["amount"],"to_column":"total","transform":"AGGREGATION SUM"}]`, string(cols))
		}
	}
}

func sortedCopy(in []string) []string {
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}

func TestDiscoverIsDeterministic(t *testing.T) {
	f := newFake(t)
	first, _ := json.Marshal(discover(t, f, nil))
	second, _ := json.Marshal(discover(t, f, map[string]any{"page_size": 2}))
	assert.JSONEq(t, string(first), string(second))
}

func TestZoneReplacesHostHints(t *testing.T) {
	f := newFake(t)
	assets := byMRN(discover(t, f, map[string]any{"zone": "prod"}))
	assert.Contains(t, assets, "mrn://asset/table/postgresql@prod/shop.public.orders")
	assert.Contains(t, assets, "mrn://asset/task/airflow@prod/shop-etl.orders_dag.build_order_summary")
	assert.Contains(t, assets, "mrn://asset/namespace/marquez@prod/shop-etl")
	assert.Empty(t, assets["mrn://asset/table/postgresql@prod/shop.public.orders"].PreviousMRNs, "earlier releases never put a zone on these MRNs")
}

func TestNamespaceFilterAndSwitches(t *testing.T) {
	f := newFake(t)
	res := discover(t, f, map[string]any{"namespaces": []string{"shop-etl"}})
	assets := byMRN(res)
	assert.Len(t, assets, 5, "the namespace and its four jobs")
	assert.Contains(t, edgeSet(res), mrnOrders+" -FEEDS-> "+mrnBuild, "a job's inputs in other namespaces are still linked")

	res = discover(t, f, map[string]any{"include_jobs": false, "include_column_lineage": false})
	assert.Len(t, res.Assets, 9)
	assert.Empty(t, res.Lineage)

	res = discover(t, f, map[string]any{"include_jobs": false})
	for _, e := range res.Lineage {
		assert.Equal(t, edgeDependsOn, e.Type)
		assert.Empty(t, e.JobMRN)
	}
	assert.Len(t, res.Lineage, 2)
}

func TestDiscoverFailsOnAFailedRead(t *testing.T) {
	f := newFake(t)
	delete(f.bodies, key("/namespaces/shop-etl/jobs"))
	_, err := (&Source{}).Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "shop-etl")
}

func TestBearerToken(t *testing.T) {
	f := newFake(t)
	f.auth = "Bearer s3cret"
	_, err := (&Source{}).Discover(context.Background(), f.config(nil))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "s3cret")
	_, err = (&Source{}).Discover(context.Background(), f.config(map[string]any{"token": "s3cret"}))
	assert.NoError(t, err)
}

func TestBaseURLMayCarryTheAPIPath(t *testing.T) {
	f := newFake(t)
	_, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"url": f.srv.URL + "/api/v1/"})
	assert.NoError(t, err)
}

// A dbt model whose run names a parent is filed by Marquez under <parent>.<model>, but dbt sent the model's own name, which is what the OpenLineage endpoint names it by.
func TestOpenLineageJobName(t *testing.T) {
	parent := "dbt-run-shop"
	dbt := job{Namespace: "dbt", Name: "dbt-run-shop.shop.main.stg_orders", SimpleName: "shop.main.stg_orders", ParentJobName: &parent,
		Facets: map[string]interface{}{"jobType": map[string]interface{}{"integration": "DBT", "jobType": "MODEL"}}}
	assert.Equal(t, "shop.main.stg_orders", openLineageJobName(dbt))
	a := jobAsset(dbt, false, "")
	assert.Equal(t, "mrn://asset/model/dbt/dbt.shop.main.stg_orders", *a.MRN)
	assert.Equal(t, "dbt-run-shop.shop.main.stg_orders", a.Metadata["marquez_name"])

	airflowParent := "orders_dag"
	task := job{Namespace: "prod", Name: "orders_dag.load", SimpleName: "load", ParentJobName: &airflowParent,
		Facets: map[string]interface{}{"jobType": map[string]interface{}{"integration": "AIRFLOW", "jobType": "TASK"}}}
	assert.Equal(t, "orders_dag.load", openLineageJobName(task))
	assert.NotContains(t, jobAsset(task, false, "").Metadata, "marquez_name")

	// The DAG itself, known to Marquez only from its tasks' parent facets, is the DAG asset the endpoint files.
	dag := jobAsset(job{Namespace: "prod", Name: "orders_dag", SimpleName: "orders_dag"}, true, "")
	assert.Equal(t, "mrn://asset/dag/airflow/prod.orders_dag", *dag.MRN)
}
