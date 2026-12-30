package productboard

// ProductFields represents Productboard product metadata fields
// +marmot:metadata
type ProductFields struct {
	EntityID         string   `json:"entity_id" metadata:"entity_id" description:"Productboard ID of the product"`
	Archived         bool     `json:"archived" metadata:"archived" description:"Whether the product is archived"`
	Teams            []string `json:"teams" metadata:"teams" description:"Names of the Productboard teams the product is assigned to"`
	CustomFields     []string `json:"custom_fields" metadata:"custom_fields" description:"Names of the custom fields the workspace defines for products, components and features, as Name (entity types)"`
	URL              string   `json:"url" metadata:"url" description:"Product URL in Productboard"`
	CreatedAt        string   `json:"created_at" metadata:"created_at" description:"When the product was created"`
	UpdatedAt        string   `json:"updated_at" metadata:"updated_at" description:"When the product was last changed"`
	TextClosedReason string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the product, and what opens it"`
}

// ComponentFields represents Productboard component metadata fields
// +marmot:metadata
type ComponentFields struct {
	EntityID          string   `json:"entity_id" metadata:"entity_id" description:"Productboard ID of the component"`
	Product           string   `json:"product" metadata:"product" description:"Name of the product the component is under"`
	ProductID         string   `json:"product_id" metadata:"product_id" description:"ID of the product the component is under"`
	ParentComponentID string   `json:"parent_component_id" metadata:"parent_component_id" description:"ID of the component this component is nested in"`
	Status            string   `json:"status" metadata:"status" description:"Status of the component, as the workspace names it"`
	Archived          bool     `json:"archived" metadata:"archived" description:"Whether the component is archived"`
	Teams             []string `json:"teams" metadata:"teams" description:"Names of the Productboard teams the component is assigned to"`
	URL               string   `json:"url" metadata:"url" description:"Component URL in Productboard"`
	CreatedAt         string   `json:"created_at" metadata:"created_at" description:"When the component was created"`
	UpdatedAt         string   `json:"updated_at" metadata:"updated_at" description:"When the component was last changed"`
	TextClosedReason  string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the component, and what opens it"`
}

// FeatureFields represents Productboard feature metadata fields
// +marmot:metadata
type FeatureFields struct {
	EntityID             string   `json:"entity_id" metadata:"entity_id" description:"Productboard ID of the feature"`
	FeatureType          string   `json:"feature_type" metadata:"feature_type" description:"feature for a feature, subfeature for a feature nested in another"`
	Status               string   `json:"status" metadata:"status" description:"Status of the feature, as the workspace names it"`
	Archived             bool     `json:"archived" metadata:"archived" description:"Whether the feature is archived"`
	TimeframeStart       string   `json:"timeframe_start" metadata:"timeframe_start" description:"First day of the feature's timeframe"`
	TimeframeEnd         string   `json:"timeframe_end" metadata:"timeframe_end" description:"Last day of the feature's timeframe"`
	TimeframeGranularity string   `json:"timeframe_granularity" metadata:"timeframe_granularity" description:"How precisely the timeframe is planned: day, month, quarter or year"`
	Teams                []string `json:"teams" metadata:"teams" description:"Names of the Productboard teams the feature is assigned to"`
	Product              string   `json:"product" metadata:"product" description:"Name of the product the feature is under"`
	ProductID            string   `json:"product_id" metadata:"product_id" description:"ID of the product the feature is under"`
	Component            string   `json:"component" metadata:"component" description:"Name of the component the feature is in"`
	ComponentID          string   `json:"component_id" metadata:"component_id" description:"ID of the component the feature is in"`
	ParentFeatureID      string   `json:"parent_feature_id" metadata:"parent_feature_id" description:"ID of the feature a subfeature is nested in"`
	JiraIssues           []string `json:"jira_issues" metadata:"jira_issues" description:"Keys of the Jira issues connected to the feature through Productboard's Jira integration"`
	URL                  string   `json:"url" metadata:"url" description:"Feature URL in Productboard"`
	CreatedAt            string   `json:"created_at" metadata:"created_at" description:"When the feature was created"`
	UpdatedAt            string   `json:"updated_at" metadata:"updated_at" description:"When the feature was last changed"`
	TextClosedReason     string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the feature, and what opens it"`
}

