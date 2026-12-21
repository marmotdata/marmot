package grafana

import (
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/marmotdata/plugin-sdk/mrn/projection"
)

// readTables returns the MRNs of the tables one query reads, named the way the native Marmot plugin for its data source names them: the tables its SQL reads after FROM and JOIN, the table a query builder names when there is no SQL, or the index an Elasticsearch or OpenSearch data source is set to. A query that names no table, such as PromQL or LogQL, yields nothing, and the caller links its data source instead. Only table names are kept: the query text, which may hold literals, is never recorded.
func readTables(datasourceType string, ds *datasource, t target, sql string) []string {
	src := tableSource{}
	if ds != nil {
		src = tableSource{database: ds.databaseName(), schema: ds.defaultSchema(), host: ds.URL}
	}
	if _, ok := datasourceMap[datasourceType]; ok {
		if sql != "" {
			return tableMRNs(datasourceType, src, extractTables(sql))
		}
		return tableMRNs(datasourceType, src, builderTable(t))
	}
	if ds != nil {
		if m := indexMRN(datasourceType, ds); m != "" {
			return []string{m}
		}
	}
	return nil
}

// builderTable is the table a query builder names in its target, when it names one plainly. A template variable in any part names no table.
func builderTable(t target) []tableRef {
	table := strings.TrimSpace(string(t.Table))
	if table == "" {
		return nil
	}
	ref := tableRef{Database: strings.TrimSpace(string(t.Project)), Schema: strings.TrimSpace(string(t.Dataset)), Table: table}
	for _, part := range []string{ref.Database, ref.Schema, ref.Table} {
		if strings.ContainsAny(part, "$[]{}") {
			return nil
		}
	}
	return []tableRef{ref}
}

// indexSources maps the Grafana search data source types to the technology projection.Lookup knows them by.
var indexSources = map[string]string{
	"elasticsearch":                 "elasticsearch",
	"grafana-opensearch-datasource": "opensearch",
}

// indexMRN is the index an Elasticsearch or OpenSearch data source reads, named the way that plugin names it. A pattern, a date template or a list of indices names no single index, so it yields nothing.
func indexMRN(datasourceType string, ds *datasource) string {
	technology, ok := indexSources[datasourceType]
	if !ok {
		return ""
	}
	index := strings.TrimSpace(ds.JSONData.Index)
	if index == "" {
		index = strings.TrimSpace(ds.Database)
	}
	if index == "" || strings.ContainsAny(index, "*?,[]{}$ ") {
		return ""
	}
	p, _ := projection.Lookup(technology)
	return mrn.Asset(p.IndexType, p.Provider, p.TablePath("", "", index)...).WithHost(hostFromURL(ds.URL, "9200")).String()
}
