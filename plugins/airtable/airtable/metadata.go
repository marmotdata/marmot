package airtable

// BaseFields represents Airtable base metadata fields
// +marmot:metadata
type BaseFields struct {
	BaseID          string `json:"base_id" metadata:"base_id" description:"Airtable base ID, starting with app"`
	PermissionLevel string `json:"permission_level" metadata:"permission_level" description:"What the signed-in token may do in the base, such as read, comment, edit or create"`
	URL             string `json:"url" metadata:"url" description:"Base URL in Airtable"`
}

// TableFields represents Airtable table metadata fields
// +marmot:metadata
type TableFields struct {
	TableID          string `json:"table_id" metadata:"table_id" description:"Airtable table ID, starting with tbl"`
	BaseID           string `json:"base_id" metadata:"base_id" description:"ID of the base the table is in"`
	Base             string `json:"base" metadata:"base" description:"Name of the base the table is in"`
	PrimaryField     string `json:"primary_field" metadata:"primary_field" description:"Name of the table's primary field, the one that names each record"`
	Synced           bool   `json:"synced" metadata:"synced" description:"Set when the table is synced from another base or source. Absent for tables people edit directly"`
	URL              string `json:"url" metadata:"url" description:"Table URL in Airtable"`
	TextClosedReason string `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the table, and what opens it"`
}

// ViewFields represents Airtable view metadata fields
// +marmot:metadata
type ViewFields struct {
	ViewID   string `json:"view_id" metadata:"view_id" description:"Airtable view ID, starting with viw"`
	ViewType string `json:"view_type" metadata:"view_type" description:"Kind of view, such as grid, form, calendar, gallery, kanban or timeline"`
	TableID  string `json:"table_id" metadata:"table_id" description:"ID of the table the view shows"`
	Table    string `json:"table" metadata:"table" description:"Name of the table the view shows"`
	BaseID   string `json:"base_id" metadata:"base_id" description:"ID of the base the view is in"`
	URL      string `json:"url" metadata:"url" description:"View URL in Airtable"`
}
