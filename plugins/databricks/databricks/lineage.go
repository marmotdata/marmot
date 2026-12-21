package databricks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/marmotdata/plugin-sdk/mrn/projection"
)

// pipelineIDProperty is the table property Databricks sets on every streaming table and materialized view a pipeline publishes.
const pipelineIDProperty = "pipelines.pipelineId"

// tableReference matches the object named right after FROM or JOIN: up to three dot-separated parts, each optionally in backticks or double quotes.
var tableReference = regexp.MustCompile("(?i)\\b(?:from|join)\\s+((?:[`\"]?[\\w-]+[`\"]?)(?:\\.[`\"]?[\\w-]+[`\"]?){0,2})")

// buildReferenceLineage adds the edges the tables themselves describe: a view to the tables it reads and a table to the tables its foreign keys reference, as the Unity Catalog plugin does.
func (d *discovery) buildReferenceLineage() {
	for _, table := range d.tables {
		name := fullName(table.CatalogName, table.SchemaName, table.Name)
		ownMRN := d.tableMRNs[strings.ToLower(name)]

		if tableAssetType(table.TableType) == "View" {
			for _, ref := range viewReferences(table) {
				resolved := resolveReference(ref, table.CatalogName, table.SchemaName)
				if baseMRN, ok := d.tableMRNs[strings.ToLower(resolved)]; ok {
					d.addEdge(baseMRN, ownMRN, "VIEW_OF")
				}
			}
		}
		for _, tc := range table.TableConstraints {
			if tc.ForeignKey == nil || tc.ForeignKey.ParentTable == "" {
				continue
			}
			resolved := resolveReference(tc.ForeignKey.ParentTable, table.CatalogName, table.SchemaName)
			if parentMRN, ok := d.tableMRNs[strings.ToLower(resolved)]; ok {
				d.addEdge(ownMRN, parentMRN, "FOREIGN_KEY")
			}
		}
	}
}

// buildWorkspaceLineage adds the edges the workspace's own objects describe: a job to each pipeline its tasks run, and a pipeline to each table it publishes.
func (d *discovery) buildWorkspaceLineage() {
	jobIDs := make([]int64, 0, len(d.jobPipelines))
	for id := range d.jobPipelines {
		jobIDs = append(jobIDs, id)
	}
	sort.Slice(jobIDs, func(i, j int) bool { return jobIDs[i] < jobIDs[j] })
	for _, id := range jobIDs {
		for _, pipelineID := range d.jobPipelines[id] {
			if target, ok := d.pipelineMRNs[pipelineID]; ok {
				d.addEdge(d.jobMRNs[id], target, "RUNS")
			}
		}
	}
	for _, table := range d.tables {
		pipelineID := table.Properties[pipelineIDProperty]
		if source, ok := d.pipelineMRNs[pipelineID]; ok && pipelineID != "" {
			d.addEdge(source, d.tableMRNs[strings.ToLower(fullName(table.CatalogName, table.SchemaName, table.Name))], "PRODUCES")
		}
	}
}

// viewReferences lists the tables a view reads: the dependencies Unity Catalog recorded, plus every FROM and JOIN target in its SQL.
func viewReferences(table tableInfo) []string {
	var refs []string
	if table.ViewDependencies != nil {
		for _, dep := range table.ViewDependencies.Dependencies {
			if dep.Table != nil && dep.Table.TableFullName != "" {
				refs = append(refs, dep.Table.TableFullName)
			}
		}
	}
	for _, match := range tableReference.FindAllStringSubmatch(table.ViewDefinition, -1) {
		refs = append(refs, strings.NewReplacer("`", "", `"`, "").Replace(match[1]))
	}
	return refs
}

// resolveReference expands a one- or two-part name to three parts with the catalog and schema of the object that mentions it.
func resolveReference(ref, catalog, schema string) string {
	parts := strings.Split(ref, ".")
	switch len(parts) {
	case 1:
		return fullName(catalog, schema, parts[0])
	case 2:
		return fullName(catalog, parts[0], parts[1])
	default:
		return ref
	}
}

// addStorageEdge links an object to the bucket or container holding it, named as the S3, GCS and Azure Blob plugins name it.
func (d *discovery) addStorageEdge(storageLocation, targetMRN string) {
	if storageMRN := storageContainerMRN(storageLocation); storageMRN != "" {
		d.addEdge(storageMRN, targetMRN, "FEEDS")
	}
}

