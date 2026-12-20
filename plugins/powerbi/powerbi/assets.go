package powerbi

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// webBase is the Power BI service's web address, which asset links point at.
const webBase = "https://app.powerbi.com"

// queryLanguage labels a table's Power Query expression.
const queryLanguage = "Power Query M"

// Every Power BI and Fabric item has an ID that is unique across the tenant and survives a rename, so an asset's MRN is its ID: one level for workspaces and items, and the semantic model's ID then the table's name for a table. The name shown is the item's own.

// autoDateTables are the prefixes of the date tables Power BI adds by itself for every date column when auto date/time is on. They are hidden, internal and churn as columns come and go, so they are not catalogued.
var autoDateTables = []string{"LocalDateTable_", "DateTableTemplate_"}

type builder struct {
	config  *Config
	result  *pluginsdk.DiscoveryResult
	seen    map[string]bool
	sources map[string]datasourceInstance
	now     time.Time
}

func (b *builder) mrn(assetType string, path ...string) string {
	return b.config.AssetMRN(assetType, provider, path...)
}

func (b *builder) link(source, target, edgeType string) {
	if source == "" || target == "" || source == target {
		return
	}
	key := source + "|" + target + "|" + edgeType
	if b.seen[key] {
		return
	}
	b.seen[key] = true
	b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

// add appends an asset and returns its index in the result.
func (b *builder) add(assetType, name, mrnValue, description, url string, metadata map[string]any) int {
	a := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrnValue,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(b.config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: b.now,
			Properties: metadata,
			Priority:   1,
		}},
	}
	if description != "" {
		d := description
		a.Description = &d
	}
	if url != "" {
		a.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: provider, Icon: "powerbi", URL: url}}
	}
	b.result.Assets = append(b.result.Assets, a)
	return len(b.result.Assets) - 1
}

// putIf stores a value unless it is empty.
func putIf(metadata map[string]any, key string, value any) {
	switch v := value.(type) {
	case string:
		if v == "" {
			return
		}
	case []string:
		if len(v) == 0 {
			return
		}
	}
	metadata[key] = value
}

func putEndorsement(metadata map[string]any, e *endorsement, label *sensitivityLabel) {
	if e != nil {
		putIf(metadata, "endorsement", e.Endorsement)
		putIf(metadata, "certified_by", e.CertifiedBy)
	}
	if label != nil {
		putIf(metadata, "sensitivity_label_id", label.LabelID)
	}
}

// datasourceTypes returns the sorted types of the datasource instances usages name.
func (b *builder) datasourceTypes(usages []datasourceUsage) []string {
	var out []string
	for _, u := range usages {
		if ds, ok := b.sources[lower(u.DatasourceInstanceID)]; ok && ds.DatasourceType != "" && !slices.Contains(out, ds.DatasourceType) {
			out = append(out, ds.DatasourceType)
		}
	}
	slices.Sort(out)
	return out
}

// linkDatasources adds a FEEDS edge from each database a datasource usage names to target.
func (b *builder) linkDatasources(usages []datasourceUsage, target string) {
	for _, u := range usages {
		ds, ok := b.sources[lower(u.DatasourceInstanceID)]
		if !ok {
			continue
		}
		if source, ok := databaseMRN(ds.DatasourceType, ds.ConnectionDetails); ok {
			b.link(source, target, "FEEDS")
		}
	}
}

func sortedByID[T any](items []T, id func(T) string) []T {
	out := slices.Clone(items)
	slices.SortStableFunc(out, func(a, b T) int { return strings.Compare(lower(id(a)), lower(id(b))) })
	return out
}

// build turns scan results into assets and lineage.
func build(config *Config, scan *scanResult) (*pluginsdk.DiscoveryResult, error) {
	b := &builder{
		config:  config,
		result:  &pluginsdk.DiscoveryResult{},
		seen:    map[string]bool{},
		sources: map[string]datasourceInstance{},
		now:     time.Now(),
	}
	for _, ds := range scan.DatasourceInstances {
		b.sources[lower(ds.DatasourceID)] = ds
	}
	for _, w := range sortedByID(scan.Workspaces, func(w workspace) string { return w.ID }) {
		if strings.EqualFold(w.State, "Deleted") {
			continue
		}
		if err := b.workspace(w); err != nil {
			return nil, err
		}
	}
	return b.result, nil
}

