package servicenow

// CIFields represents the metadata every ServiceNow CI carries
// +marmot:metadata
type CIFields struct {
	SysID          string   `json:"sys_id" metadata:"sys_id" description:"sys_id of the CI"`
	Class          string   `json:"class" metadata:"class" description:"CMDB class of the CI, such as cmdb_ci_linux_server"`
	URL            string   `json:"url" metadata:"url" description:"The CI's record in ServiceNow"`
	SupportGroup   string   `json:"support_group" metadata:"support_group" description:"Assignment group that supports the CI"`
	ManagedByGroup string   `json:"managed_by_group" metadata:"managed_by_group" description:"Assignment group that manages the CI"`
	Owner          string   `json:"owner" metadata:"owner" description:"Owner: the support group, else the managing group"`
	Owners         []string `json:"owners" metadata:"owners" description:"Owners: the support and managing groups"`
}

// BusinessApplicationFields represents ServiceNow business application metadata fields
// +marmot:metadata
type BusinessApplicationFields struct {
	SysID               string   `json:"sys_id" metadata:"sys_id" description:"sys_id of the CI"`
	Class               string   `json:"class" metadata:"class" description:"CMDB class of the CI, such as cmdb_ci_linux_server"`
	URL                 string   `json:"url" metadata:"url" description:"The CI's record in ServiceNow"`
	SupportGroup        string   `json:"support_group" metadata:"support_group" description:"Assignment group that supports the CI"`
	ManagedByGroup      string   `json:"managed_by_group" metadata:"managed_by_group" description:"Assignment group that manages the CI"`
	Owner               string   `json:"owner" metadata:"owner" description:"Owner: the support group, else the managing group"`
	Owners              []string `json:"owners" metadata:"owners" description:"Owners: the support and managing groups"`
	Number              string   `json:"number" metadata:"number" description:"Business application number, such as APM0001001"`
	BusinessCriticality string   `json:"business_criticality" metadata:"business_criticality" description:"How critical the application is to the business"`
	ArchitectureType    string   `json:"architecture_type" metadata:"architecture_type" description:"Architecture of the application, such as Web based"`
}

// ApplicationServiceFields represents ServiceNow application service metadata fields
// +marmot:metadata
type ApplicationServiceFields struct {
	SysID               string   `json:"sys_id" metadata:"sys_id" description:"sys_id of the CI"`
	Class               string   `json:"class" metadata:"class" description:"CMDB class of the CI, such as cmdb_ci_linux_server"`
	URL                 string   `json:"url" metadata:"url" description:"The CI's record in ServiceNow"`
	SupportGroup        string   `json:"support_group" metadata:"support_group" description:"Assignment group that supports the CI"`
	ManagedByGroup      string   `json:"managed_by_group" metadata:"managed_by_group" description:"Assignment group that manages the CI"`
	Owner               string   `json:"owner" metadata:"owner" description:"Owner: the support group, else the managing group"`
	Owners              []string `json:"owners" metadata:"owners" description:"Owners: the support and managing groups"`
	BusinessCriticality string   `json:"business_criticality" metadata:"business_criticality" description:"How critical the service is to the business"`
	Environment         string   `json:"environment" metadata:"environment" description:"Environment the service runs in, such as Production"`
	Version             string   `json:"version" metadata:"version" description:"Version of the service"`
}

// ServiceOfferingFields represents ServiceNow service offering metadata fields
// +marmot:metadata
type ServiceOfferingFields struct {
	SysID               string   `json:"sys_id" metadata:"sys_id" description:"sys_id of the CI"`
	Class               string   `json:"class" metadata:"class" description:"CMDB class of the CI, such as cmdb_ci_linux_server"`
	URL                 string   `json:"url" metadata:"url" description:"The CI's record in ServiceNow"`
	SupportGroup        string   `json:"support_group" metadata:"support_group" description:"Assignment group that supports the CI"`
	ManagedByGroup      string   `json:"managed_by_group" metadata:"managed_by_group" description:"Assignment group that manages the CI"`
	Owner               string   `json:"owner" metadata:"owner" description:"Owner: the support group, else the managing group"`
	Owners              []string `json:"owners" metadata:"owners" description:"Owners: the support and managing groups"`
	Number              string   `json:"number" metadata:"number" description:"Service offering number"`
	ParentService       string   `json:"parent_service" metadata:"parent_service" description:"Service the offering is a level of"`
	BusinessCriticality string   `json:"business_criticality" metadata:"business_criticality" description:"How critical the offering is to the business"`
}