// ObjectiveFields represents Productboard objective metadata fields
// +marmot:metadata
type ObjectiveFields struct {
	EntityID             string   `json:"entity_id" metadata:"entity_id" description:"Productboard ID of the objective"`
	Status               string   `json:"status" metadata:"status" description:"Status of the objective, as the workspace names it"`
	Archived             bool     `json:"archived" metadata:"archived" description:"Whether the objective is archived"`
	TimeframeStart       string   `json:"timeframe_start" metadata:"timeframe_start" description:"First day of the objective's timeframe"`
	TimeframeEnd         string   `json:"timeframe_end" metadata:"timeframe_end" description:"Last day of the objective's timeframe"`
	TimeframeGranularity string   `json:"timeframe_granularity" metadata:"timeframe_granularity" description:"How precisely the timeframe is planned: day, month, quarter or year"`
	Teams                []string `json:"teams" metadata:"teams" description:"Names of the Productboard teams the objective is assigned to"`
	ParentObjectiveID    string   `json:"parent_objective_id" metadata:"parent_objective_id" description:"ID of the objective this objective is nested in"`
	URL                  string   `json:"url" metadata:"url" description:"Objective URL in Productboard"`
	CreatedAt            string   `json:"created_at" metadata:"created_at" description:"When the objective was created"`
	UpdatedAt            string   `json:"updated_at" metadata:"updated_at" description:"When the objective was last changed"`
	TextClosedReason     string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the objective, and what opens it"`
}

// KeyResultFields represents Productboard key result metadata fields
// +marmot:metadata
type KeyResultFields struct {
	EntityID             string   `json:"entity_id" metadata:"entity_id" description:"Productboard ID of the key result"`
	Objective            string   `json:"objective" metadata:"objective" description:"Name of the objective the key result measures"`
	ObjectiveID          string   `json:"objective_id" metadata:"objective_id" description:"ID of the objective the key result measures"`
	Status               string   `json:"status" metadata:"status" description:"Status of the key result, as the workspace names it"`
	Archived             bool     `json:"archived" metadata:"archived" description:"Whether the key result is archived"`
	TimeframeStart       string   `json:"timeframe_start" metadata:"timeframe_start" description:"First day of the key result's timeframe"`
	TimeframeEnd         string   `json:"timeframe_end" metadata:"timeframe_end" description:"Last day of the key result's timeframe"`
	TimeframeGranularity string   `json:"timeframe_granularity" metadata:"timeframe_granularity" description:"How precisely the timeframe is planned: day, month, quarter or year"`
	Teams                []string `json:"teams" metadata:"teams" description:"Names of the Productboard teams the key result is assigned to"`
	URL                  string   `json:"url" metadata:"url" description:"Key result URL in Productboard"`
	CreatedAt            string   `json:"created_at" metadata:"created_at" description:"When the key result was created"`
	UpdatedAt            string   `json:"updated_at" metadata:"updated_at" description:"When the key result was last changed"`
	TextClosedReason     string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the key result, and what opens it"`
}

// ReleaseFields represents Productboard release metadata fields
// +marmot:metadata
type ReleaseFields struct {
	EntityID             string `json:"entity_id" metadata:"entity_id" description:"Productboard ID of the release"`
	ReleaseGroup         string `json:"release_group" metadata:"release_group" description:"Name of the release group the release belongs to"`
	ReleaseGroupID       string `json:"release_group_id" metadata:"release_group_id" description:"ID of the release group the release belongs to"`
	Status               string `json:"status" metadata:"status" description:"Status of the release, as the workspace names it"`
	Archived             bool   `json:"archived" metadata:"archived" description:"Whether the release is archived"`
	TimeframeStart       string `json:"timeframe_start" metadata:"timeframe_start" description:"First day of the release's timeframe"`
	TimeframeEnd         string `json:"timeframe_end" metadata:"timeframe_end" description:"Last day of the release's timeframe"`
	TimeframeGranularity string `json:"timeframe_granularity" metadata:"timeframe_granularity" description:"How precisely the timeframe is planned: day, month, quarter or year"`
	URL                  string `json:"url" metadata:"url" description:"Release URL in Productboard"`
	CreatedAt            string `json:"created_at" metadata:"created_at" description:"When the release was created"`
	UpdatedAt            string `json:"updated_at" metadata:"updated_at" description:"When the release was last changed"`
	TextClosedReason     string `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the release, and what opens it"`
}

// ReleaseGroupFields represents Productboard release group metadata fields
// +marmot:metadata
type ReleaseGroupFields struct {
	EntityID         string `json:"entity_id" metadata:"entity_id" description:"Productboard ID of the release group"`
	Archived         bool   `json:"archived" metadata:"archived" description:"Whether the release group is archived"`
	URL              string `json:"url" metadata:"url" description:"Release group URL in Productboard"`
	CreatedAt        string `json:"created_at" metadata:"created_at" description:"When the release group was created"`
	UpdatedAt        string `json:"updated_at" metadata:"updated_at" description:"When the release group was last changed"`
	TextClosedReason string `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the release group, and what opens it"`
}
