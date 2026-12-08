//go:build e2e

// Package openlineagespark runs a PySpark job with openlineage-spark against the target Marmot and checks the files it read and wrote and their column lineage. It is periodic, not gate: the Spark image is about 1.3 GB.
package openlineagespark

import (
	"net/http"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/test/e2e/suites/internal/lineage"
)

var (
	edge    = lineage.Edge
	colEdge = lineage.ColEdge
	same    = lineage.Same
)

// TestSpark runs a PySpark job with openlineage-spark and checks the files it read and wrote and their column lineage.
func TestSpark(t *testing.T) {
	e := lineage.Load(t)
	// A namespace of this run's own makes every job MRN new, so lineage left by an earlier run on a reused stack cannot stand in for events that never arrived.
	ns := lineage.Namespace("spark-shop")
	e.Run(t, "./spark/run.sh", "OPENLINEAGE_NAMESPACE="+ns)
	job := func(name string) string { return "mrn://asset/job/spark/" + ns + ".shop_orders." + name }
	raw, customers := "mrn://asset/dataset/file/-data-raw-orders", "mrn://asset/file/file/-data-input-customers.csv"
	customerOrders, revenue, negative := "mrn://asset/dataset/file/-data-marts-customer_orders", "mrn://asset/dataset/file/-data-warehouse-shop.db-revenue_by_country", "mrn://asset/dataset/file/-data-marts-negative_orders"
	writeRaw, join, ctas, ctasPlan, writeNegative := job("execute_insert_into_hadoop_fs_relation_command.raw_orders"), job("adaptive_spark_plan.marts_customer_orders"), job("execute_create_data_source_table_as_select_command.shop_revenue_by_country"), job("adaptive_spark_plan.shop_db_revenue_by_country"), job("execute_insert_into_hadoop_fs_relation_command.marts_negative_orders")

	_, all := e.OpenLineageGraph(t, ns, []string{writeRaw, join, ctas, ctasPlan, writeNegative})
	// Spark's schema-inference job reads the datasets and never finishes, so whether its events reach Marmot depends on the listener flushing before the application exits; its edges are left out rather than asserted either way.
	inference := job("map_partitions_parallel_collection")
	var edges []string
	for _, ed := range all {
		if !strings.Contains(ed, inference) {
			edges = append(edges, ed)
		}
	}
	lineage.RequireEdges(t, []string{
		edge(writeRaw, "PRODUCES", raw),
		edge(raw, "CONSUMES", join), edge(customers, "CONSUMES", join), edge(join, "PRODUCES", customerOrders),
		colEdge(customers, customerOrders, join, same("country", "customer_id", "customer_name")...),
		colEdge(raw, customerOrders, join, "amount => lifetime_value", "order_id => order_count"),
		edge(customerOrders, "CONSUMES", ctas), edge(ctas, "PRODUCES", revenue), edge(customerOrders, "CONSUMES", ctasPlan), edge(ctasPlan, "PRODUCES", revenue),
		colEdge(customerOrders, revenue, ctas, "country => country", "lifetime_value => revenue", "order_count => orders"),
		edge(raw, "CONSUMES", writeNegative), edge(writeNegative, "PRODUCES", negative),
		colEdge(raw, negative, writeNegative, "amount => amount", "amount => check", "customer_id => customer_id", "order_id => order_id", "ordered_at => ordered_at", "status => status"),
	}, edges)

	ref, ok := e.Resolve(t, writeNegative)
	if !ok {
		t.Fatalf("%s does not resolve", writeNegative)
	}
	var page struct {
		RunHistory []struct {
			Status string `json:"status"`
		} `json:"run_history"`
	}
	if code := e.Get(t, "/api/v1/assets/run-history/"+ref.ID, &page); code != http.StatusOK {
		t.Fatalf("run history: status %d, want %d", code, http.StatusOK)
	}
	history := page.RunHistory
	if len(history) == 0 {
		t.Fatalf("%s has no run history", writeNegative)
	}
	if history[0].Status != "FAIL" {
		t.Fatalf("a run Spark reports as FAIL and then COMPLETE stays failed: latest status %q, want FAIL", history[0].Status)
	}
}
