package onetrust

// RecordFields is set on every processing activity, inventory asset, vendor and legal entity this plugin sends.
// +marmot:metadata
type RecordFields struct {
	ID           string   `json:"onetrust.id" metadata:"onetrust.id" description:"OneTrust ID of the inventory record"`
	Number       string   `json:"onetrust.number" metadata:"onetrust.number" description:"Sequence number OneTrust shows for the record"`
	Organization string   `json:"onetrust.organization" metadata:"onetrust.organization" description:"OneTrust organization the record belongs to"`
	Status       string   `json:"onetrust.status" metadata:"onetrust.status" description:"Status of the record, such as active"`
	RiskLevel    string   `json:"onetrust.risk_level" metadata:"onetrust.risk_level" description:"Risk level OneTrust gives the record, such as LOW or HIGH"`
	Owners       []string `json:"owners" metadata:"owners" description:"Names of the record's owners. Email addresses and owners known only by ID are left out"`
}

// ProcessingActivityFields describes a processing activity in the record of processing.
// +marmot:metadata
type ProcessingActivityFields struct {
	Purpose               []string `json:"onetrust.purpose" metadata:"onetrust.purpose" description:"Purposes of the processing"`
	LegalBasis            []string `json:"onetrust.legal_basis" metadata:"onetrust.legal_basis" description:"Legal bases the processing relies on"`
	Retention             string   `json:"onetrust.retention" metadata:"onetrust.retention" description:"How long the data processed is kept"`
	DataSubjectCategories []string `json:"onetrust.data_subject_categories" metadata:"onetrust.data_subject_categories" description:"Kinds of people whose data is processed, such as Customers or Employees"`
	DataCategories        []string `json:"onetrust.data_categories" metadata:"onetrust.data_categories" description:"Categories of the personal data processed"`
	DataElements          []string `json:"onetrust.data_elements" metadata:"onetrust.data_elements" description:"Data elements processed, each a glossary term"`
}

// SystemFields describes an asset in OneTrust's data inventory: a system, application or database.
// +marmot:metadata
type SystemFields struct {
	AssetType             string   `json:"onetrust.asset_type" metadata:"onetrust.asset_type" description:"Kind of asset OneTrust records, such as Application or Database"`
	HostingLocation       string   `json:"onetrust.hosting_location" metadata:"onetrust.hosting_location" description:"Physical or hosting location of the asset"`
	HostingProvider       string   `json:"onetrust.hosting_provider" metadata:"onetrust.hosting_provider" description:"Who hosts the asset"`
	HostingType           string   `json:"onetrust.hosting_type" metadata:"onetrust.hosting_type" description:"Whether the asset is hosted on premises or in the cloud"`
	Retention             string   `json:"onetrust.retention" metadata:"onetrust.retention" description:"How long the asset keeps personal data"`
	DataSubjectCategories []string `json:"onetrust.data_subject_categories" metadata:"onetrust.data_subject_categories" description:"Kinds of people whose data the asset holds"`
	DataCategories        []string `json:"onetrust.data_categories" metadata:"onetrust.data_categories" description:"Categories of the personal data the asset holds"`
	DataElements          []string `json:"onetrust.data_elements" metadata:"onetrust.data_elements" description:"Data elements the asset holds, each a glossary term"`
	System                string   `json:"onetrust.system" metadata:"onetrust.system" description:"Name of the OneTrust inventory asset, on the asset another plugin catalogs for it"`
}

// VendorFields describes a vendor in OneTrust's data inventory.
// +marmot:metadata
type VendorFields struct {
	Services       string `json:"onetrust.services" metadata:"onetrust.services" description:"Kind of product or service the vendor provides"`
	Criticality    string `json:"onetrust.criticality" metadata:"onetrust.criticality" description:"How critical the vendor is to the business"`
	Classification string `json:"onetrust.classification" metadata:"onetrust.classification" description:"How the vendor is classified"`
	Headquarters   string `json:"onetrust.headquarters" metadata:"onetrust.headquarters" description:"Country where the vendor is headquartered"`
}

// LegalEntityFields describes a legal entity in OneTrust's data inventory.
// +marmot:metadata
type LegalEntityFields struct {
	Location string `json:"onetrust.location" metadata:"onetrust.location" description:"Primary operating location of the legal entity"`
}

// ClassificationFields is added to a table another plugin catalogues when OneTrust Data Discovery has classified its columns.
// +marmot:metadata
type ClassificationFields struct {
	ColumnClassifications map[string][]string `json:"onetrust.column_classifications" metadata:"onetrust.column_classifications" description:"Approved Data Discovery classifications of each column, by column name"`
	DataSource            string              `json:"onetrust.data_source" metadata:"onetrust.data_source" description:"Name of the OneTrust Data Discovery data source the table was scanned in"`
}
