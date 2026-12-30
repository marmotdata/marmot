package azuredatafactory

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// studioBase is Azure Data Factory Studio, which asset links point at.
const studioBase = "https://adf.azure.com/en"

// dataFlowScriptLanguage labels a data flow's script.
const dataFlowScriptLanguage = "Data Flow Script"

// Names in a factory are unique and case-insensitive, and factory names are unique across Azure, so a factory's MRN is its name in lower case, as Azure writes it in resource IDs, and an item's is the factory then the item's own name.

type builder struct {
	config *Config
	result *pluginsdk.DiscoveryResult
	seen   map[string]bool
	now    time.Time
}

func newBuilder(config *Config, now time.Time) *builder {
	return &builder{
		config: config,
		result: &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}},
		seen:   map[string]bool{},
		now:    now,
	}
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

func (b *builder) add(assetType, name, mrnValue, description, link string, metadata map[string]any) *pluginsdk.Asset {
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
	if link != "" {
		a.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: provider, Icon: "azuredatafactory", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, a)
	return &b.result.Assets[len(b.result.Assets)-1]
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
	case map[string]string:
		if len(v) == 0 {
			return
		}
	case int:
		if v == 0 {
			return
		}
	}
	metadata[key] = value
}

func folderName(f *folder) string {
	if f == nil {
		return ""
	}
	return f.Name
}

func paramTypes(specs map[string]paramSpec) map[string]string {
	out := map[string]string{}
	for name, spec := range specs {
		out[name] = spec.Type
	}
	return out
}

// factoryIndex finds a factory's items by name, which references give in any case.
type factoryIndex struct {
	factory        factory
	key            string
	datasets       map[string]datasetResource
	linkedServices map[string]linkedServiceResource
	pipelines      map[string]pipelineResource
	dataFlows      map[string]dataFlowResource
}

func index[T any](items []T, name func(T) string) map[string]T {
	out := make(map[string]T, len(items))
	for _, it := range items {
		out[strings.ToLower(name(it))] = it
	}
	return out
}

