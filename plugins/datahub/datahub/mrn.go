package datahub

import (
	"slices"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// DataHub is a catalog, so every entity in it describes something that lives somewhere else: a Snowflake table in DataHub is a Snowflake table. This file turns a DataHub entity into the MRN the technology's own Marmot plugin gives the same object, so importing DataHub enriches the assets those plugins catalogue instead of duplicating them. Everything that decides an MRN is in nativeTarget, and mrn_test.go holds one test per platform.

// Entity kinds, as the plugin names them internally and as DataHub's UI routes them.
const (
	kindDataset   = "dataset"
	kindContainer = "container"
	kindDashboard = "dashboard"
	kindChart     = "chart"
	kindDataFlow  = "dataFlow"
	kindDataJob   = "dataJob"
	kindMLModel   = "mlModel"
)

// genericProvider is the provider of an entity whose platform no Marmot plugin catalogues, or whose kind the platform's plugin has no asset for.
const genericProvider = "DataHub"

// entityRef holds what an MRN depends on, read from the entity's URN and a few of its aspects.
type entityRef struct {
	Kind string
	// Platform is DataHub's platform name in lower case, such as snowflake. For a data job it is the orchestrator of its flow.
	Platform string
	// Name is the key name: a dataset's qualified name with any platform instance prefix removed, a dashboard's or chart's id, a flow's id, a job's id, a container's or model's own name.
	Name string
	// Instance is the DataHub platform instance, empty when there is none.
	Instance string
	// SubTypes are DataHub's subtype names, such as View or Schema.
	SubTypes []string
	// Containers are the names of the parent containers, outermost first.
	Containers []string
	// Flow is a data job's flow id.
	Flow string
	// Dashboard is the id of the dashboard a chart sits on, when one does.
	Dashboard string
	// Properties are the entity's custom properties.
	Properties map[string]string
	// DisplayName is the entity's own name from its properties.
	DisplayName string
}

// target is an asset's type, provider and path below the provider, before a zone is added.
type target struct {
	Type     string
	Provider string
	Path     []string
}

func (t target) mrn(zone string) string {
	return mrn.Asset(t.Type, t.Provider, t.Path...).WithZone(zone).String()
}

// nativeTarget returns the type, provider and path the native Marmot plugin for e's platform gives the same object. Platforms or kinds no plugin catalogues fall back to genericTarget.
func nativeTarget(e entityRef) target {
	levels := strings.Split(e.Name, ".")

	switch e.Kind {
	case kindDataset:
		if t, ok := datasetTarget(e, levels); ok {
			return t
		}
	case kindContainer:
		if t, ok := containerTarget(e); ok {
			return t
		}
	case kindDashboard:
		if t, ok := dashboardTarget(e); ok {
			return t
		}
	case kindChart:
		if t, ok := chartTarget(e); ok {
			return t
		}
	case kindDataFlow:
		switch e.Platform {
		case "airflow":
			// plugins/airflow: Pipeline, Airflow, [dag_id].
			return target{"Pipeline", "Airflow", []string{e.Name}}
		case "glue":
			// plugins/glue: Job, Glue, [job name].
			return target{"Job", "Glue", []string{e.Name}}
		}
	case kindDataJob:
		if e.Platform == "airflow" && e.Flow != "" {
			// plugins/airflow: Task, Airflow, [dag_id, task_id].
			return target{"Task", "Airflow", []string{e.Flow, e.Name}}
		}
	}
	return genericTarget(e)
}

// datasetTarget maps a dataset. DataHub names a dataset by its qualified name below the platform, so the levels are the native plugin's path whenever there are as many of them as that plugin uses.
func datasetTarget(e entityRef, levels []string) (target, bool) {
	switch e.Platform {
	case "snowflake":
		// plugins/snowflake: Table or View, Snowflake, [database, schema, name].
		return tableTarget("Snowflake", relationType(e.SubTypes, false), levels, 3)
	case "redshift":
		// plugins/redshift: Table or View, Redshift, [database, schema, name].
		return tableTarget("Redshift", relationType(e.SubTypes, false), levels, 3)
	case "postgres":
		// plugins/postgresql: Table or View, PostgreSQL, [database, schema, name].
		return tableTarget("PostgreSQL", relationType(e.SubTypes, false), levels, 3)
	case "mysql":
		// plugins/mysql: Table or View, MySQL, [database, name]. DataHub names MySQL tables database.table.
		return tableTarget("MySQL", relationType(e.SubTypes, false), levels, 2)
	case "bigquery":
		// plugins/bigquery: Table, View or ExternalTable, BigQuery, [project, dataset, table].
		return tableTarget("BigQuery", relationType(e.SubTypes, true), levels, 3)
	case "databricks", "unity-catalog":
		// DataHub's Unity Catalog source files tables under the databricks platform. plugins/unitycatalog and plugins/databricks both name them Table or View, Unity Catalog, [catalog, schema, name].
		return tableTarget("Unity Catalog", relationType(e.SubTypes, false), levels, 3)
	case "hive":
		// plugins/hive: Table or View, Hive, [database, table].
		return tableTarget("Hive", relationType(e.SubTypes, false), levels, 2)
	case "glue":
		// plugins/glue: Table, Glue, [database, table]. Glue views are catalogued as tables too.
		return tableTarget("Glue", "Table", levels, 2)
	case "kafka":
		// plugins/kafka: Topic, Kafka, [topic]. A topic name may hold dots, so it stays one level.
		if e.Name == "" {
			return target{}, false
		}
		return target{"Topic", "Kafka", []string{e.Name}}, true
	case "s3", "gcs":
		// plugins/s3 and plugins/gcs catalogue the bucket alone: Bucket, S3 or GCS, [bucket]. DataHub's datasets are paths inside a bucket, so they land on the bucket that holds them unless object paths are imported (objectTarget).
		bucket, _, _ := strings.Cut(strings.TrimPrefix(e.Name, "/"), "/")
		if bucket == "" {
			return target{}, false
		}
		return target{"Bucket", strings.ToUpper(e.Platform), []string{bucket}}, true
	case "looker":
		return lookerDatasetTarget(e.Name)
	case "tableau":
		// plugins/tableau: Data Source, Tableau, [project path..., (workbook,) name]. DataHub keys Tableau data sources by id, so the path comes from the parent containers, which are the projects and, for an embedded source, the workbook.
		if e.DisplayName == "" || len(e.Containers) == 0 {
			return target{}, false
		}
		return target{"Data Source", "Tableau", append(slices.Clone(e.Containers), e.DisplayName)}, true
	case "powerbi":
		// plugins/powerbi: Table, Power BI, [semantic model id, table name]. DataHub names a table by its semantic model's name, so the id comes from the datasetId custom property its source records.
		id := e.Properties["datasetId"]
		if id == "" || len(levels) < 2 {
			return target{}, false
		}
		return target{"Table", "Power BI", []string{id, levels[len(levels)-1]}}, true
	case "dbt":
		// plugins/dbt and plugins/dbtcloud: Model, DBT, [database, schema, name]. A dbt source is the warehouse table itself, which the importer resolves through DataHub's sibling link before getting here.
		assetType := "Model"
		if hasSubType(e.SubTypes, "source") {
			assetType = "Source"
		}
		return tableTarget("DBT", assetType, levels, 3)
	}
	return target{}, false
}

// tableTarget is a table named by exactly want levels.
func tableTarget(provider, assetType string, levels []string, want int) (target, bool) {
	if len(levels) != want || slices.Contains(levels, "") {
		return target{}, false
	}
	return target{assetType, provider, levels}, true
}

// relationType maps DataHub's dataset subtypes to the asset type Marmot's SQL plugins use. They do not tell a materialized view from a view, so neither does this. external is set for plugins that catalogue external tables as their own type.
func relationType(subTypes []string, external bool) string {
	for _, s := range subTypes {
		switch strings.ToLower(s) {
		case "view", "materialized view", "secure view":
			return "View"
		case "external table", "external":
			if external {
				return "ExternalTable"
			}
		}
	}
	return "Table"
}

// lookerDatasetTarget maps DataHub's two Looker dataset shapes: a view, named <project>.view.<view> (or with the model between them in older releases), and an explore, named <model>.explore.<explore>.
func lookerDatasetTarget(name string) (target, bool) {
	if left, view, ok := strings.Cut(name, ".view."); ok && view != "" {
		project, _, _ := strings.Cut(left, ".")
		if project == "" {
			return target{}, false
		}
		// plugins/looker: LookML View, Looker, [project, view].
		return target{"LookML View", "Looker", []string{project, view}}, true
	}
	if model, explore, ok := strings.Cut(name, ".explore."); ok && model != "" && explore != "" {
		// plugins/looker: Explore, Looker, [model, explore].
		return target{"Explore", "Looker", []string{model, explore}}, true
	}
	return target{}, false
}

// containerTarget maps a container. DataHub keys containers by a hash, so the path comes from the container's own name and its parents' names.
func containerTarget(e entityRef) (target, bool) {
	name := e.DisplayName
	if name == "" {
		return target{}, false
	}
	path := append(slices.Clone(e.Containers), name)

	switch {
	case hasSubType(e.SubTypes, "database"):
		provider := map[string]string{
			"snowflake": "Snowflake", "redshift": "Redshift", "postgres": "PostgreSQL", "mysql": "MySQL", "hive": "Hive", "glue": "Glue",
		}[e.Platform]
		if provider == "" {
			return target{}, false
		}
		// Each of those plugins names its Database asset by the database alone.
		return target{"Database", provider, []string{name}}, true
	case hasSubType(e.SubTypes, "schema") && e.Platform == "snowflake":
		// plugins/snowflake: Schema, Snowflake, [database, schema].
		return tableTarget("Snowflake", "Schema", path, 2)
	case hasSubType(e.SubTypes, "dataset") && e.Platform == "bigquery":
		// plugins/bigquery: Dataset, BigQuery, [project, dataset].
		return tableTarget("BigQuery", "Dataset", path, 2)
	case hasSubType(e.SubTypes, "catalog") && (e.Platform == "databricks" || e.Platform == "unity-catalog"):
		// plugins/unitycatalog: Catalog, Unity Catalog, [catalog].
		return target{"Catalog", "Unity Catalog", []string{name}}, true
	case (hasSubType(e.SubTypes, "s3 bucket") || hasSubType(e.SubTypes, "bucket")) && e.Platform == "s3",
		(hasSubType(e.SubTypes, "gcs bucket") || hasSubType(e.SubTypes, "bucket")) && e.Platform == "gcs":
		return target{"Bucket", strings.ToUpper(e.Platform), []string{name}}, true
	case hasSubType(e.SubTypes, "lookml project") && e.Platform == "looker":
		// plugins/looker: LookML Project, Looker, [project].
		return target{"LookML Project", "Looker", []string{name}}, true
	case hasSubType(e.SubTypes, "lookml model") && e.Platform == "looker":
		// plugins/looker: LookML Model, Looker, [model].
		return target{"LookML Model", "Looker", []string{name}}, true
	case hasSubType(e.SubTypes, "workbook") && e.Platform == "tableau":
		// plugins/tableau: Workbook, Tableau, [project path..., workbook].
		if len(e.Containers) == 0 {
			return target{}, false
		}
		return target{"Workbook", "Tableau", path}, true
	case hasSubType(e.SubTypes, "workspace") && e.Platform == "powerbi":
		// plugins/powerbi: Workspace, Power BI, [workspace id].
		if id := e.Properties["workspaceId"]; id != "" {
			return target{"Workspace", "Power BI", []string{id}}, true
		}
	}
	return target{}, false
}

// dashboardTarget maps a dashboard. Looker and Power BI dashboard ids are <kind>.<id>.
func dashboardTarget(e entityRef) (target, bool) {
	switch e.Platform {
	case "looker":
		if id, ok := strings.CutPrefix(e.Name, "dashboards."); ok && id != "" {
			// plugins/looker: Dashboard, Looker, [dashboard id].
			return target{"Dashboard", "Looker", []string{id}}, true
		}
	case "powerbi":
		if id, ok := strings.CutPrefix(e.Name, "dashboards."); ok && id != "" {
			// plugins/powerbi: Dashboard, Power BI, [dashboard id].
			return target{"Dashboard", "Power BI", []string{id}}, true
		}
		if id, ok := strings.CutPrefix(e.Name, "reports."); ok && id != "" {
			// plugins/powerbi: Report, Power BI, [report id]. DataHub files reports as dashboards.
			return target{"Report", "Power BI", []string{id}}, true
		}
	case "tableau":
		// plugins/tableau: Dashboard, Tableau, [project path..., workbook, name].
		if e.DisplayName != "" && len(e.Containers) > 0 {
			return target{"Dashboard", "Tableau", append(slices.Clone(e.Containers), e.DisplayName)}, true
		}
	}
	return target{}, false
}

// chartTarget maps a chart.
func chartTarget(e entityRef) (target, bool) {
	switch e.Platform {
	case "looker":
		if id, ok := strings.CutPrefix(e.Name, "dashboard_elements."); ok && id != "" && e.Dashboard != "" {
			// plugins/looker: Chart, Looker, [dashboard id, element id]. The dashboard comes from the dashboard that contains the chart.
			dashboard := strings.TrimPrefix(e.Dashboard, "dashboards.")
			return target{"Chart", "Looker", []string{dashboard, id}}, true
		}
		if id, ok := strings.CutPrefix(e.Name, "looks."); ok && id != "" {
			// plugins/looker: Look, Looker, [look id].
			return target{"Look", "Looker", []string{id}}, true
		}
	case "tableau":
		// plugins/tableau: Chart, Tableau, [project path..., workbook, sheet name].
		if e.DisplayName != "" && len(e.Containers) > 0 {
			return target{"Chart", "Tableau", append(slices.Clone(e.Containers), e.DisplayName)}, true
		}
	}
	return target{}, false
}

// genericTarget names an entity no Marmot plugin catalogues: provider DataHub, typed by the entity's subtype or kind, with the DataHub platform as the first level so two platforms never share a name.
func genericTarget(e entityRef) target {
	assetType := map[string]string{
		kindDataset: "Dataset", kindContainer: "Container", kindDashboard: "Dashboard", kindChart: "Chart",
		kindDataFlow: "Pipeline", kindDataJob: "Task", kindMLModel: "Model",
	}[e.Kind]
	if len(e.SubTypes) > 0 && e.SubTypes[0] != "" {
		assetType = e.SubTypes[0]
	}
	if assetType == "" {
		assetType = "Entity"
	}

	path := []string{e.Platform}
	switch e.Kind {
	case kindContainer:
		path = append(path, e.Containers...)
		path = append(path, e.DisplayName)
	case kindDataJob:
		path = append(path, e.Flow, e.Name)
	case kindDataset:
		path = append(path, strings.Split(e.Name, ".")...)
	default:
		path = append(path, e.Name)
	}
	if e.Instance != "" {
		path = slices.Insert(path, 1, e.Instance)
	}
	return target{assetType, genericProvider, nonEmpty(path)}
}

// objectTarget is an object path inside a bucket, for runs that import S3 and GCS datasets below the bucket. No Marmot plugin catalogues these, so they keep the storage provider and add every path level.
func objectTarget(e entityRef) (target, bool) {
	if e.Kind != kindDataset || (e.Platform != "s3" && e.Platform != "gcs") {
		return target{}, false
	}
	parts := nonEmpty(strings.Split(strings.TrimPrefix(e.Name, "/"), "/"))
	if len(parts) < 2 {
		return target{}, false
	}
	return target{"Object", strings.ToUpper(e.Platform), parts}, true
}

func hasSubType(subTypes []string, want string) bool {
	return slices.ContainsFunc(subTypes, func(s string) bool { return strings.EqualFold(s, want) })
}

func nonEmpty(parts []string) []string {
	kept := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return kept
}

// urnParts splits a DataHub URN into its entity type and the parts of its key. A tuple key such as (urn:li:dataPlatform:snowflake,db.schema.table,PROD) is split at its top level commas, so a nested URN stays whole.
func urnParts(urn string) (string, []string) {
	rest, ok := strings.CutPrefix(urn, "urn:li:")
	if !ok {
		return "", nil
	}
	entityType, key, ok := strings.Cut(rest, ":")
	if !ok {
		return "", nil
	}
	if !strings.HasPrefix(key, "(") || !strings.HasSuffix(key, ")") {
		return entityType, []string{unescapeURN(key)}
	}

	key = key[1 : len(key)-1]
	var parts []string
	depth, start := 0, 0
	for i, r := range key {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, unescapeURN(key[start:i]))
				start = i + 1
			}
		}
	}
	return entityType, append(parts, unescapeURN(key[start:]))
}

