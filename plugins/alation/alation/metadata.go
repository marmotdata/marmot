package alation

// AlationFields records where in Alation an asset came from and what was curated on it there. It is set on every asset this plugin sends, under the alation key.
// +marmot:metadata
type AlationFields struct {
	ID            int            `json:"alation.id" metadata:"alation.id" description:"ID of the object in Alation, unique within its object type"`
	OType         string         `json:"alation.otype" metadata:"alation.otype" description:"Alation object type, such as table, schema, document, dataflow or bi_report"`
	Key           string         `json:"alation.key" metadata:"alation.key" description:"Alation's fully qualified key of the object, such as 7.ANALYTICS.RAW.ORDERS for a table in data source 7"`
	URL           string         `json:"alation.url" metadata:"alation.url" description:"Path of the object's page on the Alation instance"`
	Title         string         `json:"alation.title" metadata:"alation.title" description:"Title curated for the object in Alation, when it differs from its name"`
	DatasourceID  int            `json:"alation.datasource_id" metadata:"alation.datasource_id" description:"ID of the Alation data source the object belongs to"`
	Datasource    string         `json:"alation.datasource" metadata:"alation.datasource" description:"Title of the Alation data source the object belongs to"`
	Technology    string         `json:"alation.technology" metadata:"alation.technology" description:"Database type of the data source, from its dbtype or the scheme of its connection URI"`
	TableType     string         `json:"alation.table_type" metadata:"alation.table_type" description:"Kind of table Alation records: TABLE, VIEW or SYNONYM"`
	TrustFlags    []string       `json:"alation.trust_flags" metadata:"alation.trust_flags" description:"Trust flags set on the object itself: ENDORSEMENT, WARNING or DEPRECATION"`
	CustomFields  map[string]any `json:"alation.custom_fields" metadata:"alation.custom_fields" description:"Values of the object's text, rich text, date and picker custom fields, by field name, as plain text, without any field whose name or value suggests a credential"`
	DocumentHubID int            `json:"alation.document_hub_id" metadata:"alation.document_hub_id" description:"ID of the document hub a document belongs to"`
	Folder        string         `json:"alation.folder" metadata:"alation.folder" description:"Title of the folder a document sits in"`
	ExternalID    string         `json:"alation.external_id" metadata:"alation.external_id" description:"External ID of a dataflow or BI report, by which lineage refers to it"`
	DataflowGroup string         `json:"alation.group_name" metadata:"alation.group_name" description:"Dataflow source group a dataflow belongs to"`
	BIServer      string         `json:"alation.bi_server" metadata:"alation.bi_server" description:"Title of the BI server a report belongs to"`
	BIObjectType  string         `json:"alation.bi_object_type" metadata:"alation.bi_object_type" description:"Type of a BI report as its BI server defines it"`
	ReportType    string         `json:"alation.report_type" metadata:"alation.report_type" description:"SIMPLE for a single chart or DASHBOARD for a dashboard of reports"`
	SourceURL     string         `json:"alation.source_url" metadata:"alation.source_url" description:"Path to a BI report on its BI server"`
}

// CurationFields holds the people Alation records on an object, and what keeps its text closed.
// +marmot:metadata
type CurationFields struct {
	Owners           []string `json:"owners" metadata:"owners" description:"Display names of the users and groups in the object's Steward field. A name that is an email address is left out, and no user ID or email is recorded"`
	TextClosedReason string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the asset, and what opens it"`
}