func (b *builder) factory(f factory, c *factoryContents) {
	ix := &factoryIndex{
		factory:        f,
		key:            strings.ToLower(f.Name),
		datasets:       index(c.Datasets, func(d datasetResource) string { return d.Name }),
		linkedServices: index(c.LinkedServices, func(l linkedServiceResource) string { return l.Name }),
		pipelines:      index(c.Pipelines, func(p pipelineResource) string { return p.Name }),
		dataFlows:      index(c.DataFlows, func(d dataFlowResource) string { return d.Name }),
	}
	rg := f.resourceGroup()
	factoryMRN := b.mrn(factoryType, ix.key)
	factoryURL := studioBase + "/home?factory=" + url.QueryEscape(f.ID)

	md := map[string]any{}
	putIf(md, "subscription_id", strings.ToLower(b.config.SubscriptionID))
	putIf(md, "resource_group", rg)
	putIf(md, "location", f.Location)
	putIf(md, "version", f.Properties.Version)
	putIf(md, "created_at", f.Properties.CreateTime)
	putIf(md, "provisioning_state", f.Properties.ProvisioningState)
	if r := f.Properties.RepoConfiguration; r != nil {
		putIf(md, "repo_type", r.Type)
		putIf(md, "repo_account", r.AccountName)
		putIf(md, "repo_project", r.ProjectName)
		putIf(md, "repo_name", r.RepositoryName)
		putIf(md, "collaboration_branch", r.CollaborationBranch)
		putIf(md, "root_folder", r.RootFolder)
	}
	putIf(md, "url", factoryURL)
	b.add(factoryType, f.Name, factoryMRN, "", factoryURL, md)

	common := func() map[string]any {
		return map[string]any{"factory": f.Name, "resource_group": rg}
	}

	for _, ls := range c.LinkedServices {
		m := b.mrn(linkedServiceType, ix.key, ls.Name)
		md := common()
		putIf(md, "linked_service_type", ls.Properties.Type)
		if ls.Properties.ConnectVia != nil {
			putIf(md, "integration_runtime", ls.Properties.ConnectVia.ReferenceName)
		}
		for k, v := range connectionMetadata(ls) {
			md[k] = v
		}
		putIf(md, "annotations", stringsOf(ls.Properties.Annotations))
		b.add(linkedServiceType, ls.Name, m, ls.Properties.Description, "", md)
		b.link(factoryMRN, m, "CONTAINS")
	}

	for _, ds := range c.Datasets {
		m := b.mrn(datasetType, ix.key, ds.Name)
		md := common()
		putIf(md, "dataset_type", ds.Properties.Type)
		lsName := ds.Properties.LinkedServiceName.ReferenceName
		if ls, ok := ix.linkedServices[strings.ToLower(lsName)]; ok {
			putIf(md, "linked_service", ls.Name)
			putIf(md, "linked_service_type", ls.Properties.Type)
		} else {
			putIf(md, "linked_service", lsName)
		}
		putIf(md, "table", datasetTable(ds))
		putIf(md, "location", datasetLocation(ds))
		putIf(md, "parameters", paramTypes(ds.Properties.Parameters))
		putIf(md, "folder", folderName(ds.Properties.Folder))
		putIf(md, "annotations", stringsOf(ds.Properties.Annotations))
		a := b.add(datasetType, ds.Name, m, ds.Properties.Description, "", md)
		if cols := datasetColumns(ds); len(cols) > 0 {
			_ = pluginsdk.SetColumns(a, cols)
		}
		b.link(factoryMRN, m, "CONTAINS")
	}

	for _, df := range c.DataFlows {
		m := b.mrn(dataFlowType, ix.key, df.Name)
		md := common()
		tp := df.Properties.TypeProperties
		putIf(md, "data_flow_type", df.Properties.Type)
		putIf(md, "sources", transformationNames(tp.Sources))
		putIf(md, "sinks", transformationNames(tp.Sinks))
		putIf(md, "transformations", transformationNames(tp.Transformations))
		putIf(md, "folder", folderName(df.Properties.Folder))
		putIf(md, "annotations", stringsOf(df.Properties.Annotations))
		a := b.add(dataFlowType, df.Name, m, df.Properties.Description, "", md)
		script := tp.Script
		if len(tp.ScriptLines) > 0 {
			script = strings.Join(tp.ScriptLines, "\n")
		}
		if script != "" {
			lang := dataFlowScriptLanguage
			a.Query, a.QueryLanguage = &script, &lang
		}
		b.link(factoryMRN, m, "CONTAINS")
		for _, src := range tp.Sources {
			if src.Dataset != nil {
				b.link(b.datasetNode(ix, *src.Dataset), m, "FEEDS")
			}
		}
		for _, sink := range tp.Sinks {
			if sink.Dataset != nil {
				b.link(m, b.datasetNode(ix, *sink.Dataset), "PRODUCES")
			}
		}
	}

	for _, p := range c.Pipelines {
		m := b.mrn(pipelineType, ix.key, p.Name)
		md := common()
		putIf(md, "folder", folderName(p.Properties.Folder))
		count, types := 0, []string{}
		walk(p.Properties.Activities, func(a activity) {
			count++
			if a.Type != "" && !slices.Contains(types, a.Type) {
				types = append(types, a.Type)
			}
		})
		slices.Sort(types)
		putIf(md, "activity_count", count)
		putIf(md, "activity_types", types)
		var names []string
		for _, a := range p.Properties.Activities {
			names = append(names, a.Name)
		}
		putIf(md, "activities", names)
		putIf(md, "parameters", paramTypes(p.Properties.Parameters))
		putIf(md, "concurrency", p.Properties.Concurrency)
		putIf(md, "annotations", stringsOf(p.Properties.Annotations))
		link := studioBase + "/authoring/pipeline/" + url.PathEscape(p.Name) + "?factory=" + url.QueryEscape(f.ID)
		putIf(md, "url", link)
		b.add(pipelineType, p.Name, m, p.Properties.Description, link, md)
		b.link(factoryMRN, m, "CONTAINS")
		b.pipelineLineage(ix, m, p.Properties.Activities)
	}

	for _, t := range c.Triggers {
		m := b.mrn(triggerType, ix.key, t.Name)
		md := common()
		putIf(md, "trigger_type", t.Properties.Type)
		putIf(md, "runtime_state", t.Properties.RuntimeState)
		var pipelines []string
		for _, tp := range t.pipelines() {
			name := tp.PipelineReference.ReferenceName
			if p, ok := ix.pipelines[strings.ToLower(name)]; ok {
				name = p.Name
				b.link(m, b.mrn(pipelineType, ix.key, p.Name), "DEPENDS_ON")
			}
			if name != "" && !slices.Contains(pipelines, name) {
				pipelines = append(pipelines, name)
			}
		}
		putIf(md, "pipelines", pipelines)
		typeProps := t.Properties.TypeProperties
		if r := typeProps.Recurrence; r != nil {
			putIf(md, "frequency", r.Frequency)
			putIf(md, "interval", r.Interval)
			putIf(md, "time_zone", r.TimeZone)
		} else {
			putIf(md, "frequency", typeProps.Frequency)
			putIf(md, "interval", typeProps.Interval)
		}
		putIf(md, "annotations", stringsOf(t.Properties.Annotations))
		b.add(triggerType, t.Name, m, t.Properties.Description, "", md)
		b.link(factoryMRN, m, "CONTAINS")
	}
}