// unescapeURN reverses the escaping DataHub applies to the characters a URN reserves.
func unescapeURN(s string) string {
	return strings.NewReplacer("%28", "(", "%29", ")", "%2C", ",", "%25", "%").Replace(s)
}

// platformOf is the platform name inside a data platform URN, urn:li:dataPlatform:snowflake.
func platformOf(urn string) string {
	if name, ok := strings.CutPrefix(urn, "urn:li:dataPlatform:"); ok {
		return strings.ToLower(name)
	}
	return strings.ToLower(urn)
}

// datasetKey reads a dataset URN: its platform, its name and its environment.
func datasetKey(urn string) (platform, name, env string, ok bool) {
	entityType, parts := urnParts(urn)
	if entityType != "dataset" || len(parts) != 3 {
		return "", "", "", false
	}
	return platformOf(parts[0]), parts[1], parts[2], true
}

// stripInstance removes a platform instance from the front of a dataset name, where DataHub puts it.
func stripInstance(name, instance string) string {
	if instance == "" {
		return name
	}
	if rest, ok := strings.CutPrefix(name, instance+"."); ok {
		return rest
	}
	return name
}

// instanceID is the platform instance id at the end of a platform instance URN, urn:li:dataPlatformInstance:(urn:li:dataPlatform:snowflake,eu).
func instanceID(urnOrID string) string {
	entityType, parts := urnParts(urnOrID)
	if entityType == "dataPlatformInstance" && len(parts) == 2 {
		return parts[1]
	}
	return urnOrID
}
