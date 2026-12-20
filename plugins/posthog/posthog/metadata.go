package posthog

// ProjectFields represents PostHog project metadata fields
// +marmot:metadata
type ProjectFields struct {
	ProjectID    int64  `json:"project_id" metadata:"project_id" description:"PostHog project ID"`
	UUID         string `json:"uuid" metadata:"uuid" description:"PostHog project UUID"`
	Organization string `json:"organization" metadata:"organization" description:"Name of the organization that owns the project"`
	Timezone     string `json:"timezone" metadata:"timezone" description:"Time zone the project reports in"`
}

// EventFields represents PostHog event definition metadata fields
// +marmot:metadata
type EventFields struct {
	DefinitionID string   `json:"definition_id" metadata:"definition_id" description:"ID of the event definition, which tools take"`
	ProjectID    int64    `json:"project_id" metadata:"project_id" description:"PostHog project the event is sent to"`
	EventName    string   `json:"event_name" metadata:"event_name" description:"Event name as it is sent, such as $pageview"`
	Verified     bool     `json:"verified" metadata:"verified" description:"Whether the event is marked verified in PostHog"`
	Hidden       bool     `json:"hidden" metadata:"hidden" description:"Whether the event is hidden from PostHog's event lists"`
	Owner        string   `json:"owner" metadata:"owner" description:"Display name of the person responsible for the event"`
	Owners       []string `json:"owners" metadata:"owners" description:"The owner, as a list"`
	CreatedAt    string   `json:"created_at" metadata:"created_at" description:"When PostHog first saw the event"`
}

// PropertySchemaFields represents metadata on a project's event or person property schema
// +marmot:metadata
type PropertySchemaFields struct {
	ProjectID    int64  `json:"project_id" metadata:"project_id" description:"PostHog project the properties belong to"`
	PropertyType string `json:"property_type" metadata:"property_type" description:"event or person"`
}

// InsightFields represents PostHog insight metadata fields
// +marmot:metadata
type InsightFields struct {
	InsightID int64    `json:"insight_id" metadata:"insight_id" description:"Numeric PostHog insight ID"`
	ShortID   string   `json:"short_id" metadata:"short_id" description:"Short ID of the insight, as its URL and tools show it"`
	ProjectID int64    `json:"project_id" metadata:"project_id" description:"PostHog project the insight belongs to"`
	QueryKind string   `json:"query_kind" metadata:"query_kind" description:"Kind of query the insight runs, such as TrendsQuery, FunnelsQuery or HogQLQuery"`
	Events    []string `json:"events" metadata:"events" description:"Names of the events the insight's query reads"`
	Owner     string   `json:"owner" metadata:"owner" description:"Display name of the person who created the insight"`
	Owners    []string `json:"owners" metadata:"owners" description:"The owner, as a list"`
	CreatedAt string   `json:"created_at" metadata:"created_at" description:"When the insight was created"`
}

// DashboardFields represents PostHog dashboard metadata fields
// +marmot:metadata
type DashboardFields struct {
	DashboardID int64    `json:"dashboard_id" metadata:"dashboard_id" description:"PostHog dashboard ID"`
	ProjectID   int64    `json:"project_id" metadata:"project_id" description:"PostHog project the dashboard belongs to"`
	Owner       string   `json:"owner" metadata:"owner" description:"Display name of the person who created the dashboard"`
	Owners      []string `json:"owners" metadata:"owners" description:"The owner, as a list"`
	CreatedAt   string   `json:"created_at" metadata:"created_at" description:"When the dashboard was created"`
}

// CohortFields represents PostHog cohort metadata fields
// +marmot:metadata
type CohortFields struct {
	CohortID   int64    `json:"cohort_id" metadata:"cohort_id" description:"PostHog cohort ID"`
	ProjectID  int64    `json:"project_id" metadata:"project_id" description:"PostHog project the cohort belongs to"`
	CohortKind string   `json:"cohort_kind" metadata:"cohort_kind" description:"static for a fixed list of people, dynamic for one PostHog recalculates from its conditions"`
	CohortType string   `json:"cohort_type" metadata:"cohort_type" description:"What the cohort's conditions use, such as person_property or behavioral"`
	Owner      string   `json:"owner" metadata:"owner" description:"Display name of the person who created the cohort"`
	Owners     []string `json:"owners" metadata:"owners" description:"The owner, as a list"`
	CreatedAt  string   `json:"created_at" metadata:"created_at" description:"When the cohort was created"`
}