// DatabaseFields represents ServiceNow database instance and catalog metadata fields
// +marmot:metadata
type DatabaseFields struct {
	SysID          string   `json:"sys_id" metadata:"sys_id" description:"sys_id of the CI"`
	Class          string   `json:"class" metadata:"class" description:"CMDB class of the CI, such as cmdb_ci_linux_server"`
	URL            string   `json:"url" metadata:"url" description:"The CI's record in ServiceNow"`
	SupportGroup   string   `json:"support_group" metadata:"support_group" description:"Assignment group that supports the CI"`
	ManagedByGroup string   `json:"managed_by_group" metadata:"managed_by_group" description:"Assignment group that manages the CI"`
	Owner          string   `json:"owner" metadata:"owner" description:"Owner: the support group, else the managing group"`
	Owners         []string `json:"owners" metadata:"owners" description:"Owners: the support and managing groups"`
	Version        string   `json:"version" metadata:"version" description:"Database engine version"`
	TCPPort        string   `json:"tcp_port" metadata:"tcp_port" description:"Port the instance listens on"`
	FQDN           string   `json:"fqdn" metadata:"fqdn" description:"Fully qualified domain name of the CI"`
	IPAddress      string   `json:"ip_address" metadata:"ip_address" description:"IP address of the CI"`
}

// ServerFields represents ServiceNow server metadata fields
// +marmot:metadata
type ServerFields struct {
	SysID          string   `json:"sys_id" metadata:"sys_id" description:"sys_id of the CI"`
	Class          string   `json:"class" metadata:"class" description:"CMDB class of the CI, such as cmdb_ci_linux_server"`
	URL            string   `json:"url" metadata:"url" description:"The CI's record in ServiceNow"`
	SupportGroup   string   `json:"support_group" metadata:"support_group" description:"Assignment group that supports the CI"`
	ManagedByGroup string   `json:"managed_by_group" metadata:"managed_by_group" description:"Assignment group that manages the CI"`
	Owner          string   `json:"owner" metadata:"owner" description:"Owner: the support group, else the managing group"`
	Owners         []string `json:"owners" metadata:"owners" description:"Owners: the support and managing groups"`
	OS             string   `json:"os" metadata:"os" description:"Operating system"`
	OSVersion      string   `json:"os_version" metadata:"os_version" description:"Operating system version"`
	FQDN           string   `json:"fqdn" metadata:"fqdn" description:"Fully qualified domain name of the server"`
	IPAddress      string   `json:"ip_address" metadata:"ip_address" description:"IP address of the server"`
}

// DocumentFields represents ServiceNow knowledge article metadata fields
// +marmot:metadata
type DocumentFields struct {
	SysID             string `json:"sys_id" metadata:"sys_id" description:"sys_id of the article"`
	Number            string `json:"number" metadata:"number" description:"Article number, such as KB0010001"`
	URL               string `json:"url" metadata:"url" description:"The article in ServiceNow"`
	KnowledgeBase     string `json:"knowledge_base" metadata:"knowledge_base" description:"Knowledge base the article is published in"`
	KnowledgeBaseID   string `json:"knowledge_base_id" metadata:"knowledge_base_id" description:"sys_id of the knowledge base"`
	Category          string `json:"category" metadata:"category" description:"Category of the article within its knowledge base"`
	ConfigurationItem string `json:"configuration_item" metadata:"configuration_item" description:"CI the article is about, when it names one"`
}
