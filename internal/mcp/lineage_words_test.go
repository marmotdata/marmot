package mcp

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/lineage"
)

// part is the text of one heading of a lineage answer, up to the next heading.
func part(t *testing.T, text, heading string) string {
	t.Helper()
	_, after, ok := strings.Cut(text, heading)
	require.True(t, ok, "no %q in:\n%s", heading, text)
	for _, next := range []string{"\nUPSTREAM", "\nDOWNSTREAM", "\nLINKED", "\nNext:"} {
		after, _, _ = strings.Cut(after, next)
	}
	return after
}

func TestLineageNamesEachRelation(t *testing.T) {
	orders := tableAsset(a1, "orders", "Table", "PostgreSQL")
	shop := tableAsset("db", "shop", "Database", "PostgreSQL")
	customers := tableAsset("c", "customers", "Table", "PostgreSQL")
	refunds := tableAsset("r", "refunds", "Table", "PostgreSQL")
	events := tableAsset("e", "order_events", "Topic", "Kafka")
	daily := tableAsset("d", "gmv_daily", "View", "PostgreSQL")
	board := tableAsset("b", "Sales", "Dashboard", "Metabase")
	tile := tableAsset("t", "Sales tile", "Tile", "Metabase")
	edge := func(from, to *asset.Asset, kind string) lineage.LineageEdge {
		return lineage.LineageEdge{Source: *from.MRN, Target: *to.MRN, Type: kind}
	}
	tc := readContext(&readAssets{assets: []*asset.Asset{orders}})
	tc.lineageService = edgeLineage{
		readLineage: readLineage{nodes: []lineage.LineageNode{
			{Asset: shop, Depth: -1}, {Asset: refunds, Depth: -1}, {Asset: events, Depth: -1},
			{Asset: customers, Depth: 1}, {Asset: daily, Depth: 1}, {Asset: board, Depth: 2}, {Asset: tile, Depth: 3},
		}},
		edges: []lineage.LineageEdge{
			edge(shop, orders, "CONTAINS"), edge(shop, customers, "CONTAINS"), edge(refunds, orders, "FOREIGN_KEY"), edge(events, orders, "DIRECT"),
			edge(orders, customers, "FOREIGN_KEY"), edge(orders, daily, "VIEW_OF"), edge(daily, board, "FEEDS"), edge(board, tile, "CONTAINS"),
		},
	}

	text, out := must2[GetLineageOutput](t)(tc.getLineage(context.Background(), nil, GetLineageInput{ID: a1}))
	up := part(t, text, "UPSTREAM: these feed orders (1):")
	assert.Contains(t, up, "; order_events feeds orders")
	down := part(t, text, "DOWNSTREAM: orders feeds these (2):")
	assert.Contains(t, down, "; gmv_daily is a view of orders")
	assert.Contains(t, down, "2 hops: Sales (Dashboard)")
	assert.Contains(t, down, "; gmv_daily feeds Sales")
	assert.NotContains(t, down, "customers", "a table orders has a key to is not fed by orders")
	linked := part(t, text, "LINKED WITHOUT DATA FLOW: these neither feed orders nor are fed by it (4):")
	assert.Contains(t, linked, "; shop contains orders")
	assert.Contains(t, linked, "; orders has a foreign key to customers")
	assert.Contains(t, linked, "; refunds has a foreign key to orders")
	assert.Contains(t, linked, "; Sales contains Sales tile")

	flows := map[string]bool{}
	for _, n := range out.Nodes {
		flows[n.Name] = n.Flow
	}
	assert.Equal(t, map[string]bool{"shop": false, "refunds": false, "order_events": true, "customers": false, "gmv_daily": true, "Sales": true, "Sales tile": false}, flows)
}

