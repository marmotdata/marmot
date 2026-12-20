package pagerduty

// ServiceFields represents PagerDuty service metadata fields
// +marmot:metadata
type ServiceFields struct {
	ServiceID              string   `json:"service_id" metadata:"service_id" description:"PagerDuty service ID"`
	URL                    string   `json:"url" metadata:"url" description:"Service URL in PagerDuty"`
	Enabled                bool     `json:"enabled" metadata:"enabled" description:"Whether the service is enabled; a disabled service opens no incidents"`
	EscalationPolicy       string   `json:"escalation_policy" metadata:"escalation_policy" description:"Escalation policy that pages people for the service's incidents"`
	EscalationPolicyID     string   `json:"escalation_policy_id" metadata:"escalation_policy_id" description:"ID of the escalation policy"`
	Teams                  []string `json:"teams" metadata:"teams" description:"Teams the service belongs to"`
	Owner                  string   `json:"owner" metadata:"owner" description:"Owner: the service's team, when it has one"`
	Owners                 []string `json:"owners" metadata:"owners" description:"Owners: the service's teams"`
	Urgency                string   `json:"urgency" metadata:"urgency" description:"Urgency of new incidents: high, low, severity_based or use_support_hours"`
	AlertCreation          string   `json:"alert_creation" metadata:"alert_creation" description:"Whether events open incidents directly or alerts grouped into incidents"`
	AcknowledgementTimeout int      `json:"acknowledgement_timeout" metadata:"acknowledgement_timeout" description:"Seconds after which an acknowledged incident is triggered again, when set"`
	AutoResolveTimeout     int      `json:"auto_resolve_timeout" metadata:"auto_resolve_timeout" description:"Seconds after which an open incident is resolved, when set"`
	CreatedAt              string   `json:"created_at" metadata:"created_at" description:"When the service was created"`
}

// BusinessServiceFields represents PagerDuty business service metadata fields
// +marmot:metadata
type BusinessServiceFields struct {
	BusinessServiceID string   `json:"business_service_id" metadata:"business_service_id" description:"PagerDuty business service ID"`
	URL               string   `json:"url" metadata:"url" description:"Business service URL in PagerDuty"`
	PointOfContact    string   `json:"point_of_contact" metadata:"point_of_contact" description:"Who to contact about the business service"`
	Team              string   `json:"team" metadata:"team" description:"Team that owns the business service"`
	Owner             string   `json:"owner" metadata:"owner" description:"Owner: the business service's team"`
	Owners            []string `json:"owners" metadata:"owners" description:"Owners: the business service's team"`
}

// TeamFields represents PagerDuty team metadata fields
// +marmot:metadata
type TeamFields struct {
	TeamID string `json:"team_id" metadata:"team_id" description:"PagerDuty team ID"`
	URL    string `json:"url" metadata:"url" description:"Team URL in PagerDuty"`
}

// EscalationPolicyFields represents PagerDuty escalation policy metadata fields
// +marmot:metadata
type EscalationPolicyFields struct {
	EscalationPolicyID string   `json:"escalation_policy_id" metadata:"escalation_policy_id" description:"PagerDuty escalation policy ID"`
	URL                string   `json:"url" metadata:"url" description:"Escalation policy URL in PagerDuty"`
	NumLoops           int      `json:"num_loops" metadata:"num_loops" description:"How many times the policy repeats after its last level"`
	Levels             int      `json:"levels" metadata:"levels" description:"Number of escalation levels"`
	Targets            []string `json:"targets" metadata:"targets" description:"Users and schedules the policy pages, in level order"`
	Teams              []string `json:"teams" metadata:"teams" description:"Teams the policy belongs to"`
	Owner              string   `json:"owner" metadata:"owner" description:"Owner: the policy's team, when it has one"`
	Owners             []string `json:"owners" metadata:"owners" description:"Owners: the policy's teams"`
}

// ScheduleFields represents PagerDuty schedule metadata fields
// +marmot:metadata
type ScheduleFields struct {
	ScheduleID         string   `json:"schedule_id" metadata:"schedule_id" description:"PagerDuty schedule ID"`
	URL                string   `json:"url" metadata:"url" description:"Schedule URL in PagerDuty"`
	TimeZone           string   `json:"time_zone" metadata:"time_zone" description:"Time zone the schedule is written in"`
	Members            []string `json:"members" metadata:"members" description:"Users in the schedule's rotations"`
	EscalationPolicies []string `json:"escalation_policies" metadata:"escalation_policies" description:"Escalation policies that page the schedule"`
	Teams              []string `json:"teams" metadata:"teams" description:"Teams the schedule belongs to"`
	Owner              string   `json:"owner" metadata:"owner" description:"Owner: the schedule's team, when it has one"`
	Owners             []string `json:"owners" metadata:"owners" description:"Owners: the schedule's teams"`
}

// IntegrationFields represents PagerDuty integration metadata fields
// +marmot:metadata
type IntegrationFields struct {
	IntegrationID   string `json:"integration_id" metadata:"integration_id" description:"PagerDuty integration ID"`
	ServiceID       string `json:"service_id" metadata:"service_id" description:"ID of the service the integration sends events to"`
	Service         string `json:"service" metadata:"service" description:"Service the integration sends events to"`
	IntegrationType string `json:"integration_type" metadata:"integration_type" description:"Kind of integration, such as events_api_v2_inbound_integration"`
	Vendor          string `json:"vendor" metadata:"vendor" description:"Tool the integration receives events from, when it names one"`
	URL             string `json:"url" metadata:"url" description:"Integration URL in PagerDuty"`
	CreatedAt       string `json:"created_at" metadata:"created_at" description:"When the integration was created"`
}