// walk visits every activity, those inside container activities included.
func walk(activities []activity, visit func(activity)) {
	for _, a := range activities {
		visit(a)
		walk(a.properties().children(), visit)
	}
}

// pipelineLineage links what a pipeline's activities read and write: a Copy activity's inputs feed the pipeline and it produces the outputs, a Lookup activity's dataset feeds it, and it depends on the data flows and pipelines it runs. Deactivated activities do not run, so they add no lineage.
func (b *builder) pipelineLineage(ix *factoryIndex, pipelineMRN string, activities []activity) {
	walk(activities, func(a activity) {
		if strings.EqualFold(a.State, "Inactive") {
			return
		}
		props := a.properties()
		switch a.Type {
		case "Copy":
			for _, in := range a.Inputs {
				b.link(b.datasetNode(ix, in), pipelineMRN, "FEEDS")
			}
			for _, out := range a.Outputs {
				b.link(pipelineMRN, b.datasetNode(ix, out), "PRODUCES")
			}
		case "Lookup":
			if props.Dataset != nil {
				b.link(b.datasetNode(ix, *props.Dataset), pipelineMRN, "FEEDS")
			}
		case "ExecuteDataFlow":
			if props.DataFlow != nil {
				if df, ok := ix.dataFlows[strings.ToLower(props.DataFlow.ReferenceName)]; ok {
					b.link(pipelineMRN, b.mrn(dataFlowType, ix.key, df.Name), "DEPENDS_ON")
				}
			}
		case "ExecutePipeline":
			if props.Pipeline != nil {
				if p, ok := ix.pipelines[strings.ToLower(props.Pipeline.ReferenceName)]; ok {
					b.link(pipelineMRN, b.mrn(pipelineType, ix.key, p.Name), "DEPENDS_ON")
				}
			}
		}
	})
}

// datasetNode is the lineage node for a dataset reference: the table or container it resolves to in its own system, or the dataset asset itself when its linked service type has no Marmot plugin or its table or path is only known at run time. A reference to a dataset the factory does not hold yields "".
func (b *builder) datasetNode(ix *factoryIndex, ref reference) string {
	ds, ok := ix.datasets[strings.ToLower(ref.ReferenceName)]
	if !ok {
		return ""
	}
	if ls, ok := ix.linkedServices[strings.ToLower(ds.Properties.LinkedServiceName.ReferenceName)]; ok {
		if t, ok := resolveDataset(ls, ds, ref.Parameters); ok {
			return targetMRN(t, b.zoneFor(ix.factory.Name, ls.Name))
		}
	}
	return b.mrn(datasetType, ix.key, ds.Name)
}

// zoneFor is the zone linked_service_zones gives a linked service, as factory/name or name.
func (b *builder) zoneFor(factoryName, linkedService string) string {
	for k, v := range b.config.LinkedServiceZones {
		if strings.EqualFold(k, factoryName+"/"+linkedService) {
			return v
		}
	}
	for k, v := range b.config.LinkedServiceZones {
		if strings.EqualFold(k, linkedService) {
			return v
		}
	}
	return ""
}

func transformationNames(ts []transformation) []string {
	var out []string
	for _, t := range ts {
		if t.Name != "" {
			out = append(out, t.Name)
		}
	}
	return out
}

// datasetTable is the table a table dataset names, schema.table, from its literal properties or its parameters' defaults.
func datasetTable(ds datasetResource) string {
	p := ds.Properties.TypeProperties
	val := func(key string) string { return datasetValue(p[key], nil, ds.Properties.Parameters) }
	if db := val("database"); db != "" && val("table") != "" {
		return db + "." + val("table")
	}
	if ds := val("dataset"); ds != "" && val("table") != "" {
		return ds + "." + val("table")
	}
	schema, table := schemaTable(val("schema"), val("table"), val("tableName"))
	if table == "" {
		return ""
	}
	if schema == "" {
		return table
	}
	return schema + "." + table
}

