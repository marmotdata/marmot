package datadog

// EntityFields represents Datadog Software Catalog entity metadata fields
// +marmot:metadata
type EntityFields struct {
	EntityRef        string   `json:"entity_ref" metadata:"entity_ref" description:"Software Catalog reference, kind:namespace/name"`
	Kind             string   `json:"kind" metadata:"kind" description:"Software Catalog kind: service, datastore, queue, system or api"`
	Namespace        string   `json:"namespace" metadata:"namespace" description:"Software Catalog namespace"`
	DisplayName      string   `json:"display_name" metadata:"display_name" description:"Display name, when it differs from the name"`
	ComponentType    string   `json:"component_type" metadata:"component_type" description:"The entity's own type, such as web, postgres or kafka"`
	Tier             string   `json:"tier" metadata:"tier" description:"How important the entity is, as its definition says"`
	Lifecycle        string   `json:"lifecycle" metadata:"lifecycle" description:"Lifecycle stage, such as production or experimental"`
	Languages        []string `json:"languages" metadata:"languages" description:"Programming languages of a service"`
	Owner            string   `json:"owner" metadata:"owner" description:"Owning team"`
	Owners           []string `json:"owners" metadata:"owners" description:"Owning team and additional owners"`
	DatadogTags      []string `json:"datadog_tags" metadata:"datadog_tags" description:"Tags set on the entity in Datadog"`
	Contacts         []string `json:"contacts" metadata:"contacts" description:"Contacts from the definition, as type: contact"`
	PagerDutyService string   `json:"pagerduty_service" metadata:"pagerduty_service" description:"PagerDuty service the definition links to"`
}

// TeamFields represents Datadog team metadata fields
// +marmot:metadata
type TeamFields struct {
	TeamID string `json:"team_id" metadata:"team_id" description:"Datadog team ID"`
	Handle string `json:"handle" metadata:"handle" description:"Team handle, which Software Catalog definitions name as owner"`
}

// MonitorFields represents Datadog monitor metadata fields
// +marmot:metadata
type MonitorFields struct {
	MonitorID   int64    `json:"monitor_id" metadata:"monitor_id" description:"Datadog monitor ID"`
	MonitorType string   `json:"monitor_type" metadata:"monitor_type" description:"Monitor type, such as metric alert or log alert"`
	Query       string   `json:"query" metadata:"query" description:"The monitor's query on one line, cut to 1,024 bytes"`
	Priority    int64    `json:"priority" metadata:"priority" description:"Priority from 1 (high) to 5 (low), when set"`
	DatadogTags []string `json:"datadog_tags" metadata:"datadog_tags" description:"Tags set on the monitor in Datadog"`
	Services    []string `json:"services" metadata:"services" description:"Services named by the monitor's service tags"`
	Creator     string   `json:"creator" metadata:"creator" description:"Who created the monitor"`
	Created     string   `json:"created" metadata:"created" description:"When the monitor was created"`
	URL         string   `json:"url" metadata:"url" description:"Monitor URL in Datadog"`
}

// SLOFields represents Datadog service level objective metadata fields
// +marmot:metadata
type SLOFields struct {
	SLOID       string   `json:"slo_id" metadata:"slo_id" description:"Datadog SLO ID"`
	SLOType     string   `json:"slo_type" metadata:"slo_type" description:"SLO type: metric, monitor or time_slice"`
	Target      float64  `json:"target" metadata:"target" description:"Target of the first threshold, in percent"`
	Warning     float64  `json:"warning" metadata:"warning" description:"Warning level of the first threshold, when set"`
	Timeframe   string   `json:"timeframe" metadata:"timeframe" description:"Time window of the first threshold, such as 30d"`
	DatadogTags []string `json:"datadog_tags" metadata:"datadog_tags" description:"Tags set on the SLO in Datadog"`
	Services    []string `json:"services" metadata:"services" description:"Services named by the SLO's service tags"`
	Creator     string   `json:"creator" metadata:"creator" description:"Who created the SLO"`
	Created     string   `json:"created" metadata:"created" description:"When the SLO was created"`
	URL         string   `json:"url" metadata:"url" description:"SLO URL in Datadog"`
}

// DashboardFields represents Datadog dashboard metadata fields
// +marmot:metadata
type DashboardFields struct {
	DashboardID string `json:"dashboard_id" metadata:"dashboard_id" description:"Datadog dashboard ID"`
	Author      string `json:"author" metadata:"author" description:"Handle of the dashboard's author"`
	LayoutType  string `json:"layout_type" metadata:"layout_type" description:"Layout: ordered or free"`
	Created     string `json:"created" metadata:"created" description:"When the dashboard was created"`
	URL         string `json:"url" metadata:"url" description:"Dashboard URL in Datadog"`
}

// NotebookFields represents Datadog notebook metadata fields
// +marmot:metadata
type NotebookFields struct {
	NotebookID   int64  `json:"notebook_id" metadata:"notebook_id" description:"Datadog notebook ID"`
	Author       string `json:"author" metadata:"author" description:"Who wrote the notebook"`
	NotebookType string `json:"notebook_type" metadata:"notebook_type" description:"Notebook type, such as postmortem or runbook"`
	Created      string `json:"created" metadata:"created" description:"When the notebook was created"`
	URL          string `json:"url" metadata:"url" description:"Notebook URL in Datadog"`
}
