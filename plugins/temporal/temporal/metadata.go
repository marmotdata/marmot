package temporal

// NamespaceFields represents Temporal namespace metadata fields
// +marmot:metadata
type NamespaceFields struct {
	NamespaceID        string `json:"namespace_id" metadata:"namespace_id" description:"ID the server gave the namespace"`
	State              string `json:"state" metadata:"state" description:"Namespace state: registered, deprecated or deleted"`
	Retention          string `json:"retention" metadata:"retention" description:"How long closed workflow executions are kept, such as 7d"`
	OwnerEmail         string `json:"owner_email" metadata:"owner_email" description:"Email address the namespace names as its owner, when set"`
	HistoryArchival    string `json:"history_archival" metadata:"history_archival" description:"Whether workflow histories are archived: enabled or disabled"`
	VisibilityArchival string `json:"visibility_archival" metadata:"visibility_archival" description:"Whether visibility records are archived: enabled or disabled"`
	Global             bool   `json:"global" metadata:"global" description:"Whether the namespace is replicated across clusters"`
}

// ScheduleFields represents Temporal schedule metadata fields
// +marmot:metadata
type ScheduleFields struct {
	Namespace        string   `json:"namespace" metadata:"namespace" description:"Namespace the schedule belongs to"`
	ScheduleID       string   `json:"schedule_id" metadata:"schedule_id" description:"Schedule ID"`
	WorkflowType     string   `json:"workflow_type" metadata:"workflow_type" description:"Workflow type the schedule starts"`
	WorkflowID       string   `json:"workflow_id" metadata:"workflow_id" description:"Workflow ID the schedule starts executions with, before Temporal adds the time"`
	TaskQueue        string   `json:"task_queue" metadata:"task_queue" description:"Task queue the started workflows run on"`
	Spec             []string `json:"spec" metadata:"spec" description:"When the schedule fires: calendars as cron-style fields, intervals as every <duration>"`
	Exclude          []string `json:"exclude" metadata:"exclude" description:"Calendars the schedule skips, as cron-style fields"`
	TimeZone         string   `json:"time_zone" metadata:"time_zone" description:"Time zone the calendars are read in, when not UTC"`
	StartTime        string   `json:"start_time" metadata:"start_time" description:"Time before which the schedule does not fire, when set"`
	EndTime          string   `json:"end_time" metadata:"end_time" description:"Time after which the schedule does not fire, when set"`
	Jitter           string   `json:"jitter" metadata:"jitter" description:"Random delay added to each action, when set"`
	Paused           bool     `json:"paused" metadata:"paused" description:"Whether the schedule is paused"`
	Notes            string   `json:"notes" metadata:"notes" description:"Notes on the schedule's state, such as why it was paused"`
	OverlapPolicy    string   `json:"overlap_policy" metadata:"overlap_policy" description:"What happens when an action is due while the last one still runs, such as skip or buffer_one"`
	CatchupWindow    string   `json:"catchup_window" metadata:"catchup_window" description:"How late a missed action may still start after an outage"`
	PauseOnFailure   bool     `json:"pause_on_failure" metadata:"pause_on_failure" description:"Whether a failed workflow pauses the schedule"`
	RemainingActions int64    `json:"remaining_actions" metadata:"remaining_actions" description:"Actions left before the schedule stops, when limited"`
	CreatedAt        string   `json:"created_at" metadata:"created_at" description:"When the schedule was created"`
}

// WorkflowFields represents Temporal workflow type metadata fields
// +marmot:metadata
type WorkflowFields struct {
	Namespace    string   `json:"namespace" metadata:"namespace" description:"Namespace the workflow type runs in"`
	WorkflowType string   `json:"workflow_type" metadata:"workflow_type" description:"Workflow type name"`
	TaskQueues   []string `json:"task_queues" metadata:"task_queues" description:"Task queues its recent executions and schedules use"`
}

// TaskQueueFields represents Temporal task queue metadata fields
// +marmot:metadata
type TaskQueueFields struct {
	Namespace string `json:"namespace" metadata:"namespace" description:"Namespace the task queue belongs to"`
	TaskQueue string `json:"task_queue" metadata:"task_queue" description:"Task queue name"`
}

// NexusEndpointFields represents Temporal Nexus endpoint metadata fields
// +marmot:metadata
type NexusEndpointFields struct {
	EndpointID      string `json:"endpoint_id" metadata:"endpoint_id" description:"ID the server gave the endpoint"`
	TargetNamespace string `json:"target_namespace" metadata:"target_namespace" description:"Namespace the endpoint routes requests to, for a worker target"`
	TargetTaskQueue string `json:"target_task_queue" metadata:"target_task_queue" description:"Task queue the endpoint routes requests to, for a worker target"`
	TargetURL       string `json:"target_url" metadata:"target_url" description:"URL the endpoint forwards requests to, for an external target"`
}