// storageContainerMRN returns the MRN of the bucket or container a storage location lives in, or "" for a location outside cloud object storage. The provider and asset type come from the SDK's projection table, which follows the S3, GCS and Azure Blob plugins.
func storageContainerMRN(storageLocation string) string {
	u, err := url.Parse(storageLocation)
	if err != nil || u.Host == "" {
		return ""
	}
	var technology, container string
	switch strings.ToLower(u.Scheme) {
	case "s3", "s3a", "s3n":
		technology, container = "S3", u.Host
	case "gs":
		technology, container = "GCS", u.Host
	case "abfss", "abfs", "wasbs", "wasb":
		if u.User == nil {
			return ""
		}
		technology, container = "ADLS", u.User.Username()
	default:
		return ""
	}
	p, _ := projection.Lookup(technology)
	return mrn.Asset(p.ContainerType, p.Provider, container).String()
}

// The lineage-tracking API's answers. Each upstream or downstream entry names a table, the workloads that moved data across that edge, or both: an entry with workloads and no table is a workload that read the table without writing one.

type tableLineageResponse struct {
	Upstreams   []lineageEntry `json:"upstreams"`
	Downstreams []lineageEntry `json:"downstreams"`
}

type lineageEntry struct {
	TableInfo      *lineageTable     `json:"tableInfo"`
	JobInfos       []jobInfo         `json:"jobInfos"`
	NotebookInfos  []json.RawMessage `json:"notebookInfos"`
	QueryInfos     []json.RawMessage `json:"queryInfos"`
	DashboardInfos []dashboardInfo   `json:"dashboardInfos"`
}

type lineageTable struct {
	Name        string `json:"name"`
	CatalogName string `json:"catalog_name"`
	SchemaName  string `json:"schema_name"`
	TableType   string `json:"table_type"`
}

type jobInfo struct {
	JobID flexibleID `json:"job_id"`
}

type dashboardInfo struct {
	DashboardID flexibleID `json:"dashboard_id"`
}

// flexibleID reads an id the API may send as a number or a string.
type flexibleID string

func (f *flexibleID) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*f = flexibleID(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	*f = flexibleID(n.String())
	return nil
}

type columnLineageResponse struct {
	UpstreamCols []lineageColumn `json:"upstream_cols"`
}

type lineageColumn struct {
	Name        string `json:"name"`
	CatalogName string `json:"catalog_name"`
	SchemaName  string `json:"schema_name"`
	TableName   string `json:"table_name"`
	TableType   string `json:"table_type"`
}

