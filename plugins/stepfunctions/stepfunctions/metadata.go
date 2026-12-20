package stepfunctions

// StateMachineFields is the metadata a state machine carries.
// +marmot:metadata
type StateMachineFields struct {
	StateMachineArn      string            `json:"state_machine_arn" metadata:"state_machine_arn" description:"The ARN of the state machine"`
	Type                 string            `json:"type" metadata:"type" description:"STANDARD or EXPRESS"`
	Status               string            `json:"status" metadata:"status" description:"ACTIVE, or DELETING while it is being deleted"`
	RoleArn              string            `json:"role_arn" metadata:"role_arn" description:"The IAM role the state machine runs as"`
	CreationDate         string            `json:"creation_date" metadata:"creation_date" description:"When the state machine was created"`
	LoggingLevel         string            `json:"logging_level" metadata:"logging_level" description:"What execution history goes to CloudWatch Logs (ALL, ERROR, FATAL or OFF)"`
	IncludeExecutionData bool              `json:"include_execution_data" metadata:"include_execution_data" description:"Whether logs include execution input and output"`
	TracingEnabled       bool              `json:"tracing_enabled" metadata:"tracing_enabled" description:"Whether X-Ray tracing is on"`
	EncryptionType       string            `json:"encryption_type" metadata:"encryption_type" description:"AWS_OWNED_KEY or CUSTOMER_MANAGED_KMS_KEY"`
	Comment              string            `json:"comment" metadata:"comment" description:"The definition's top-level comment"`
	QueryLanguage        string            `json:"query_language" metadata:"query_language" description:"JSONPath or JSONata"`
	StartAt              string            `json:"start_at" metadata:"start_at" description:"The state an execution starts in"`
	StateCount           int               `json:"state_count" metadata:"state_count" description:"States in the definition, including those inside Parallel and Map states"`
	TaskCount            int               `json:"task_count" metadata:"task_count" description:"Task states in the definition"`
	StateTypes           string            `json:"state_types" metadata:"state_types" description:"How many states of each type the definition has"`
	TaskResources        string            `json:"task_resources" metadata:"task_resources" description:"The resources the Task states call"`
	Tags                 map[string]string `json:"tags" metadata:"tags" description:"AWS resource tags"`
}

// ActivityFields is the metadata an activity carries.
// +marmot:metadata
type ActivityFields struct {
	ActivityArn  string            `json:"activity_arn" metadata:"activity_arn" description:"The ARN of the activity"`
	CreationDate string            `json:"creation_date" metadata:"creation_date" description:"When the activity was created"`
	Tags         map[string]string `json:"tags" metadata:"tags" description:"AWS resource tags"`
}

// RuleFields is the metadata an EventBridge rule carries.
// +marmot:metadata
type RuleFields struct {
	RuleArn            string            `json:"rule_arn" metadata:"rule_arn" description:"The ARN of the rule"`
	EventBus           string            `json:"event_bus" metadata:"event_bus" description:"The event bus the rule is on"`
	State              string            `json:"state" metadata:"state" description:"ENABLED or DISABLED"`
	ScheduleExpression string            `json:"schedule_expression" metadata:"schedule_expression" description:"The rule's schedule, for a scheduled rule"`
	EventPattern       string            `json:"event_pattern" metadata:"event_pattern" description:"The events the rule matches"`
	RoleArn            string            `json:"role_arn" metadata:"role_arn" description:"The IAM role the rule uses to start its targets"`
	ManagedBy          string            `json:"managed_by" metadata:"managed_by" description:"The AWS service that manages the rule, if any"`
	TargetArns         string            `json:"target_arns" metadata:"target_arns" description:"Every target of the rule"`
	TargetCount        int               `json:"target_count" metadata:"target_count" description:"How many targets the rule has"`
	Tags               map[string]string `json:"tags" metadata:"tags" description:"AWS resource tags"`
}

// ScheduleFields is the metadata an EventBridge Scheduler schedule carries.
// +marmot:metadata
type ScheduleFields struct {
	ScheduleArn           string `json:"schedule_arn" metadata:"schedule_arn" description:"The ARN of the schedule"`
	Group                 string `json:"group" metadata:"group" description:"The schedule group"`
	State                 string `json:"state" metadata:"state" description:"ENABLED or DISABLED"`
	TargetArn             string `json:"target_arn" metadata:"target_arn" description:"What the schedule starts"`
	ScheduleExpression    string `json:"schedule_expression" metadata:"schedule_expression" description:"When the schedule runs"`
	Timezone              string `json:"timezone" metadata:"timezone" description:"The time zone of the schedule expression"`
	FlexibleTimeWindow    string `json:"flexible_time_window" metadata:"flexible_time_window" description:"OFF, or FLEXIBLE with the window's length"`
	StartDate             string `json:"start_date" metadata:"start_date" description:"When the schedule starts running"`
	EndDate               string `json:"end_date" metadata:"end_date" description:"When the schedule stops running"`
	ActionAfterCompletion string `json:"action_after_completion" metadata:"action_after_completion" description:"What happens to the schedule after its last run"`
	CreationDate          string `json:"creation_date" metadata:"creation_date" description:"When the schedule was created"`
}