// datasetLocation is the container or bucket, folder and file a file dataset names, joined with slashes, from its literal properties or its parameters' defaults. An unknown part ends the path there.
func datasetLocation(ds datasetResource) string {
	p := ds.Properties.TypeProperties
	specs := ds.Properties.Parameters
	src := p
	var parts []string
	if loc, ok := p["location"].(map[string]any); ok {
		src = loc
		parts = append(parts, first(datasetValue(loc["container"], nil, specs), datasetValue(loc["fileSystem"], nil, specs), datasetValue(loc["bucketName"], nil, specs)))
		if parts[0] == "" {
			return ""
		}
	} else if datasetValue(p["bucketName"], nil, specs) != "" {
		parts = append(parts, datasetValue(p["bucketName"], nil, specs))
		if key := datasetValue(p["key"], nil, specs); key != "" {
			return parts[0] + "/" + key
		}
	}
	for _, key := range []string{"folderPath", "fileName"} {
		v, present := src[key]
		if !present {
			continue
		}
		s := datasetValue(v, nil, specs)
		if s == "" {
			break
		}
		parts = append(parts, strings.Trim(s, "/"))
	}
	return strings.Join(parts, "/")
}

// column is a column a dataset declares. Data Factory does not say whether a column is nullable, so no nullability is sent.
type column struct {
	Name        string `json:"column_name"`
	DataType    string `json:"data_type"`
	Precision   int    `json:"precision,omitempty"`
	Scale       int    `json:"scale,omitempty"`
	Description string `json:"description,omitempty"`
}

// datasetColumns reads the columns a dataset declares, from its schema or else its older structure.
func datasetColumns(ds datasetResource) []column {
	raw := ds.Properties.Schema
	if len(raw) == 0 || string(raw) == "null" {
		raw = ds.Properties.Structure
	}
	var cols []struct {
		Name        any    `json:"name"`
		Type        any    `json:"type"`
		Precision   any    `json:"precision"`
		Scale       any    `json:"scale"`
		Description string `json:"description"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &cols) != nil {
		return nil
	}
	var out []column
	for _, c := range cols {
		name := literal(c.Name)
		if name == "" {
			continue
		}
		col := column{Name: name, DataType: literal(c.Type), Description: c.Description}
		if n, ok := c.Precision.(float64); ok {
			col.Precision = int(n)
		}
		if n, ok := c.Scale.(float64); ok {
			col.Scale = int(n)
		}
		out = append(out, col)
	}
	return out
}

// connectionFields are the linked service properties the plugin records, by the key Data Factory gives them. They say where the service connects and never how it proves who it is: every credential, secret, key and token property is left out, whatever its type.
var connectionFields = []struct{ key, metadata string }{
	{"server", "server"},
	{"host", "server"},
	{"port", "port"},
	{"database", "database"},
	{"url", "url"},
	{"serviceEndpoint", "url"},
	{"accountIdentifier", "account_identifier"},
	{"warehouse", "warehouse"},
	{"domain", "domain"},
	{"workspaceResourceId", "workspace_resource_id"},
	{"projectId", "project_id"},
	{"project", "project_id"},
	{"accountKind", "account_kind"},
	{"authenticationType", "authentication_type"},
}

// cleanServer is cleanAddress for an address that SQL Server writes its own way, as tcp:server,port or server\\instance, where nothing can hold a secret.
func cleanServer(raw string, withPath bool) string {
	if !strings.ContainsAny(raw, "@/?;") {
		return raw
	}
	return cleanAddress(raw, withPath)
}

// connectionMetadata is where a linked service connects: the literal values of connectionFields, and the server and database of a plain connection string when the service gives no such property.
func connectionMetadata(ls linkedServiceResource) map[string]any {
	out := map[string]any{}
	p := ls.Properties.TypeProperties
	for _, f := range connectionFields {
		if _, done := out[f.metadata]; done {
			continue
		}
		v := scalar(p[f.key])
		if f.metadata == "url" || f.metadata == "server" {
			v = cleanServer(v, f.metadata == "url")
		}
		if v != "" {
			out[f.metadata] = v
		}
	}
	conn := connectionString(p)
	if _, ok := out["server"]; !ok {
		if v := first(conn["server"], conn["data source"], conn["host"], conn["address"]); cleanServer(v, false) != "" {
			out["server"] = cleanServer(v, false)
		}
	}
	if _, ok := out["database"]; !ok {
		if v := first(conn["database"], conn["initial catalog"], snowflakeDatabase(p)); v != "" {
			out["database"] = v
		}
	}
	if _, ok := out["port"]; !ok && conn["port"] != "" {
		out["port"] = conn["port"]
	}
	return out
}
