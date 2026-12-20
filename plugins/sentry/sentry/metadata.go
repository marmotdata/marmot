package sentry

// OrganizationFields represents Sentry organization metadata fields
// +marmot:metadata
type OrganizationFields struct {
	OrganizationID string `json:"organization_id" metadata:"organization_id" description:"Sentry organization ID"`
	Slug           string `json:"slug" metadata:"slug" description:"Organization slug, used in every API path"`
	URL            string `json:"url" metadata:"url" description:"Organization URL in Sentry"`
	CreatedAt      string `json:"created_at" metadata:"created_at" description:"When the organization was created"`
}

// TeamFields represents Sentry team metadata fields
// +marmot:metadata
type TeamFields struct {
	TeamID       string `json:"team_id" metadata:"team_id" description:"Sentry team ID"`
	Slug         string `json:"slug" metadata:"slug" description:"Team slug"`
	Organization string `json:"organization" metadata:"organization" description:"Slug of the organization the team belongs to"`
	CreatedAt    string `json:"created_at" metadata:"created_at" description:"When the team was created"`
}

// ProjectFields represents Sentry project metadata fields
// +marmot:metadata
type ProjectFields struct {
	ProjectID    string   `json:"project_id" metadata:"project_id" description:"Sentry project ID"`
	Slug         string   `json:"slug" metadata:"slug" description:"Project slug"`
	Organization string   `json:"organization" metadata:"organization" description:"Slug of the organization the project belongs to"`
	Platform     string   `json:"platform" metadata:"platform" description:"Platform the project's SDK reports, such as python-django"`
	URL          string   `json:"url" metadata:"url" description:"Project URL in Sentry"`
	CreatedAt    string   `json:"created_at" metadata:"created_at" description:"When the project was created"`
	Teams        []string `json:"teams" metadata:"teams" description:"Slugs of the teams that own the project"`
	Owner        string   `json:"owner" metadata:"owner" description:"Owner: the project's team, when it has exactly one"`
	Owners       []string `json:"owners" metadata:"owners" description:"Owners: the project's teams"`
	Environments []string `json:"environments" metadata:"environments" description:"Environments the project has received events from"`
	Repositories []string `json:"repositories" metadata:"repositories" description:"Repositories the project's code mappings point at"`
	CodeMappings []string `json:"code_mappings" metadata:"code_mappings" description:"Code mappings, as repository@branch: stack root -> source root"`
}

// CronMonitorFields represents Sentry cron monitor metadata fields
// +marmot:metadata
type CronMonitorFields struct {
	MonitorID             string `json:"monitor_id" metadata:"monitor_id" description:"Sentry monitor ID"`
	Slug                  string `json:"slug" metadata:"slug" description:"Monitor slug, which check-ins name"`
	Organization          string `json:"organization" metadata:"organization" description:"Slug of the organization the monitor belongs to"`
	Project               string `json:"project" metadata:"project" description:"Slug of the project whose issues the monitor opens"`
	Enabled               bool   `json:"enabled" metadata:"enabled" description:"Whether the monitor accepts check-ins"`
	Muted                 bool   `json:"muted" metadata:"muted" description:"Whether the monitor's incidents are muted in every environment"`
	ScheduleType          string `json:"schedule_type" metadata:"schedule_type" description:"crontab or interval"`
	Schedule              string `json:"schedule" metadata:"schedule" description:"Crontab expression, or the interval such as 1 day"`
	Timezone              string `json:"timezone" metadata:"timezone" description:"Time zone the schedule is evaluated in"`
	CheckinMargin         int    `json:"checkin_margin" metadata:"checkin_margin" description:"Minutes after the expected time before a check-in counts as missed"`
	MaxRuntime            int    `json:"max_runtime" metadata:"max_runtime" description:"Minutes a check-in may stay in progress before it counts as failed"`
	FailureIssueThreshold int    `json:"failure_issue_threshold" metadata:"failure_issue_threshold" description:"Consecutive missed or failed check-ins before an issue opens"`
	RecoveryThreshold     int    `json:"recovery_threshold" metadata:"recovery_threshold" description:"Consecutive good check-ins before the issue resolves"`
	Owner                 string `json:"owner" metadata:"owner" description:"Team or user that owns the monitor"`
	CreatedAt             string `json:"created_at" metadata:"created_at" description:"When the monitor was created"`
}

// AlertFields represents Sentry alert metadata fields
// +marmot:metadata
type AlertFields struct {
	AlertID      string   `json:"alert_id" metadata:"alert_id" description:"Sentry alert (workflow) ID"`
	Organization string   `json:"organization" metadata:"organization" description:"Slug of the organization the alert belongs to"`
	Enabled      bool     `json:"enabled" metadata:"enabled" description:"Whether the alert is switched on"`
	Environment  string   `json:"environment" metadata:"environment" description:"Environment the alert is limited to, when it is"`
	Frequency    int      `json:"frequency" metadata:"frequency" description:"Minutes the alert waits before acting again on the same issue"`
	Triggers     []string `json:"triggers" metadata:"triggers" description:"Kinds of condition that start the alert"`
	Conditions   []string `json:"conditions" metadata:"conditions" description:"Kinds of filter condition the alert checks"`
	Actions      []string `json:"actions" metadata:"actions" description:"Kinds of action the alert takes, such as email or slack"`
	Projects     []string `json:"projects" metadata:"projects" description:"Slugs of the projects whose monitors the alert listens to"`
	Owner        string   `json:"owner" metadata:"owner" description:"Team or user that owns the alert"`
	CreatedAt    string   `json:"created_at" metadata:"created_at" description:"When the alert was created"`
}
