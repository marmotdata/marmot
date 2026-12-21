package stripe

// AccountFields represents Stripe account metadata fields
// +marmot:metadata
type AccountFields struct {
	AccountID        string   `json:"account_id" metadata:"account_id" description:"Stripe account ID"`
	Mode             string   `json:"mode" metadata:"mode" description:"Whether the key reads the account's test or live data"`
	Country          string   `json:"country" metadata:"country" description:"Country the account is registered in"`
	DefaultCurrency  string   `json:"default_currency" metadata:"default_currency" description:"Currency the account settles in by default"`
	BusinessName     string   `json:"business_name" metadata:"business_name" description:"Public business name customers see"`
	BusinessType     string   `json:"business_type" metadata:"business_type" description:"Business type, such as company or individual"`
	ControllerType   string   `json:"controller_type" metadata:"controller_type" description:"Who controls the account: account for a direct account, application for a connected one"`
	ChargesEnabled   bool     `json:"charges_enabled" metadata:"charges_enabled" description:"Whether the account can create live charges"`
	PayoutsEnabled   bool     `json:"payouts_enabled" metadata:"payouts_enabled" description:"Whether Stripe can send payouts to the account"`
	DetailsSubmitted bool     `json:"details_submitted" metadata:"details_submitted" description:"Whether the account's details have been submitted to Stripe"`
	Capabilities     []string `json:"capabilities" metadata:"capabilities" description:"Payment capabilities that are active on the account"`
}

// ProductFields represents Stripe product metadata fields
// +marmot:metadata
type ProductFields struct {
	ProductID           string   `json:"product_id" metadata:"product_id" description:"Stripe product ID"`
	Active              bool     `json:"active" metadata:"active" description:"Whether the product can be bought; false when it is archived"`
	Livemode            bool     `json:"livemode" metadata:"livemode" description:"Whether the product is in live mode"`
	DefaultPrice        string   `json:"default_price" metadata:"default_price" description:"ID of the product's default price"`
	TaxCode             string   `json:"tax_code" metadata:"tax_code" description:"Stripe Tax code of the product"`
	UnitLabel           string   `json:"unit_label" metadata:"unit_label" description:"Label for one unit of the product on receipts and invoices"`
	StatementDescriptor string   `json:"statement_descriptor" metadata:"statement_descriptor" description:"Text shown on card statements for subscription payments"`
	URL                 string   `json:"url" metadata:"url" description:"Public web page of the product"`
	MetadataKeys        []string `json:"metadata_keys" metadata:"metadata_keys" description:"Keys of the product's Stripe metadata; the values are not read"`
	Created             string   `json:"created" metadata:"created" description:"When the product was created in Stripe"`
}

// WebhookFields represents Stripe webhook endpoint metadata fields
// +marmot:metadata
type WebhookFields struct {
	EndpointID    string   `json:"endpoint_id" metadata:"endpoint_id" description:"Stripe webhook endpoint ID"`
	URLHost       string   `json:"url_host" metadata:"url_host" description:"Host Stripe sends events to; the path is left out because it can carry a token"`
	Status        string   `json:"status" metadata:"status" description:"enabled, or disabled when the endpoint receives no events"`
	EnabledEvents []string `json:"enabled_events" metadata:"enabled_events" description:"Event types the endpoint receives, or * for all"`
	APIVersion    string   `json:"api_version" metadata:"api_version" description:"API version events are rendered in, when the endpoint pins one"`
	Application   string   `json:"application" metadata:"application" description:"Connect application the endpoint belongs to"`
	Livemode      bool     `json:"livemode" metadata:"livemode" description:"Whether the endpoint receives live mode events"`
	Created       string   `json:"created" metadata:"created" description:"When the endpoint was created in Stripe"`
}

// MeterFields represents Stripe billing meter metadata fields
// +marmot:metadata
type MeterFields struct {
	MeterID            string `json:"meter_id" metadata:"meter_id" description:"Stripe billing meter ID"`
	EventName          string `json:"event_name" metadata:"event_name" description:"Name of the meter events the meter counts"`
	Aggregation        string `json:"aggregation" metadata:"aggregation" description:"How events are aggregated: sum, count or last"`
	Status             string `json:"status" metadata:"status" description:"active or inactive"`
	CustomerMappingKey string `json:"customer_mapping_key" metadata:"customer_mapping_key" description:"Event payload key that names the customer"`
	ValueKey           string `json:"value_key" metadata:"value_key" description:"Event payload key that holds the value"`
	EventTimeWindow    string `json:"event_time_window" metadata:"event_time_window" description:"Time window events are pre-aggregated over, when set"`
	Livemode           bool   `json:"livemode" metadata:"livemode" description:"Whether the meter is in live mode"`
	Created            string `json:"created" metadata:"created" description:"When the meter was created in Stripe"`
}

// ObjectFields represents metadata on a Stripe object type
// +marmot:metadata
type ObjectFields struct {
	Object        string `json:"stripe_object" metadata:"stripe_object" description:"Stripe object type, such as charge"`
	APIVersion    string `json:"api_version" metadata:"api_version" description:"Stripe API version the fields are documented for"`
	PipelineTable string `json:"data_pipeline_table" metadata:"data_pipeline_table" description:"Table Stripe Data Pipeline and Sigma give the object"`
}

// PipelineFields represents Stripe Data Pipeline metadata fields
// +marmot:metadata
type PipelineFields struct {
	Warehouse string `json:"warehouse" metadata:"warehouse" description:"Warehouse the pipeline delivers to: snowflake, redshift or databricks"`
	Database  string `json:"database" metadata:"database" description:"Database, or Databricks catalog, the pipeline writes"`
	Schema    string `json:"schema" metadata:"schema" description:"Schema the pipeline writes"`
}

// WarehouseTableFields represents metadata on a warehouse table Stripe Data Pipeline writes
// +marmot:metadata
type WarehouseTableFields struct {
	Object string `json:"stripe_object" metadata:"stripe_object" description:"Stripe object type the table holds"`
}
