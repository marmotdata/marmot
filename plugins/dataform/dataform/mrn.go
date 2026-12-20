package dataform

import (
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

const (
	provider         = "Dataform"
	bigQueryProvider = "BigQuery"
	lineageProvider  = "Data Lineage"

	repositoryType      = "Repository"
	workflowType        = "Workflow"
	assertionType       = "Assertion"
	processType         = "Process"
	bigQueryTableType   = "Table"
	bigQueryViewType    = "View"
	bigQueryFQNPrefix   = "bigquery:"
	relationTypeView    = "VIEW"
	relationTypeTable   = "TABLE"
	relationTypeIncr    = "INCREMENTAL_TABLE"
	relationTypeMatView = "MATERIALIZED_VIEW"
)

// bigQueryTableMRN is the MRN the bigquery plugin gives a table or view: AssetMRN(type, "BigQuery", project, dataset, table) in that pipeline's zone. Building it the same way here is what makes a table Dataform builds and the table BigQuery reports one asset.
func bigQueryTableMRN(assetType, zone, project, dataset, table string) string {
	return mrn.Asset(assetType, bigQueryProvider, project, dataset, table).WithZone(zone).String()
}

// bigQueryAssetType is the type the bigquery plugin reports for what a Dataform relation creates. BigQuery reports a view as View, and everything else Dataform builds, materialized views included, as Table, since a materialized view has no view query.
func bigQueryAssetType(relationType string) string {
	if relationType == relationTypeView {
		return bigQueryViewType
	}
	return bigQueryTableType
}

// parseBigQueryFQN splits a Data Lineage fully qualified name, bigquery:<project>.<dataset>.<table>, into its parts. The project is everything before the last two dots, since a domain-scoped project ID holds a dot and dataset and table IDs cannot.
func parseBigQueryFQN(fqn string) (project, dataset, table string, ok bool) {
	rest, found := strings.CutPrefix(fqn, bigQueryFQNPrefix)
	if !found {
		return "", "", "", false
	}
	last := strings.LastIndex(rest, ".")
	if last <= 0 {
		return "", "", "", false
	}
	mid := strings.LastIndex(rest[:last], ".")
	if mid <= 0 {
		return "", "", "", false
	}
	project, dataset, table = rest[:mid], rest[mid+1:last], rest[last+1:]
	if project == "" || dataset == "" || table == "" || strings.ContainsAny(table, "$@") {
		return "", "", "", false
	}
	return project, dataset, table, true
}

// bigQueryFQN is the Data Lineage name of a BigQuery table.
func bigQueryFQN(t target) string {
	return bigQueryFQNPrefix + t.Database + "." + t.Schema + "." + t.Name
}