func TestLineageSaysWhenLinksCarryNoData(t *testing.T) {
	orders := tableAsset(a1, "orders", "Table", "PostgreSQL")
	customers := tableAsset("c", "customers", "Table", "PostgreSQL")
	tc := readContext(&readAssets{assets: []*asset.Asset{orders}})
	tc.lineageService = edgeLineage{
		readLineage: readLineage{nodes: []lineage.LineageNode{{Asset: customers, Depth: 1}}},
		edges:       []lineage.LineageEdge{{Source: *orders.MRN, Target: *customers.MRN, Type: "FOREIGN_KEY"}},
	}
	text, _ := must2[GetLineageOutput](t)(tc.getLineage(context.Background(), nil, GetLineageInput{ID: a1, Direction: "downstream"}))
	assert.Contains(t, text, "DOWNSTREAM: orders is not recorded as feeding anything, so say that this is not known.")
	assert.NotContains(t, text, "UPSTREAM", "a side that was not asked for is not answered")
	assert.Contains(t, text, "; orders has a foreign key to customers")
}

func TestLineageNamesATableOnceForItsPartitions(t *testing.T) {
	payment := tableAsset(a1, "payment", "Table", "PostgreSQL")
	january := tableAsset("44444444-4444-4444-8444-444444444444", "payment_01", "Table", "PostgreSQL")
	february := tableAsset("p2", "payment_02", "Table", "PostgreSQL")
	customer := tableAsset("33333333-3333-4333-8333-333333333333", "customer", "Table", "PostgreSQL")
	inside := []lineage.LineageEdge{
		{Source: *payment.MRN, Target: *january.MRN, Type: "CONTAINS"},
		{Source: *payment.MRN, Target: *february.MRN, Type: "CONTAINS"},
		{Source: *payment.MRN, Target: *customer.MRN, Type: "FOREIGN_KEY"},
	}
	tc := readContext(&readAssets{assets: []*asset.Asset{payment}})
	tc.lineageService = edgeLineage{
		readLineage: readLineage{nodes: []lineage.LineageNode{{Asset: payment, Partitions: 2}, {Asset: january, Depth: 1}, {Asset: february, Depth: 1}, {Asset: customer, Depth: 1}}},
		edges:       inside,
	}
	text, out := must2[GetLineageOutput](t)(tc.getLineage(context.Background(), nil, GetLineageInput{ID: a1}))
	assert.Contains(t, text, "PARTITIONS: payment is one table split into 2: payment_01, payment_02.")
	assert.Contains(t, text, "are fed by it (1):")
	assert.Len(t, out.Nodes, 1)
	assert.Equal(t, []string{*january.MRN, *february.MRN}, out.Partitions)

	tc = readContext(&readAssets{assets: []*asset.Asset{customer}})
	tc.lineageService = edgeLineage{
		readLineage: readLineage{nodes: []lineage.LineageNode{{Asset: customer}, {Asset: payment, Depth: -1, Partitions: 2}}},
		edges:       inside[2:],
	}
	text, out = must2[GetLineageOutput](t)(tc.getLineage(context.Background(), nil, GetLineageInput{ID: customer.ID}))
	assert.Contains(t, text, "[2 partitions]; payment has a foreign key to customer")
	require.Len(t, out.Nodes, 1)
	assert.Equal(t, 2, out.Nodes[0].Partitions)

	one, some := inside[2], inside[2]
	other := inside[2]
	other.Partition, other.LinkedPartitions, other.JobMRN = *february.MRN, 2, "mrn://asset/job/airflow/b"
	one.Partition, one.LinkedPartitions, some.LinkedPartitions = *january.MRN, 1, 1
	first := one
	first.LinkedPartitions = 2
	named := first
	named.LinkedPartitionMRNs = []string{*january.MRN, *february.MRN}
	for _, c := range []struct {
		edges []lineage.LineageEdge
		split int
		want  string
	}{{[]lineage.LineageEdge{one}, 2, "payment has a foreign key to customer (only its partition " + *january.MRN + ")"}, {[]lineage.LineageEdge{first, other}, 6, "payment has a foreign key to customer (a link of 2 of its 6 partitions)"}, {[]lineage.LineageEdge{named, other}, 6, "(a link of 2 of its 6 partitions: payment_01, payment_02)"}, {[]lineage.LineageEdge{some}, 2, "payment has a foreign key to customer (a link of 1 of its 2 partitions)"}} {
		tc.lineageService = edgeLineage{
			readLineage: readLineage{nodes: []lineage.LineageNode{{Asset: customer}, {Asset: payment, Depth: -1, Partitions: c.split}}},
			edges:       c.edges,
		}
		text, _ = must2[GetLineageOutput](t)(tc.getLineage(context.Background(), nil, GetLineageInput{ID: customer.ID}))
		assert.Contains(t, text, c.want)
	}

	tc = readContext(&readAssets{assets: []*asset.Asset{january}})
	tc.lineageService = edgeLineage{
		readLineage: readLineage{nodes: []lineage.LineageNode{{Asset: january}, {Asset: payment, Depth: -1, Partitions: 2}}},
		edges:       inside[:1],
	}
	text, _ = must2[GetLineageOutput](t)(tc.getLineage(context.Background(), nil, GetLineageInput{ID: january.ID}))
	assert.Contains(t, text, "; payment_01 is a partition of payment")
}