func (b *builder) workspace(w workspace) error {
	wsMRN := b.mrn(workspaceType, w.ID)
	wsURL := webBase + "/groups/" + lower(w.ID)
	meta := map[string]any{"workspace_id": w.ID, "is_on_dedicated_capacity": w.IsOnDedicatedCapacity, "url": wsURL}
	putIf(meta, "type", w.Type)
	putIf(meta, "state", w.State)
	putIf(meta, "capacity_id", w.CapacityID)
	b.add(workspaceType, w.Name, wsMRN, w.Description, wsURL, meta)

	for _, d := range sortedByID(w.Datasets, func(d dataset) string { return d.ID }) {
		if err := b.dataset(w, wsMRN, d); err != nil {
			return err
		}
	}
	for _, r := range sortedByID(w.Reports, func(r report) string { return r.ID }) {
		b.report(w, wsMRN, r)
	}
	for _, d := range sortedByID(w.Dashboards, func(d dashboard) string { return d.ID }) {
		b.dashboard(w, wsMRN, d)
	}
	for _, f := range sortedByID(w.Dataflows, func(f dataflow) string { return f.ObjectID }) {
		b.dataflow(w, wsMRN, f)
	}
	for _, d := range sortedByID(w.Datamarts, func(d datamart) string { return d.ID }) {
		b.datamart(w, wsMRN, d)
	}
	keys := make([]string, 0, len(w.Items))
	for k := range w.Items {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, key := range keys {
		assetType := itemType(key)
		for _, item := range sortedByID(w.Items[key], func(i fabricItem) string { return i.ID }) {
			meta := map[string]any{"item_id": item.ID, "item_type": key, "workspace_id": w.ID, "workspace": w.Name}
			putIf(meta, "state", item.State)
			m := b.mrn(assetType, item.ID)
			b.add(assetType, item.Name, m, item.Description, "", meta)
			b.link(wsMRN, m, "CONTAINS")
		}
	}
	return nil
}

func (b *builder) dataset(w workspace, wsMRN string, d dataset) error {
	if b.config.IncludeTables && d.SchemaRetrievalError != "" {
		// Sending the model without its tables would withdraw the ones the catalog holds.
		return fmt.Errorf("semantic model %s (%s) in workspace %s: Power BI could not read its schema: %s", d.Name, d.ID, w.Name, d.SchemaRetrievalError)
	}
	m := b.mrn(semanticModelType, d.ID)
	url := webBase + "/groups/" + lower(w.ID) + "/datasets/" + lower(d.ID) + "/details"
	var tables []table
	for _, t := range d.Tables {
		if !slices.ContainsFunc(autoDateTables, func(p string) bool { return strings.HasPrefix(t.Name, p) }) {
			tables = append(tables, t)
		}
	}
	meta := map[string]any{"dataset_id": d.ID, "workspace_id": w.ID, "workspace": w.Name, "table_count": len(tables), "url": url}
	putIf(meta, "configured_by", d.ConfiguredBy)
	putIf(meta, "created_at", d.CreatedDate)
	putIf(meta, "target_storage_mode", d.TargetStorageMode)
	putIf(meta, "content_provider_type", d.ContentProviderType)
	putEndorsement(meta, d.Endorsement, d.SensitivityLabel)
	putIf(meta, "datasource_types", b.datasourceTypes(d.DatasourceUsages))
	b.add(semanticModelType, d.Name, m, d.Description, url, meta)
	b.link(wsMRN, m, "CONTAINS")

	for _, up := range d.UpstreamDataflows {
		b.link(b.mrn(dataflowType, up.TargetDataflowID), m, "FEEDS")
	}
	for _, up := range d.UpstreamDatasets {
		b.link(b.mrn(semanticModelType, up.TargetDatasetID), m, "FEEDS")
	}
	for _, up := range d.UpstreamDatamarts {
		b.link(b.mrn(datamartType, up.TargetDatamartID), m, "FEEDS")
	}

	shared := map[string]string{}
	for _, e := range d.Expressions {
		shared[e.Name] = e.Expression
	}
	for _, t := range tables {
		target := m
		if b.config.IncludeTables {
			var err error
			if target, err = b.table(w, d, m, t); err != nil {
				return err
			}
		}
		for _, src := range t.Source {
			if ref, ok := resolveTable(src.Expression, shared); ok {
				if up, ok := tableMRN(ref); ok {
					b.link(up, target, "FEEDS")
				}
			}
		}
	}
	return nil
}

// tableColumn is one column of a semantic model table. Power BI does not say whether a column may be empty, so there is no is_nullable.
type tableColumn struct {
	Name         string `json:"column_name"`
	DataType     string `json:"data_type"`
	IsHidden     bool   `json:"is_hidden,omitempty"`
	DataCategory string `json:"data_category,omitempty"`
	FormatString string `json:"format_string,omitempty"`
	SummarizeBy  string `json:"summarize_by,omitempty"`
}

// tableMeasure is one measure of a semantic model table, kept under the schema's measures key.
type tableMeasure struct {
	Name         string `json:"name"`
	Expression   string `json:"expression"`
	Description  string `json:"description,omitempty"`
	FormatString string `json:"format_string,omitempty"`
	IsHidden     bool   `json:"is_hidden,omitempty"`
}

func (b *builder) table(w workspace, d dataset, modelMRN string, t table) (string, error) {
	m := b.mrn(tableType, d.ID, t.Name)
	meta := map[string]any{
		"dataset_id": d.ID, "dataset": d.Name, "workspace_id": w.ID, "workspace": w.Name,
		"is_hidden": t.IsHidden, "column_count": len(t.Columns), "measure_count": len(t.Measures),
	}
	a := &b.result.Assets[b.add(tableType, t.Name, m, t.Description, "", meta)]
	parent := modelMRN
	a.ParentMRN = &parent
	if len(t.Columns) > 0 {
		cols := make([]tableColumn, 0, len(t.Columns))
		for _, c := range t.Columns {
			cols = append(cols, tableColumn{Name: c.Name, DataType: c.DataType, IsHidden: c.IsHidden, DataCategory: c.DataCategory, FormatString: c.FormatString, SummarizeBy: c.SummarizeBy})
		}
		if err := pluginsdk.SetColumns(a, cols); err != nil {
			return "", fmt.Errorf("table %s of semantic model %s: %w", t.Name, d.ID, err)
		}
	}
	if len(t.Measures) > 0 {
		measures := make([]tableMeasure, 0, len(t.Measures))
		for _, ms := range t.Measures {
			measures = append(measures, tableMeasure{Name: ms.Name, Expression: ms.Expression, Description: ms.Description, FormatString: ms.FormatString, IsHidden: ms.IsHidden})
		}
		raw, err := json.Marshal(measures)
		if err != nil {
			return "", fmt.Errorf("table %s of semantic model %s: %w", t.Name, d.ID, err)
		}
		if a.Schema == nil {
			a.Schema = map[string]string{}
		}
		a.Schema["measures"] = string(raw)
	}
	if len(t.Source) > 0 && t.Source[0].Expression != "" {
		q, lang := t.Source[0].Expression, queryLanguage
		a.Query, a.QueryLanguage = &q, &lang
	}
	b.link(modelMRN, m, "CONTAINS")
	return m, nil
}

func (b *builder) report(w workspace, wsMRN string, r report) {
	m := b.mrn(reportType, r.ID)
	path := "/reports/"
	if r.ReportType == "PaginatedReport" {
		path = "/rdlreports/"
	}
	url := webBase + "/groups/" + lower(w.ID) + path + lower(r.ID)
	meta := map[string]any{"report_id": r.ID, "workspace_id": w.ID, "workspace": w.Name, "url": url}
	putIf(meta, "report_type", r.ReportType)
	putIf(meta, "dataset_id", r.DatasetID)
	putIf(meta, "created_at", r.CreatedDateTime)
	putIf(meta, "modified_at", r.ModifiedDateTime)
	putIf(meta, "created_by", r.CreatedBy)
	putIf(meta, "modified_by", r.ModifiedBy)
	putIf(meta, "app_id", r.AppID)
	putEndorsement(meta, r.Endorsement, r.SensitivityLabel)
	b.add(reportType, r.Name, m, r.Description, url, meta)
	b.link(wsMRN, m, "CONTAINS")
	if r.DatasetID != "" {
		b.link(b.mrn(semanticModelType, r.DatasetID), m, "FEEDS")
	}
}

func (b *builder) dashboard(w workspace, wsMRN string, d dashboard) {
	m := b.mrn(dashboardType, d.ID)
	url := webBase + "/groups/" + lower(w.ID) + "/dashboards/" + lower(d.ID)
	meta := map[string]any{"dashboard_id": d.ID, "workspace_id": w.ID, "workspace": w.Name, "is_read_only": d.IsReadOnly, "tile_count": len(d.Tiles), "url": url}
	putIf(meta, "data_classification", d.DataClassification)
	putIf(meta, "app_id", d.AppID)
	putEndorsement(meta, nil, d.SensitivityLabel)
	b.add(dashboardType, d.DisplayName, m, "", url, meta)
	b.link(wsMRN, m, "CONTAINS")
	for _, t := range d.Tiles {
		switch {
		case t.ReportID != "":
			b.link(b.mrn(reportType, t.ReportID), m, "FEEDS")
		case t.DatasetID != "":
			b.link(b.mrn(semanticModelType, t.DatasetID), m, "FEEDS")
		}
	}
}

func (b *builder) dataflow(w workspace, wsMRN string, f dataflow) {
	m := b.mrn(dataflowType, f.ObjectID)
	url := webBase + "/groups/" + lower(w.ID) + "/dataflows/" + lower(f.ObjectID)
	meta := map[string]any{"dataflow_id": f.ObjectID, "workspace_id": w.ID, "workspace": w.Name, "url": url}
	putIf(meta, "configured_by", f.ConfiguredBy)
	putIf(meta, "modified_by", f.ModifiedBy)
	putIf(meta, "modified_at", f.ModifiedDateTime)
	putEndorsement(meta, f.Endorsement, f.SensitivityLabel)
	putIf(meta, "datasource_types", b.datasourceTypes(f.DatasourceUsages))
	b.add(dataflowType, f.Name, m, f.Description, url, meta)
	b.link(wsMRN, m, "CONTAINS")
	b.linkDatasources(f.DatasourceUsages, m)
	for _, up := range f.UpstreamDataflows {
		b.link(b.mrn(dataflowType, up.TargetDataflowID), m, "FEEDS")
	}
	for _, up := range f.UpstreamDatamarts {
		b.link(b.mrn(datamartType, up.TargetDatamartID), m, "FEEDS")
	}
}

func (b *builder) datamart(w workspace, wsMRN string, d datamart) {
	m := b.mrn(datamartType, d.ID)
	meta := map[string]any{"datamart_id": d.ID, "workspace_id": w.ID, "workspace": w.Name}
	putIf(meta, "datamart_type", d.Type)
	putIf(meta, "state", d.State)
	putIf(meta, "configured_by", d.ConfiguredBy)
	putIf(meta, "modified_by", d.ModifiedBy)
	putIf(meta, "modified_at", d.ModifiedDateTime)
	putEndorsement(meta, d.Endorsement, d.SensitivityLabel)
	putIf(meta, "datasource_types", b.datasourceTypes(d.DatasourceUsages))
	b.add(datamartType, d.Name, m, d.Description, "", meta)
	b.link(wsMRN, m, "CONTAINS")
	b.linkDatasources(d.DatasourceUsages, m)
	for _, up := range d.UpstreamDataflows {
		b.link(b.mrn(dataflowType, up.TargetDataflowID), m, "FEEDS")
	}
	for _, up := range d.UpstreamDatamarts {
		b.link(b.mrn(datamartType, up.TargetDatamartID), m, "FEEDS")
	}
}
