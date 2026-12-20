package datahub

// DataHubFields records where in DataHub an asset came from. It is set on every asset this plugin creates, under the datahub key.
// +marmot:metadata
type DataHubFields struct {
	URN              string            `json:"datahub.urn" metadata:"datahub.urn" description:"DataHub URN of the entity"`
	Platform         string            `json:"datahub.platform" metadata:"datahub.platform" description:"DataHub platform, for example snowflake or looker"`
	Env              string            `json:"datahub.env" metadata:"datahub.env" description:"DataHub environment, for example PROD"`
	Instance         string            `json:"datahub.platform_instance" metadata:"datahub.platform_instance" description:"DataHub platform instance"`
	SubTypes         []string          `json:"datahub.subtypes" metadata:"datahub.subtypes" description:"DataHub subtypes, for example View or Schema"`
	QualifiedName    string            `json:"datahub.qualified_name" metadata:"datahub.qualified_name" description:"Qualified name DataHub holds for the entity"`
	CustomProperties map[string]string `json:"datahub.custom_properties" metadata:"datahub.custom_properties" description:"Custom properties DataHub holds for the entity"`
	URL              string            `json:"datahub.url" metadata:"datahub.url" description:"Address of the entity in the DataHub UI"`
}

// CurationFields is the curated context DataHub holds that travels with the asset.
// +marmot:metadata
type CurationFields struct {
	Owners        []string `json:"owners" metadata:"owners" description:"Users and groups that own the entity in DataHub"`
	Domain        string   `json:"domain" metadata:"domain" description:"DataHub domain the entity belongs to"`
	GlossaryTerms []string `json:"glossary_terms" metadata:"glossary_terms" description:"Glossary terms assigned to the entity"`
}

// DatasetFields is metadata on datasets.
// +marmot:metadata
type DatasetFields struct {
	ColumnCount int      `json:"column_count" metadata:"column_count" description:"Number of schema fields"`
	PrimaryKey  []string `json:"primary_key" metadata:"primary_key" description:"Fields forming the primary key"`
}

// PipelineFields is metadata on data flows and data jobs.
// +marmot:metadata
type PipelineFields struct {
	Project string `json:"project" metadata:"project" description:"Project the data flow belongs to"`
	Cluster string `json:"cluster" metadata:"cluster" description:"Cluster or environment the data flow runs in"`
	Flow    string `json:"flow" metadata:"flow" description:"Data flow a data job belongs to"`
}

// DashboardFields is metadata on dashboards, charts and ML models.
// +marmot:metadata
type DashboardFields struct {
	ChartType  string `json:"chart_type" metadata:"chart_type" description:"Chart type DataHub records"`
	ChartCount int    `json:"chart_count" metadata:"chart_count" description:"Number of charts on the dashboard"`
	ModelType  string `json:"model_type" metadata:"model_type" description:"Model type DataHub records"`
	Version    string `json:"version" metadata:"version" description:"Model version DataHub records"`
}