// What deploys, exposes or runs another thing moves no data into it, so it is never said to feed it.
func TestLinksThatMoveNoDataAreNotSaidToFeed(t *testing.T) {
	workload := tableAsset(a1, "api", "Deployment", "Kubernetes")
	flux := tableAsset("f", "apps", "Kustomization", "Flux")
	svc := tableAsset("s", "api-svc", "Service", "Kubernetes")
	job := tableAsset("j", "nightly", "CronJob", "Kubernetes")
	tc := readContext(&readAssets{assets: []*asset.Asset{workload}})
	tc.lineageService = edgeLineage{
		readLineage: readLineage{nodes: []lineage.LineageNode{{Asset: flux, Depth: -1}, {Asset: svc, Depth: -1}, {Asset: job, Depth: -1}}},
		edges: []lineage.LineageEdge{
			{Source: *flux.MRN, Target: *workload.MRN, Type: "DEPLOYS"},
			{Source: *svc.MRN, Target: *workload.MRN, Type: "EXPOSES"},
			{Source: *job.MRN, Target: *workload.MRN, Type: "RUNS"},
		},
	}
	text, _ := must2[GetLineageOutput](t)(tc.getLineage(context.Background(), nil, GetLineageInput{ID: a1}))
	linked := part(t, text, "LINKED WITHOUT DATA FLOW: these neither feed api nor are fed by it (3):")
	assert.Contains(t, linked, "; apps deploys api")
	assert.Contains(t, linked, "; api-svc exposes api")
	assert.Contains(t, linked, "; nightly runs api")
	assert.Contains(t, text, "UPSTREAM: nothing is recorded as feeding api, so say that this is not known.")
	assert.NotContains(t, text, " feeds ")
}

// A card names twelve, and those that something deploys come before what holds or names it, however the alphabet has them.
func TestACardNamesWhatIsDeployedFirst(t *testing.T) {
	app := tableAsset(a1, "home-ops", "Kustomization", "Flux")
	resp := &lineage.LineageResponse{}
	link := func(name, relation string, depth int) {
		other := tableAsset(name, name, "Kustomization", "Flux")
		resp.Nodes = append(resp.Nodes, lineage.LineageNode{Asset: other, Depth: depth})
		e := lineage.LineageEdge{Source: *app.MRN, Target: *other.MRN, Type: relation}
		if depth < 0 {
			e.Source, e.Target = e.Target, e.Source
		}
		resp.Edges = append(resp.Edges, e)
	}
	for i := range 20 {
		link(fmt.Sprintf("a-named-%02d", i), "REFERENCES", 1)
		link(fmt.Sprintf("b-holds-%02d", i), "CONTAINS", -1)
	}
	for i := range 9 {
		link(fmt.Sprintf("z-app-%02d", i), "DEPLOYS", 1)
	}
	text := lineageSection(resp, maxLineageInCard, app, "both")
	assert.Equal(t, 9, strings.Count(text, "; home-ops deploys z-app-"), text)
	assert.Contains(t, text, "LINKED WITHOUT DATA FLOW: these neither feed home-ops nor are fed by it (49):\n- 1 hop: z-app-00")
}

