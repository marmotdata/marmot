package ga4

// AccountFields represents Google Analytics account metadata fields
// +marmot:metadata
type AccountFields struct {
	AccountID  string `json:"account_id" metadata:"account_id" description:"Numeric ID of the Google Analytics account"`
	RegionCode string `json:"region_code" metadata:"region_code" description:"Country of the business that owns the account, as a Unicode CLDR region code such as GB"`
	CreateTime string `json:"create_time" metadata:"create_time" description:"When the account was created"`
}

// PropertyFields represents Google Analytics property metadata fields
// +marmot:metadata
type PropertyFields struct {
	PropertyID               string   `json:"property_id" metadata:"property_id" description:"Numeric ID of the property, as reports and the BigQuery export name it"`
	AccountID                string   `json:"account_id" metadata:"account_id" description:"Account the property belongs to"`
	PropertyType             string   `json:"property_type" metadata:"property_type" description:"Kind of property: ordinary, subproperty or rollup"`
	ParentPropertyID         string   `json:"parent_property_id" metadata:"parent_property_id" description:"Property a subproperty takes its data from"`
	TimeZone                 string   `json:"time_zone" metadata:"time_zone" description:"Time zone reports are given in, such as Europe/London"`
	CurrencyCode             string   `json:"currency_code" metadata:"currency_code" description:"Currency monetary values are reported in, such as GBP"`
	IndustryCategory         string   `json:"industry_category" metadata:"industry_category" description:"Industry the property is filed under, such as TECHNOLOGY"`
	ServiceLevel             string   `json:"service_level" metadata:"service_level" description:"Google Analytics edition: GOOGLE_ANALYTICS_STANDARD or GOOGLE_ANALYTICS_360"`
	CreateTime               string   `json:"create_time" metadata:"create_time" description:"When the property was created"`
	FirebaseProject          string   `json:"firebase_project" metadata:"firebase_project" description:"Firebase project the property is linked to, as Google gives it"`
	GoogleAdsCustomerIDs     []string `json:"google_ads_customer_ids" metadata:"google_ads_customer_ids" description:"Google Ads accounts the property is linked to"`
	BigQueryProjectNumber    string   `json:"bigquery_project_number" metadata:"bigquery_project_number" description:"Number of the Google Cloud project the property exports to BigQuery"`
	BigQueryProject          string   `json:"bigquery_project" metadata:"bigquery_project" description:"ID of that project, from the pipeline's BigQuery project IDs"`
	BigQueryDataset          string   `json:"bigquery_dataset" metadata:"bigquery_dataset" description:"Dataset the export writes to, analytics_ followed by the property ID"`
	BigQueryDatasetLocation  string   `json:"bigquery_dataset_location" metadata:"bigquery_dataset_location" description:"Location of the export dataset, such as EU"`
	BigQueryDailyExport      bool     `json:"bigquery_daily_export" metadata:"bigquery_daily_export" description:"Whether the export writes a daily table"`
	BigQueryFreshDailyExport bool     `json:"bigquery_fresh_daily_export" metadata:"bigquery_fresh_daily_export" description:"Whether the export writes a fresh daily table, a Google Analytics 360 feature"`
	BigQueryStreamingExport  bool     `json:"bigquery_streaming_export" metadata:"bigquery_streaming_export" description:"Whether the export streams events into an intraday table"`
}

// DataStreamFields represents Google Analytics data stream metadata fields
// +marmot:metadata
type DataStreamFields struct {
	StreamID      string `json:"stream_id" metadata:"stream_id" description:"Numeric ID of the data stream"`
	PropertyID    string `json:"property_id" metadata:"property_id" description:"Property the stream sends data to"`
	StreamType    string `json:"stream_type" metadata:"stream_type" description:"Platform the stream collects from: web, android or ios"`
	MeasurementID string `json:"measurement_id" metadata:"measurement_id" description:"Measurement ID a web stream's tag sends with each hit, such as G-1A2B3C4D5E"`
	DefaultURI    string `json:"default_uri" metadata:"default_uri" description:"Domain of the website a web stream measures"`
	PackageName   string `json:"package_name" metadata:"package_name" description:"Package name of the Android app"`
	BundleID      string `json:"bundle_id" metadata:"bundle_id" description:"Bundle ID of the iOS app"`
	FirebaseAppID string `json:"firebase_app_id" metadata:"firebase_app_id" description:"Firebase app the stream belongs to"`
	CreateTime    string `json:"create_time" metadata:"create_time" description:"When the stream was created"`
}

// KeyEventFields represents Google Analytics key event metadata fields
// +marmot:metadata
type KeyEventFields struct {
	PropertyID      string  `json:"property_id" metadata:"property_id" description:"Property the key event is marked in"`
	EventName       string  `json:"event_name" metadata:"event_name" description:"Name of the event that counts as a key event, such as purchase"`
	KeyEventID      string  `json:"key_event_id" metadata:"key_event_id" description:"Numeric ID of the key event"`
	CountingMethod  string  `json:"counting_method" metadata:"counting_method" description:"How the key event is counted: ONCE_PER_EVENT or ONCE_PER_SESSION"`
	Custom          bool    `json:"custom" metadata:"custom" description:"Whether someone marked the event as a key event, rather than Google Analytics by default"`
	DefaultValue    float64 `json:"default_value" metadata:"default_value" description:"Value given to the key event when the event carries none"`
	DefaultCurrency string  `json:"default_currency" metadata:"default_currency" description:"Currency of the default value"`
	CreateTime      string  `json:"create_time" metadata:"create_time" description:"When the event was marked as a key event"`
}

// AudienceFields represents Google Analytics audience metadata fields
// +marmot:metadata
type AudienceFields struct {
	AudienceID                string `json:"audience_id" metadata:"audience_id" description:"Numeric ID of the audience"`
	PropertyID                string `json:"property_id" metadata:"property_id" description:"Property the audience is defined in"`
	MembershipDurationDays    int64  `json:"membership_duration_days" metadata:"membership_duration_days" description:"How many days a user stays in the audience"`
	AdsPersonalizationEnabled bool   `json:"ads_personalization_enabled" metadata:"ads_personalization_enabled" description:"Whether the audience can be used for ads personalisation"`
	ExclusionDurationMode     string `json:"exclusion_duration_mode" metadata:"exclusion_duration_mode" description:"How long a user who meets an exclusion filter stays excluded"`
	TriggerEvent              string `json:"trigger_event" metadata:"trigger_event" description:"Event logged when a user joins the audience"`
	CreateTime                string `json:"create_time" metadata:"create_time" description:"When the audience was created"`
}
