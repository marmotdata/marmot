package jenkins

// JobFields represents Jenkins job metadata fields
// +marmot:metadata
type JobFields struct {
	FullName        string           `json:"full_name" metadata:"full_name" description:"Full name of the job, with its folders"`
	JobKind         string           `json:"job_kind" metadata:"job_kind" description:"Kind of job: freestyle, pipeline, matrix or other"`
	JobClass        string           `json:"job_class" metadata:"job_class" description:"Jenkins class of the job"`
	Disabled        bool             `json:"disabled" metadata:"disabled" description:"Whether the job is disabled"`
	Buildable       bool             `json:"buildable" metadata:"buildable" description:"Whether the job can be built"`
	ConcurrentBuild bool             `json:"concurrent_build" metadata:"concurrent_build" description:"Whether builds may run at the same time"`
	LabelExpression string           `json:"label_expression" metadata:"label_expression" description:"Label expression choosing the agents the job runs on"`
	Parameters      []map[string]any `json:"parameters" metadata:"parameters" description:"Build parameters with their types, choices and defaults; secret defaults are left out"`
	Schedule        string           `json:"schedule" metadata:"schedule" description:"Cron spec of the job's timer trigger"`
	PollSchedule    string           `json:"poll_schedule" metadata:"poll_schedule" description:"Cron spec of the job's SCM polling trigger"`
	SCMType         string           `json:"scm_type" metadata:"scm_type" description:"Source control the job builds from: git, github or gitlab"`
	RepositoryURLs  []string         `json:"repository_urls" metadata:"repository_urls" description:"Repositories the job builds from, without credentials"`
	Branches        []string         `json:"branches" metadata:"branches" description:"Branch specs the job builds"`
	ScriptPath      string           `json:"script_path" metadata:"script_path" description:"Path of the Jenkinsfile in the repository"`
	LastBuildResult string           `json:"last_build_result" metadata:"last_build_result" description:"Result of the last completed build: SUCCESS, UNSTABLE, FAILURE, NOT_BUILT or ABORTED"`
}

// FolderFields represents Jenkins folder metadata fields
// +marmot:metadata
type FolderFields struct {
	FullName       string   `json:"full_name" metadata:"full_name" description:"Full name of the folder, with its parents"`
	JobKind        string   `json:"job_kind" metadata:"job_kind" description:"Kind of folder: folder, multibranch or organization_folder"`
	JobClass       string   `json:"job_class" metadata:"job_class" description:"Jenkins class of the folder"`
	SCMType        string   `json:"scm_type" metadata:"scm_type" description:"Source control a multibranch project or organisation folder scans"`
	SCMOwner       string   `json:"scm_owner" metadata:"scm_owner" description:"Account or group an organisation folder scans"`
	RepositoryURLs []string `json:"repository_urls" metadata:"repository_urls" description:"Repositories a multibranch project builds, without credentials"`
	ScriptPath     string   `json:"script_path" metadata:"script_path" description:"Path of the Jenkinsfile in each branch"`
}

// ViewFields represents Jenkins view metadata fields
// +marmot:metadata
type ViewFields struct {
	ViewClass string   `json:"view_class" metadata:"view_class" description:"Jenkins class of the view"`
	Jobs      []string `json:"jobs" metadata:"jobs" description:"Full names of the jobs the view lists"`
}

// NodeFields represents Jenkins node metadata fields
// +marmot:metadata
type NodeFields struct {
	NodeKind     string   `json:"node_kind" metadata:"node_kind" description:"built_in for the controller's own node, agent for any other"`
	NodeClass    string   `json:"node_class" metadata:"node_class" description:"Jenkins class of the node"`
	Labels       []string `json:"labels" metadata:"labels" description:"Labels assigned to the node, apart from its own name"`
	NumExecutors int      `json:"num_executors" metadata:"num_executors" description:"Number of executors on the node"`
}