// Every relation the plugins send, from which type of source, and whether main took it for a flow of data before links between systems were told. Only what stands in front of a workload or puts it there is told otherwise now.
func TestWhichRelationsMoveData(t *testing.T) {
	const flows, links = true, false
	for _, tc := range []struct {
		relation, provider, from string
		main, now                bool
		sentBy                   string
	}{
		{"DEPLOYS", "Kubernetes", "Kustomization", flows, links, "kubernetes/profile_flux.go: an object's labels and the inventory"},
		{"DEPLOYS", "Kubernetes", "HelmRelease", flows, links, "kubernetes/profile_flux.go: an object's labels"},
		{"DEPLOYS", "Argo CD", "Application", flows, links, "argo/argocd.go: its namespaces and resources"},
		{"EXPOSES", "Kubernetes", "Service", flows, links, "kubernetes/source.go: the workloads behind it, also through eks and gke"},
		{"RUNS", "Databricks", "Job", flows, flows, "databricks/lineage.go: the pipelines its tasks run"},
		{"RUNS", "Kubernetes", "Deployment", flows, links, "nobody yet: the image it runs"},
		{"RUNS", "Kubernetes", "Job", flows, links, "nobody yet: the image it runs"},

		{"CONTAINS", "PostgreSQL", "Database", links, links, "most plugins"},
		{"FOREIGN_KEY", "PostgreSQL", "Table", links, links, "databases"},
		{"REFERENCES", "Elasticsearch", "Alias", links, links, "elasticsearch, opensearch, qdrant, weaviate, outline, mediawiki, neo4j"},

		{"CONSUMES", "Kafka", "Topic", flows, flows, "asyncapi"},
		{"USES", "Kafka", "Topic", flows, flows, "asyncapi"},
		{"CREATES", "DBT", "Model", flows, flows, "dbt, dbtcloud"},
		{"DEPENDS_ON", "PostgreSQL", "Table", flows, flows, "most plugins"},
		{"DLQ", "SQS", "Queue", flows, flows, "sqs, lambda, rabbitmq"},
		{"FEEDS", "Kafka", "Topic", flows, flows, "most plugins"},
		{"PRODUCES", "Databricks", "Pipeline", flows, flows, "most plugins"},
		{"TRIGGERS", "Temporal", "Schedule", flows, flows, "temporal"},
		{"VIEW_OF", "PostgreSQL", "Table", flows, flows, "databases"},
		{"DIRECT", "Airflow", "DAG", flows, flows, "the server"},
		{"", "Airflow", "DAG", flows, flows, "the server"},
		{"AGENT_LOOKUP", "PostgreSQL", "Table", flows, flows, "the server"},
		{"DATA_QUERY", "PostgreSQL", "Table", flows, flows, "the server"},
		{"SOMETHING_NEW", "Kubernetes", "Deployment", flows, flows, "anybody"},
	} {
		source := mrn.Asset(tc.from, tc.provider, "x").String()
		assert.Equal(t, tc.now, movesData(lineage.LineageEdge{Source: source, Target: "mrn://asset/thing/test/y", Type: tc.relation}), "%s from %s %s", tc.relation, tc.provider, tc.from)
	}
	assert.True(t, movesData(lineage.LineageEdge{Source: "not an mrn", Type: "RUNS"}))
}

// A job that runs a pipeline feeds what the pipeline makes, however it is asked.
func TestAJobFeedsWhatItsPipelineProduces(t *testing.T) {
	weekly := tableAsset(a1, "weekly", "Job", "Databricks")
	ingest := tableAsset("p", "ingest", "Pipeline", "Databricks")
	sales := tableAsset("s", "lake.raw.sales", "Table", "Databricks")
	tc := readContext(&readAssets{assets: []*asset.Asset{weekly}})
	tc.lineageService = edgeLineage{
		readLineage: readLineage{nodes: []lineage.LineageNode{{Asset: ingest, Depth: 1}, {Asset: sales, Depth: 2}}},
		edges: []lineage.LineageEdge{
			{Source: *weekly.MRN, Target: *ingest.MRN, Type: "RUNS"},
			{Source: *ingest.MRN, Target: *sales.MRN, Type: "PRODUCES"},
		},
	}
	text, _ := must2[GetLineageOutput](t)(tc.getLineage(context.Background(), nil, GetLineageInput{ID: a1}))
	down := part(t, text, "DOWNSTREAM: weekly feeds these (2):")
	assert.Contains(t, down, "; weekly runs ingest")
	assert.Contains(t, down, "; ingest produces lake.raw.sales")
	assert.NotContains(t, text, "not recorded as feeding")
}
