package kestra

// NamespaceFields represents Kestra namespace metadata fields
// +marmot:metadata
type NamespaceFields struct {
	Namespace string `json:"namespace" metadata:"namespace" description:"Kestra namespace"`
	FlowCount int    `json:"flow_count" metadata:"flow_count" description:"Number of flows catalogued in the namespace"`
}

// FlowFields represents Kestra flow metadata fields
// +marmot:metadata
type FlowFields struct {
	Namespace string            `json:"namespace" metadata:"namespace" description:"Namespace the flow belongs to"`
	FlowID    string            `json:"flow_id" metadata:"flow_id" description:"Flow ID, unique within its namespace"`
	Revision  int               `json:"revision" metadata:"revision" description:"Current revision of the flow; Kestra adds one on every change"`
	Disabled  bool              `json:"disabled" metadata:"disabled" description:"Whether the flow is disabled, so its triggers start no executions"`
	Updated   string            `json:"updated" metadata:"updated" description:"When the current revision was saved"`
	Labels    map[string]string `json:"labels" metadata:"labels" description:"Labels set on the flow"`
	Inputs    []map[string]any  `json:"inputs" metadata:"inputs" description:"Inputs the flow declares, with their type and whether they are required"`
	Tasks     []string          `json:"tasks" metadata:"tasks" description:"IDs of the flow's tasks, nested ones included, in the order they are declared"`
	TaskTypes []string          `json:"task_types" metadata:"task_types" description:"Task types the flow uses"`
	Triggers  []string          `json:"triggers" metadata:"triggers" description:"IDs of the flow's triggers"`
	Schedules []string          `json:"schedules" metadata:"schedules" description:"Cron expressions of the flow's enabled schedule triggers"`
	URL       string            `json:"url" metadata:"url" description:"Link to the flow in the Kestra UI"`
}
