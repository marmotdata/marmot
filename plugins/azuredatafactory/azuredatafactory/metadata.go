package azuredatafactory

// Asset types.
const (
	factoryType       = "Factory"
	pipelineType      = "Pipeline"
	datasetType       = "Dataset"
	linkedServiceType = "Linked Service"
	dataFlowType      = "Data Flow"
	triggerType       = "Trigger"
)

// FactoryFields represents Azure Data Factory factory metadata fields
// +marmot:metadata
type FactoryFields struct {
	SubscriptionID      string `json:"subscription_id" metadata:"subscription_id" description:"Azure subscription holding the factory"`
	ResourceGroup       string `json:"resource_group" metadata:"resource_group" description:"Resource group holding the factory"`
	Location            string `json:"location" metadata:"location" description:"Azure region of the factory"`
	Version             string `json:"version" metadata:"version" description:"Data Factory version"`
	CreatedAt           string `json:"created_at" metadata:"created_at" description:"When the factory was created"`
	ProvisioningState   string `json:"provisioning_state" metadata:"provisioning_state" description:"Provisioning state, such as Succeeded"`
	RepoType            string `json:"repo_type" metadata:"repo_type" description:"Git integration, FactoryGitHubConfiguration or FactoryVSTSConfiguration"`
	RepoAccount         string `json:"repo_account" metadata:"repo_account" description:"Git account or organisation"`
	RepoProject         string `json:"repo_project" metadata:"repo_project" description:"Azure DevOps project"`
	RepoName            string `json:"repo_name" metadata:"repo_name" description:"Git repository"`
	CollaborationBranch string `json:"collaboration_branch" metadata:"collaboration_branch" description:"Git collaboration branch"`
	RootFolder          string `json:"root_folder" metadata:"root_folder" description:"Folder in the repository holding the factory's resources"`
	URL                 string `json:"url" metadata:"url" description:"Factory in Azure Data Factory Studio"`
}

// PipelineFields represents Azure Data Factory pipeline metadata fields
// +marmot:metadata
type PipelineFields struct {
	Factory       string            `json:"factory" metadata:"factory" description:"Factory holding the pipeline"`
	ResourceGroup string            `json:"resource_group" metadata:"resource_group" description:"Resource group of the factory"`
	Folder        string            `json:"folder" metadata:"folder" description:"Folder the pipeline is in"`
	ActivityCount int               `json:"activity_count" metadata:"activity_count" description:"Number of activities, those inside ForEach, If, Switch and Until included"`
	ActivityTypes []string          `json:"activity_types" metadata:"activity_types" description:"Types of the activities, such as Copy or ExecuteDataFlow"`
	Activities    []string          `json:"activities" metadata:"activities" description:"Names of the top-level activities"`
	Parameters    map[string]string `json:"parameters" metadata:"parameters" description:"Parameters the pipeline declares, with their types"`
	Concurrency   int               `json:"concurrency" metadata:"concurrency" description:"Most runs of the pipeline allowed at once"`
	Annotations   []string          `json:"annotations" metadata:"annotations" description:"Annotations on the pipeline"`
	URL           string            `json:"url" metadata:"url" description:"Pipeline in Azure Data Factory Studio"`
}

// DatasetFields represents Azure Data Factory dataset metadata fields
// +marmot:metadata
type DatasetFields struct {
	Factory           string            `json:"factory" metadata:"factory" description:"Factory holding the dataset"`
	ResourceGroup     string            `json:"resource_group" metadata:"resource_group" description:"Resource group of the factory"`
	DatasetType       string            `json:"dataset_type" metadata:"dataset_type" description:"Dataset type, such as AzureSqlTable or DelimitedText"`
	LinkedService     string            `json:"linked_service" metadata:"linked_service" description:"Linked service the dataset reads through"`
	LinkedServiceType string            `json:"linked_service_type" metadata:"linked_service_type" description:"Type of that linked service"`
	Table             string            `json:"table" metadata:"table" description:"Table the dataset names, when it is literal or a parameter with a default"`
	Location          string            `json:"location" metadata:"location" description:"Container or bucket, folder and file the dataset names, when they are literal or parameters with defaults"`
	Parameters        map[string]string `json:"parameters" metadata:"parameters" description:"Parameters the dataset declares, with their types"`
	Folder            string            `json:"folder" metadata:"folder" description:"Folder the dataset is in"`
	Annotations       []string          `json:"annotations" metadata:"annotations" description:"Annotations on the dataset"`
}