// tableLineage asks the lineage-tracking API for one table's lineage. The API is a GET that takes its parameters as a JSON body, as Databricks documents it.
func (c *client) tableLineage(ctx context.Context, table string) (*tableLineageResponse, error) {
	var out tableLineageResponse
	body := map[string]any{"table_name": table, "include_entity_lineage": true}
	if err := c.do(ctx, http.MethodGet, "/api/2.0/lineage-tracking/table-lineage", nil, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) columnLineage(ctx context.Context, table, column string) (*columnLineageResponse, error) {
	var out columnLineageResponse
	body := map[string]any{"table_name": table, "column_name": column}
	if err := c.do(ctx, http.MethodGet, "/api/2.0/lineage-tracking/column-lineage", nil, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// lineageTableMRN names a table the lineage API mentions. A table this run discovered keeps the MRN it was given; any other is named as the Unity Catalog plugin would name it, so the edge lands if another pipeline catalogues it.
func (d *discovery) lineageTableMRN(catalog, schema, name, tableType string) string {
	if m, ok := d.tableMRNs[strings.ToLower(fullName(catalog, schema, name))]; ok {
		return m
	}
	return d.ucMRN(tableAssetType(tableType), catalog, schema, name)
}

// addTableEdge records data flowing from one table to another, unless the pair already has a VIEW_OF edge, which says the same thing more precisely.
func (d *discovery) addTableEdge(source, target string) int {
	if i := d.edgeIndex(source, target, "VIEW_OF"); i >= 0 {
		return i
	}
	return d.addEdge(source, target, "FEEDS")
}

// apiLineage reads each discovered table's lineage from the lineage-tracking API. A failed read fails the run, since lineage left out would be withdrawn.
func (d *discovery) apiLineage(ctx context.Context) error {
	for _, table := range d.tables {
		name := fullName(table.CatalogName, table.SchemaName, table.Name)
		self := d.tableMRNs[strings.ToLower(name)]
		lineage, err := d.client.tableLineage(ctx, name)
		if err != nil {
			return fmt.Errorf("reading lineage of %s: %w", name, err)
		}
		for _, up := range lineage.Upstreams {
			var upstream string
			if up.TableInfo != nil && up.TableInfo.Name != "" {
				upstream = d.lineageTableMRN(up.TableInfo.CatalogName, up.TableInfo.SchemaName, up.TableInfo.Name, up.TableInfo.TableType)
				d.addTableEdge(upstream, self)
			}
			for _, j := range d.knownJobs(up.JobInfos) {
				if upstream != "" {
					d.addEdge(upstream, j, "FEEDS")
				}
				d.addEdge(j, self, "PRODUCES")
			}
		}
		for _, down := range lineage.Downstreams {
			var downstream string
			if down.TableInfo != nil && down.TableInfo.Name != "" {
				downstream = d.lineageTableMRN(down.TableInfo.CatalogName, down.TableInfo.SchemaName, down.TableInfo.Name, down.TableInfo.TableType)
				d.addTableEdge(self, downstream)
			}
			for _, j := range d.knownJobs(down.JobInfos) {
				d.addEdge(self, j, "FEEDS")
				if downstream != "" {
					d.addEdge(j, downstream, "PRODUCES")
				}
			}
			for _, info := range down.DashboardInfos {
				if m, ok := d.dashboardMRNs[string(info.DashboardID)]; ok {
					d.addEdge(self, m, "FEEDS")
				}
			}
		}
		if d.config.IncludeColumnLineage {
			if err := d.apiColumnLineage(ctx, table, self); err != nil {
				return err
			}
		}
	}
	return nil
}

// knownJobs returns the MRNs of the jobs this run discovered, skipping those in other workspaces or not visible to the principal.
func (d *discovery) knownJobs(infos []jobInfo) []string {
	var out []string
	for _, info := range infos {
		id, err := strconv.ParseInt(string(info.JobID), 10, 64)
		if err != nil {
			continue
		}
		if m, ok := d.jobMRNs[id]; ok {
			out = append(out, m)
		}
	}
	return out
}

// apiColumnLineage asks for the upstream columns of each of a table's columns and records them on the edge from each upstream table.
func (d *discovery) apiColumnLineage(ctx context.Context, table tableInfo, self string) error {
	name := fullName(table.CatalogName, table.SchemaName, table.Name)
	columns := buildColumns(table.Columns, nil)
	for _, col := range columns {
		lineage, err := d.client.columnLineage(ctx, name, col.Name)
		if err != nil {
			return fmt.Errorf("reading lineage of column %s.%s: %w", name, col.Name, err)
		}
		bySource := map[string][]string{}
		var sources []string
		for _, up := range lineage.UpstreamCols {
			source := d.lineageTableMRN(up.CatalogName, up.SchemaName, up.TableName, up.TableType)
			if _, seen := bySource[source]; !seen {
				sources = append(sources, source)
			}
			bySource[source] = append(bySource[source], up.Name)
		}
		for _, source := range sources {
			d.addColumnEdge(source, self, bySource[source], col.Name)
		}
	}
	return nil
}

// addColumnEdge records that toColumn of target is derived from fromColumns of source, on the edge between the two tables.
func (d *discovery) addColumnEdge(source, target string, fromColumns []string, toColumn string) {
	i := d.addTableEdge(source, target)
	if i < 0 {
		return
	}
	edge := &d.lineage[i]
	for k := range edge.ColumnLineage {
		if edge.ColumnLineage[k].ToColumn == toColumn {
			for _, c := range fromColumns {
				if !containsString(edge.ColumnLineage[k].FromColumns, c) {
					edge.ColumnLineage[k].FromColumns = append(edge.ColumnLineage[k].FromColumns, c)
				}
			}
			return
		}
	}
	edge.ColumnLineage = append(edge.ColumnLineage, columnEdge(fromColumns, toColumn))
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// systemTableLineage reads table lineage, and column lineage when asked, from the lineage system tables in one query each, over lineage_days of history.
func (d *discovery) systemTableLineage(ctx context.Context) error {
	if len(d.tables) == 0 {
		return nil
	}
	runner := &statementRunner{client: d.client, warehouseID: d.config.WarehouseID}

	tableSQL := fmt.Sprintf(`SELECT DISTINCT source_table_full_name, target_table_full_name, source_type, target_type,
  CAST(entity_metadata.job_info.job_id AS STRING) AS job_id,
  entity_metadata.dlt_pipeline_info.dlt_pipeline_id AS pipeline_id,
  entity_metadata.dashboard_id AS dashboard_id
FROM system.access.table_lineage
WHERE event_date >= date_sub(current_date(), %d)`, d.config.LineageDays)
	rows, err := runner.all(ctx, tableSQL)
	if err != nil {
		return fmt.Errorf("reading system.access.table_lineage: %w", err)
	}
	sortRows(rows)
	for _, row := range rows {
		if len(row) < 7 {
			return fmt.Errorf("system.access.table_lineage returned %d columns, not 7", len(row))
		}
		source, target := d.systemTableMRN(row[0], row[2]), d.systemTableMRN(row[1], row[3])
		known := func(m string) bool { return m != "" && d.isOwnTable(m) }
		if !known(source) && !known(target) {
			continue
		}
		if source != "" && target != "" {
			d.addTableEdge(source, target)
		}
		var workload string
		if id, err := strconv.ParseInt(row[4], 10, 64); err == nil {
			workload = d.jobMRNs[id]
		}
		if workload == "" {
			workload = d.pipelineMRNs[row[5]]
		}
		if workload != "" {
			if source != "" {
				d.addEdge(source, workload, "FEEDS")
			}
			if target != "" {
				d.addEdge(workload, target, "PRODUCES")
			}
		}
		if m, ok := d.dashboardMRNs[row[6]]; ok && source != "" && target == "" {
			d.addEdge(source, m, "FEEDS")
		}
	}

	if !d.config.IncludeColumnLineage {
		return nil
	}
	columnSQL := fmt.Sprintf(`SELECT DISTINCT source_table_full_name, source_column_name, source_type, target_table_full_name, target_column_name, target_type
FROM system.access.column_lineage
WHERE event_date >= date_sub(current_date(), %d)
  AND source_table_full_name IS NOT NULL AND target_table_full_name IS NOT NULL`, d.config.LineageDays)
	rows, err = runner.all(ctx, columnSQL)
	if err != nil {
		return fmt.Errorf("reading system.access.column_lineage: %w", err)
	}
	sortRows(rows)
	for _, row := range rows {
		if len(row) < 6 {
			return fmt.Errorf("system.access.column_lineage returned %d columns, not 6", len(row))
		}
		source, target := d.systemTableMRN(row[0], row[2]), d.systemTableMRN(row[3], row[5])
		if source == "" || target == "" || (!d.isOwnTable(source) && !d.isOwnTable(target)) {
			continue
		}
		d.addColumnEdge(source, target, []string{row[1]}, row[4])
	}
	return nil
}

// systemTableMRN names a table the system tables mention by its full name and type, or "" when the row has none (a path or a workload that only reads).
func (d *discovery) systemTableMRN(full, tableType string) string {
	parts := strings.Split(full, ".")
	if len(parts) != 3 {
		return ""
	}
	return d.lineageTableMRN(parts[0], parts[1], parts[2], tableType)
}

func (d *discovery) isOwnTable(m string) bool {
	if d.ownTables == nil {
		d.ownTables = make(map[string]bool, len(d.tableMRNs))
		for _, own := range d.tableMRNs {
			d.ownTables[own] = true
		}
	}
	return d.ownTables[m]
}

func columnEdge(fromColumns []string, toColumn string) pluginsdk.ColumnEdge {
	return pluginsdk.ColumnEdge{FromColumns: append([]string(nil), fromColumns...), ToColumn: toColumn}
}

// sortRows orders rows so edges and their column lineage come out the same on every run.
func sortRows(rows [][]string) {
	sort.SliceStable(rows, func(i, j int) bool {
		return strings.Join(rows[i], "\x00") < strings.Join(rows[j], "\x00")
	})
}
