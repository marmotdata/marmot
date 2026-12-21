package amplitude

// ProjectFields represents Amplitude project metadata fields
// +marmot:metadata
type ProjectFields struct {
	ProjectID string `json:"project_id" metadata:"project_id" description:"Amplitude project ID, as Amplitude's project settings show it"`
	Region    string `json:"region" metadata:"region" description:"Data region the project is stored in: us or eu"`
}

// EventTypeFields represents Amplitude event type metadata fields
// +marmot:metadata
type EventTypeFields struct {
	ProjectID   string   `json:"project_id" metadata:"project_id" description:"Amplitude project the event type is planned in"`
	EventType   string   `json:"event_type" metadata:"event_type" description:"Event type as it is sent to Amplitude, such as Sign Up"`
	DisplayName string   `json:"display_name" metadata:"display_name" description:"Name Amplitude shows in place of the event type"`
	Category    string   `json:"category" metadata:"category" description:"Event category the event type is filed under"`
	Active      bool     `json:"active" metadata:"active" description:"Whether the event type is marked active in the tracking plan"`
	Hidden      bool     `json:"hidden" metadata:"hidden" description:"Whether the event type is hidden from Amplitude's event dropdowns"`
	Owner       string   `json:"owner" metadata:"owner" description:"Name of the event type's owner; an owner given only as an email address is left out"`
	Owners      []string `json:"owners" metadata:"owners" description:"The owner, as a list"`
}

// UserPropertiesFields represents metadata on a project's user property schema
// +marmot:metadata
type UserPropertiesFields struct {
	ProjectID string `json:"project_id" metadata:"project_id" description:"Amplitude project the user properties are planned in"`
}

// ChartFields represents Amplitude chart metadata fields
// +marmot:metadata
type ChartFields struct {
	ChartID   string   `json:"chart_id" metadata:"chart_id" description:"Amplitude chart ID"`
	ProjectID string   `json:"project_id" metadata:"project_id" description:"Amplitude project the chart belongs to"`
	ChartType string   `json:"chart_type" metadata:"chart_type" description:"Kind of chart, such as event_segmentation, funnels or retention"`
	Events    []string `json:"events" metadata:"events" description:"Event types the chart queries"`
	URL       string   `json:"url" metadata:"url" description:"Link to the chart in Amplitude"`
	Owner     string   `json:"owner" metadata:"owner" description:"Login name of the person who created the chart; a creator given only as an email address is left out"`
	Owners    []string `json:"owners" metadata:"owners" description:"The owner, as a list"`
	CreatedAt string   `json:"created_at" metadata:"created_at" description:"When the chart was created"`
}

// CohortFields represents Amplitude cohort metadata fields
// +marmot:metadata
type CohortFields struct {
	CohortID          string   `json:"cohort_id" metadata:"cohort_id" description:"Amplitude cohort ID"`
	ProjectID         string   `json:"project_id" metadata:"project_id" description:"Amplitude project the cohort belongs to"`
	CohortType        string   `json:"cohort_type" metadata:"cohort_type" description:"What the cohort counts, such as UNIQUES"`
	DefinitionSummary string   `json:"definition_summary" metadata:"definition_summary" description:"The cohort's conditions in words: the events and counts it uses and the kinds of property filters, never the values they match"`
	Events            []string `json:"events" metadata:"events" description:"Event types the cohort's conditions use"`
	Published         bool     `json:"published" metadata:"published" description:"Whether other people in the organisation can find the cohort"`
	Owner             string   `json:"owner" metadata:"owner" description:"Name of the cohort's first owner; owners given only as email addresses are left out"`
	Owners            []string `json:"owners" metadata:"owners" description:"The cohort's owners that are not email addresses"`
	CreatedAt         string   `json:"created_at" metadata:"created_at" description:"When the cohort was created"`
}