// FeatureFlagFields represents PostHog feature flag metadata fields
// +marmot:metadata
type FeatureFlagFields struct {
	FlagID         int64    `json:"flag_id" metadata:"flag_id" description:"PostHog feature flag ID"`
	ProjectID      int64    `json:"project_id" metadata:"project_id" description:"PostHog project the flag belongs to"`
	Key            string   `json:"key" metadata:"key" description:"Key code evaluates the flag by"`
	Active         bool     `json:"active" metadata:"active" description:"Whether the flag is switched on"`
	FlagType       string   `json:"flag_type" metadata:"flag_type" description:"boolean, or multivariate when it serves variants"`
	Variants       []string `json:"variants" metadata:"variants" description:"Keys of the variants a multivariate flag serves"`
	RolloutSummary string   `json:"rollout_summary" metadata:"rollout_summary" description:"Who the flag is released to, by condition: the rollout percentage and how many property filters each has, never the values they match"`
	Owner          string   `json:"owner" metadata:"owner" description:"Display name of the person who created the flag"`
	Owners         []string `json:"owners" metadata:"owners" description:"The owner, as a list"`
	CreatedAt      string   `json:"created_at" metadata:"created_at" description:"When the flag was created"`
}

// WarehouseTableFields represents PostHog data warehouse table metadata fields
// +marmot:metadata
type WarehouseTableFields struct {
	TableID    string `json:"table_id" metadata:"table_id" description:"PostHog warehouse table ID"`
	ProjectID  int64  `json:"project_id" metadata:"project_id" description:"PostHog project the table belongs to"`
	Format     string `json:"format" metadata:"format" description:"File format the table reads, such as Parquet or Delta"`
	SourceType string `json:"source_type" metadata:"source_type" description:"Warehouse source the table is synced from, such as Postgres or Stripe; empty for a table over your own files"`
	SourceID   string `json:"source_id" metadata:"source_id" description:"ID of the warehouse source the table is synced from"`
	SourceName string `json:"source_table" metadata:"source_table" description:"Name of the table or object in the source"`
}

// SavedViewFields represents PostHog data warehouse saved view metadata fields
// +marmot:metadata
type SavedViewFields struct {
	ViewID        string   `json:"view_id" metadata:"view_id" description:"PostHog saved query ID"`
	ProjectID     int64    `json:"project_id" metadata:"project_id" description:"PostHog project the view belongs to"`
	Materialized  bool     `json:"materialized" metadata:"materialized" description:"Whether PostHog stores the view's results as a table"`
	SyncFrequency string   `json:"sync_frequency" metadata:"sync_frequency" description:"How often a materialized view is refreshed"`
	Owner         string   `json:"owner" metadata:"owner" description:"Display name of the person who created the view"`
	Owners        []string `json:"owners" metadata:"owners" description:"The owner, as a list"`
	CreatedAt     string   `json:"created_at" metadata:"created_at" description:"When the view was created"`
}

// BatchExportFields represents PostHog batch export metadata fields
// +marmot:metadata
type BatchExportFields struct {
	BatchExportID   string `json:"batch_export_id" metadata:"batch_export_id" description:"PostHog batch export ID"`
	ProjectID       int64  `json:"project_id" metadata:"project_id" description:"PostHog project the export reads"`
	Model           string `json:"model" metadata:"model" description:"What the export writes: events, persons, sessions or the results of a HogQL query"`
	Interval        string `json:"interval" metadata:"interval" description:"How often the export runs"`
	DestinationType string `json:"destination_type" metadata:"destination_type" description:"Where the export writes, such as Snowflake, BigQuery or AwsS3"`
	Paused          bool   `json:"paused" metadata:"paused" description:"Whether the export is paused"`
	CreatedAt       string `json:"created_at" metadata:"created_at" description:"When the export was created"`
}
