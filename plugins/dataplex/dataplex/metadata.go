package dataplex

// DataplexFields records where in Dataplex an asset came from. It is set on every asset this plugin sends, under the dataplex key.
// +marmot:metadata
type DataplexFields struct {
	EntryName         string            `json:"dataplex.entry_name" metadata:"dataplex.entry_name" description:"Resource name of the Dataplex entry"`
	EntryType         string            `json:"dataplex.entry_type" metadata:"dataplex.entry_type" description:"Entry type of the entry, for example projects/dataplex-types/locations/global/entryTypes/bigquery-table"`
	EntryGroup        string            `json:"dataplex.entry_group" metadata:"dataplex.entry_group" description:"ID of the entry group that holds the entry, such as @bigquery for an entry Dataplex keeps for a Google Cloud resource"`
	FQN               string            `json:"dataplex.fully_qualified_name" metadata:"dataplex.fully_qualified_name" description:"Fully qualified name of the resource the entry describes, for example bigquery:project.dataset.table"`
	Project           string            `json:"dataplex.project" metadata:"dataplex.project" description:"Google Cloud project the entry was read from"`
	Location          string            `json:"dataplex.location" metadata:"dataplex.location" description:"Location the entry was read from"`
	System            string            `json:"dataplex.system" metadata:"dataplex.system" description:"System the entry's source belongs to, from the entry source"`
	Platform          string            `json:"dataplex.platform" metadata:"dataplex.platform" description:"Platform the entry's source runs on, from the entry source"`
	Resource          string            `json:"dataplex.resource" metadata:"dataplex.resource" description:"Name of the resource in its source system, from the entry source"`
	Labels            map[string]string `json:"dataplex.labels" metadata:"dataplex.labels" description:"Labels of the entry source, without any whose name or value suggests a credential"`
	Aspects           map[string]any    `json:"dataplex.aspects" metadata:"dataplex.aspects" description:"Custom aspects on the entry, by aspect type ID, without any field whose name or value suggests a credential. Dataplex's own aspects are read into the description, columns and owners instead"`
	Process           string            `json:"dataplex.process" metadata:"dataplex.process" description:"Resource name of the lineage process an asset stands for"`
	ProcessOrigin     string            `json:"dataplex.process_origin" metadata:"dataplex.process_origin" description:"Kind of system that reported a lineage process, such as BIGQUERY, DATAPROC or CUSTOM"`
	ProcessOriginName string            `json:"dataplex.process_origin_name" metadata:"dataplex.process_origin_name" description:"Resource the lineage process was reported from, such as a BigQuery job's project and location"`
}

// CurationFields holds the people Dataplex records on an entry.
// +marmot:metadata
type CurationFields struct {
	Owners []string `json:"owners" metadata:"owners" description:"Names in the entry's contacts aspect. Email addresses and IDs are left out"`
}
