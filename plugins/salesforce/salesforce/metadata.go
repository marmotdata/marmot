package salesforce

// ObjectFields represents Salesforce object metadata fields
// +marmot:metadata
type ObjectFields struct {
	ObjectName  string   `json:"object_name" metadata:"object_name" description:"API name of the object, such as Account or Invoice__c"`
	Label       string   `json:"label" metadata:"label" description:"Label of the object"`
	LabelPlural string   `json:"label_plural" metadata:"label_plural" description:"Plural label of the object"`
	Custom      bool     `json:"custom" metadata:"custom" description:"Whether the object is a custom object"`
	KeyPrefix   string   `json:"key_prefix" metadata:"key_prefix" description:"First three characters of the object's record IDs"`
	RecordTypes []string `json:"record_types" metadata:"record_types" description:"Developer names of the object's active record types"`
	URL         string   `json:"url" metadata:"url" description:"The object in Salesforce's Object Manager"`
}

// FieldFields represents the Salesforce values each column of an object's schema carries
// +marmot:metadata
type FieldFields struct {
	Label             string   `json:"label" metadata:"label" description:"Label of the field"`
	Length            int      `json:"length" metadata:"length" description:"Most characters a text field holds"`
	Formula           string   `json:"formula" metadata:"formula" description:"Formula of a formula field"`
	ExternalID        bool     `json:"external_id" metadata:"external_id" description:"Whether the field is an external ID"`
	Unique            bool     `json:"unique" metadata:"unique" description:"Whether the field's values are unique"`
	PicklistValues    []string `json:"picklist_values" metadata:"picklist_values" description:"Active values of a picklist field, up to max_picklist_values"`
	PicklistTruncated bool     `json:"picklist_truncated" metadata:"picklist_truncated" description:"Whether the field has more active values than were kept"`
	ReferenceTo       []string `json:"reference_to" metadata:"reference_to" description:"Objects a lookup or master-detail field points to"`
	Relationship      string   `json:"relationship" metadata:"relationship" description:"Kind of relationship: lookup or master_detail"`
}

// ArticleFields represents Salesforce Knowledge article metadata fields
// +marmot:metadata
type ArticleFields struct {
	ArticleID        string   `json:"article_id" metadata:"article_id" description:"ID of the article, the same across its versions"`
	ArticleNumber    string   `json:"article_number" metadata:"article_number" description:"Article number, such as 000001001"`
	URLName          string   `json:"url_name" metadata:"url_name" description:"URL name of the article"`
	Owner            string   `json:"owner" metadata:"owner" description:"Display name of the article's owner"`
	DataCategories   []string `json:"data_categories" metadata:"data_categories" description:"Data categories the article is filed under, as group:category"`
	URL              string   `json:"url" metadata:"url" description:"The article in Salesforce"`
	TextClosedReason string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the article, and what opens it"`
}

// ReportFields represents Salesforce report metadata fields
// +marmot:metadata
type ReportFields struct {
	ReportID        string `json:"report_id" metadata:"report_id" description:"ID of the report"`
	DeveloperName   string `json:"developer_name" metadata:"developer_name" description:"Unique name of the report"`
	Folder          string `json:"folder" metadata:"folder" description:"Folder the report is saved in"`
	Format          string `json:"format" metadata:"format" description:"Report format, such as Tabular or Summary"`
	ReportType      string `json:"report_type" metadata:"report_type" description:"API name of the report type"`
	ReportTypeLabel string `json:"report_type_label" metadata:"report_type_label" description:"Label of the report type"`
	URL             string `json:"url" metadata:"url" description:"The report in Salesforce"`
}

// DashboardFields represents Salesforce dashboard metadata fields
// +marmot:metadata
type DashboardFields struct {
	DashboardID   string `json:"dashboard_id" metadata:"dashboard_id" description:"ID of the dashboard"`
	DeveloperName string `json:"developer_name" metadata:"developer_name" description:"Unique name of the dashboard"`
	Folder        string `json:"folder" metadata:"folder" description:"Folder the dashboard is saved in"`
	URL           string `json:"url" metadata:"url" description:"The dashboard in Salesforce"`
}
