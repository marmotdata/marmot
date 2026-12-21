package mixpanel

// ProjectFields represents Mixpanel project metadata fields
// +marmot:metadata
type ProjectFields struct {
	ProjectID   int64  `json:"project_id" metadata:"project_id" description:"Mixpanel project ID"`
	Region      string `json:"region" metadata:"region" description:"Data residency of the project: us, eu or in"`
	WorkspaceID int64  `json:"workspace_id" metadata:"workspace_id" description:"Workspace that saved funnels and cohorts were read from, when the pipeline names one"`
}

// EventTypeFields represents Mixpanel Lexicon event metadata fields
// +marmot:metadata
type EventTypeFields struct {
	ProjectID   int64    `json:"project_id" metadata:"project_id" description:"Mixpanel project the event is sent to"`
	EventName   string   `json:"event_name" metadata:"event_name" description:"Event name as it is sent, such as Added To Cart"`
	DisplayName string   `json:"display_name" metadata:"display_name" description:"Name Mixpanel shows for the event in place of its sent name"`
	Hidden      bool     `json:"hidden" metadata:"hidden" description:"Whether the event is hidden in Mixpanel's interface"`
	Dropped     bool     `json:"dropped" metadata:"dropped" description:"Whether Mixpanel drops the event when it is received"`
	Owners      []string `json:"owners" metadata:"owners" description:"Teams Lexicon names as responsible for the event"`
}

// ProfilePropertiesFields represents metadata on a project's profile property schema
// +marmot:metadata
type ProfilePropertiesFields struct {
	ProjectID int64 `json:"project_id" metadata:"project_id" description:"Mixpanel project the profile properties belong to"`
}

// ReportFields represents Mixpanel saved report metadata fields
// +marmot:metadata
type ReportFields struct {
	ReportID   int64  `json:"report_id" metadata:"report_id" description:"Mixpanel ID of the saved report"`
	ProjectID  int64  `json:"project_id" metadata:"project_id" description:"Mixpanel project the report belongs to"`
	ReportType string `json:"report_type" metadata:"report_type" description:"Kind of report; funnel is the only kind Mixpanel's API lists"`
}

// CohortFields represents Mixpanel cohort metadata fields
// +marmot:metadata
type CohortFields struct {
	CohortID  int64  `json:"cohort_id" metadata:"cohort_id" description:"Mixpanel cohort ID"`
	ProjectID int64  `json:"project_id" metadata:"project_id" description:"Mixpanel project the cohort belongs to"`
	Visible   bool   `json:"visible" metadata:"visible" description:"Whether the cohort is visible in Mixpanel's cohort list"`
	CreatedAt string `json:"created_at" metadata:"created_at" description:"When the cohort was created"`
}