// LinkedServiceFields represents Azure Data Factory linked service metadata fields
// +marmot:metadata
type LinkedServiceFields struct {
	Factory             string   `json:"factory" metadata:"factory" description:"Factory holding the linked service"`
	ResourceGroup       string   `json:"resource_group" metadata:"resource_group" description:"Resource group of the factory"`
	LinkedServiceType   string   `json:"linked_service_type" metadata:"linked_service_type" description:"Linked service type, such as AzureSqlDatabase or Snowflake"`
	IntegrationRuntime  string   `json:"integration_runtime" metadata:"integration_runtime" description:"Integration runtime it connects through"`
	Server              string   `json:"server" metadata:"server" description:"Server or host it connects to"`
	Port                string   `json:"port" metadata:"port" description:"Port it connects to"`
	Database            string   `json:"database" metadata:"database" description:"Database it connects to"`
	URL                 string   `json:"url" metadata:"url" description:"Endpoint URL it connects to"`
	AccountIdentifier   string   `json:"account_identifier" metadata:"account_identifier" description:"Snowflake account identifier"`
	Warehouse           string   `json:"warehouse" metadata:"warehouse" description:"Snowflake warehouse"`
	Domain              string   `json:"domain" metadata:"domain" description:"Databricks workspace URL"`
	WorkspaceResourceID string   `json:"workspace_resource_id" metadata:"workspace_resource_id" description:"Databricks workspace resource ID"`
	ProjectID           string   `json:"project_id" metadata:"project_id" description:"Google Cloud project"`
	AccountKind         string   `json:"account_kind" metadata:"account_kind" description:"Storage account kind"`
	AuthenticationType  string   `json:"authentication_type" metadata:"authentication_type" description:"How it authenticates, never with the credential itself"`
	Annotations         []string `json:"annotations" metadata:"annotations" description:"Annotations on the linked service"`
}

// DataFlowFields represents Azure Data Factory data flow metadata fields
// +marmot:metadata
type DataFlowFields struct {
	Factory         string   `json:"factory" metadata:"factory" description:"Factory holding the data flow"`
	ResourceGroup   string   `json:"resource_group" metadata:"resource_group" description:"Resource group of the factory"`
	DataFlowType    string   `json:"data_flow_type" metadata:"data_flow_type" description:"MappingDataFlow, Flowlet or WranglingDataFlow"`
	Sources         []string `json:"sources" metadata:"sources" description:"Names of the data flow's sources"`
	Sinks           []string `json:"sinks" metadata:"sinks" description:"Names of the data flow's sinks"`
	Transformations []string `json:"transformations" metadata:"transformations" description:"Names of the transformations between them"`
	Folder          string   `json:"folder" metadata:"folder" description:"Folder the data flow is in"`
	Annotations     []string `json:"annotations" metadata:"annotations" description:"Annotations on the data flow"`
}

// TriggerFields represents Azure Data Factory trigger metadata fields
// +marmot:metadata
type TriggerFields struct {
	Factory       string   `json:"factory" metadata:"factory" description:"Factory holding the trigger"`
	ResourceGroup string   `json:"resource_group" metadata:"resource_group" description:"Resource group of the factory"`
	TriggerType   string   `json:"trigger_type" metadata:"trigger_type" description:"Trigger type, such as ScheduleTrigger or BlobEventsTrigger"`
	RuntimeState  string   `json:"runtime_state" metadata:"runtime_state" description:"Started, Stopped or Disabled"`
	Pipelines     []string `json:"pipelines" metadata:"pipelines" description:"Pipelines the trigger runs"`
	Frequency     string   `json:"frequency" metadata:"frequency" description:"How often a schedule or tumbling window trigger fires, such as Day"`
	Interval      int      `json:"interval" metadata:"interval" description:"Number of frequency units between firings"`
	TimeZone      string   `json:"time_zone" metadata:"time_zone" description:"Time zone of a schedule"`
	Annotations   []string `json:"annotations" metadata:"annotations" description:"Annotations on the trigger"`
}
