package marquez

// NamespaceFields represents Marquez namespace metadata fields
// +marmot:metadata
type NamespaceFields struct {
	Namespace string `json:"namespace" metadata:"namespace" description:"Marquez namespace name"`
	OwnerName string `json:"owner_name" metadata:"owner_name" description:"Owner Marquez records for the namespace"`
}

// DatasetFields represents metadata on a dataset imported from Marquez
// +marmot:metadata
type DatasetFields struct {
	Namespace       string   `json:"namespace" metadata:"namespace" description:"OpenLineage namespace of the dataset"`
	OpenLineageName string   `json:"openlineage_name" metadata:"openlineage_name" description:"OpenLineage name of the dataset"`
	MarquezType     string   `json:"marquez_type" metadata:"marquez_type" description:"Marquez dataset type: DB_TABLE or STREAM"`
	SourceName      string   `json:"source_name" metadata:"source_name" description:"Marquez source the dataset belongs to"`
	PhysicalName    string   `json:"physical_name" metadata:"physical_name" description:"Physical name, when it differs from the name"`
	Owner           string   `json:"owner" metadata:"owner" description:"First owner the ownership facet names"`
	Owners          []string `json:"owners" metadata:"owners" description:"Every owner the ownership facet names"`
	DatasetType     string   `json:"dataset_type" metadata:"dataset_type" description:"Type from the datasetType facet"`
	DatasetSubtype  string   `json:"dataset_subtype" metadata:"dataset_subtype" description:"Subtype from the datasetType facet"`
	StorageLayer    string   `json:"storage_layer" metadata:"storage_layer" description:"Storage layer from the storage facet, such as iceberg"`
	FileFormat      string   `json:"file_format" metadata:"file_format" description:"File format from the storage facet"`
	DataSource      string   `json:"data_source" metadata:"data_source" description:"Data source URI from the dataSource facet, without credentials"`
	DataSourceName  string   `json:"data_source_name" metadata:"data_source_name" description:"Data source name from the dataSource facet"`
	LifecycleState  string   `json:"lifecycle_state" metadata:"lifecycle_state" description:"Last lifecycle change, such as CREATE or OVERWRITE"`
}

// JobFields represents metadata on a job imported from Marquez
// +marmot:metadata
type JobFields struct {
	Namespace         string   `json:"namespace" metadata:"namespace" description:"OpenLineage namespace of the job"`
	JobName           string   `json:"job_name" metadata:"job_name" description:"OpenLineage name of the job"`
	JobType           string   `json:"job_type" metadata:"job_type" description:"Asset type the job is filed as, such as Task or Job"`
	MarquezType       string   `json:"marquez_type" metadata:"marquez_type" description:"Marquez job type: BATCH, STREAM or SERVICE"`
	MarquezName       string   `json:"marquez_name" metadata:"marquez_name" description:"Name Marquez files the job under, when it differs from job_name"`
	ParentJob         string   `json:"parent_job" metadata:"parent_job" description:"Job whose runs start this job's runs"`
	Location          string   `json:"location" metadata:"location" description:"Where the job's code lives"`
	SourceCodeURL     string   `json:"source_code_url" metadata:"source_code_url" description:"URL from the sourceCodeLocation facet"`
	SourceCodeRepoURL string   `json:"source_code_repo_url" metadata:"source_code_repo_url" description:"Repository from the sourceCodeLocation facet"`
	SourceCodePath    string   `json:"source_code_path" metadata:"source_code_path" description:"Path in the repository"`
	SourceCodeVersion string   `json:"source_code_version" metadata:"source_code_version" description:"Commit of the code"`
	SourceCodeBranch  string   `json:"source_code_branch" metadata:"source_code_branch" description:"Branch of the code"`
	SourceCodeTag     string   `json:"source_code_tag" metadata:"source_code_tag" description:"Tag of the code"`
	ProcessingType    string   `json:"processing_type" metadata:"processing_type" description:"BATCH or STREAMING, from the jobType facet"`
	Integration       string   `json:"integration" metadata:"integration" description:"Integration that ran the job, from the jobType facet"`
	SQLDialect        string   `json:"sql_dialect" metadata:"sql_dialect" description:"SQL dialect from the sql facet"`
	Owner             string   `json:"owner" metadata:"owner" description:"First owner the ownership facet names"`
	Owners            []string `json:"owners" metadata:"owners" description:"Every owner the ownership facet names"`
}
