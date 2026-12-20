package argo

// WorkflowTemplateFields represents Argo Workflows workflow template metadata fields
// +marmot:metadata
type WorkflowTemplateFields struct {
	Namespace      string   `json:"namespace" metadata:"namespace" description:"Namespace of the template; absent on a cluster workflow template"`
	Entrypoint     string   `json:"entrypoint" metadata:"entrypoint" description:"Template a workflow starts at"`
	Templates      []string `json:"templates" metadata:"templates" description:"Each template in the spec as name (kind), such as main (dag)"`
	Parameters     []string `json:"parameters" metadata:"parameters" description:"Names of the workflow parameters the template declares"`
	ServiceAccount string   `json:"service_account" metadata:"service_account" description:"Service account the workflow's pods run as"`
	CreatedAt      string   `json:"created_at" metadata:"created_at" description:"When the template was created"`
}

// CronWorkflowFields represents Argo Workflows cron workflow metadata fields
// +marmot:metadata
type CronWorkflowFields struct {
	Namespace         string   `json:"namespace" metadata:"namespace" description:"Namespace of the cron workflow"`
	Schedule          string   `json:"schedule" metadata:"schedule" description:"Cron schedules, separated by semicolons"`
	Timezone          string   `json:"timezone" metadata:"timezone" description:"Time zone the schedule is read in"`
	ConcurrencyPolicy string   `json:"concurrency_policy" metadata:"concurrency_policy" description:"Allow, Forbid or Replace: what happens when a run is due while one is running"`
	Suspended         bool     `json:"suspended" metadata:"suspended" description:"Whether the schedule is suspended"`
	Entrypoint        string   `json:"entrypoint" metadata:"entrypoint" description:"Template a workflow starts at, when the spec is inline"`
	WorkflowTemplate  string   `json:"workflow_template" metadata:"workflow_template" description:"Workflow template each run is made from, as namespace/name or a cluster template's name"`
	Templates         []string `json:"templates" metadata:"templates" description:"Each inline template as name (kind)"`
	CreatedAt         string   `json:"created_at" metadata:"created_at" description:"When the cron workflow was created"`
}

// ApplicationFields represents Argo CD application metadata fields
// +marmot:metadata
type ApplicationFields struct {
	Namespace            string   `json:"namespace" metadata:"namespace" description:"Namespace the Application resource lives in"`
	Project              string   `json:"project" metadata:"project" description:"Argo CD project of the application"`
	RepoURL              string   `json:"repo_url" metadata:"repo_url" description:"Repository the application's single source reads"`
	Path                 string   `json:"path" metadata:"path" description:"Path in the repository"`
	Chart                string   `json:"chart" metadata:"chart" description:"Helm chart, for a Helm repository source"`
	TargetRevision       string   `json:"target_revision" metadata:"target_revision" description:"Branch, tag or commit the application tracks"`
	RepoURLs             []string `json:"repo_urls" metadata:"repo_urls" description:"Repositories of an application with several sources"`
	DestinationServer    string   `json:"destination_server" metadata:"destination_server" description:"API server URL of the destination cluster"`
	DestinationName      string   `json:"destination_name" metadata:"destination_name" description:"Name of the destination cluster in Argo CD"`
	DestinationNamespace string   `json:"destination_namespace" metadata:"destination_namespace" description:"Namespace the application deploys into"`
	AutoSync             bool     `json:"auto_sync" metadata:"auto_sync" description:"Whether Argo CD syncs the application automatically"`
	Prune                bool     `json:"prune" metadata:"prune" description:"Whether automatic syncs delete resources removed from Git"`
	SelfHeal             bool     `json:"self_heal" metadata:"self_heal" description:"Whether automatic syncs undo changes made in the cluster"`
	CreatedAt            string   `json:"created_at" metadata:"created_at" description:"When the application was created"`
}

// ProjectFields represents Argo CD project metadata fields
// +marmot:metadata
type ProjectFields struct {
	SourceRepos  []string `json:"source_repos" metadata:"source_repos" description:"Repositories the project's applications may read"`
	Destinations []string `json:"destinations" metadata:"destinations" description:"Clusters and namespaces the project's applications may deploy to, as server and namespace"`
	CreatedAt    string   `json:"created_at" metadata:"created_at" description:"When the project was created"`
}
