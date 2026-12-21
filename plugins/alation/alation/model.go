package alation

import (
	"encoding/json"
	"strconv"
	"strings"
)

// The shapes below follow Alation's published OpenAPI files under https://documentation.alation.com/openapi/alation-cloud-service-latest/: datasources-api and data-sources-api-ocf (Datasource), relational-integration-api (SchemaResponseObject, TableResponseObject, ColumnResponseObject), terms-api (GetTerm), documents-api (GetDocument), folder-api (GetFolder), lineage-v2-api (Dataflow_Payload), bi-source-api (Server, Report), user-public-api-1 (User), group-public-api (Group) and search-api (SearchResults), and the Trust Check Flags API reference. Only the fields the plugin reads are declared; credentials such as db_password and aws_access_key_id are never decoded.

// datasource is a relational data source from /integration/v1/datasource/ or, for an Open Connector Framework source, /integration/v2/datasource/, which has no dbtype, host or dbname and carries its technology in uri.
type datasource struct {
	ID          int    `json:"id"`
	DBType      string `json:"dbtype"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	URI         string `json:"uri"`
	DBName      string `json:"dbname"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Deleted     bool   `json:"deleted"`
	IsGone      bool   `json:"is_gone"`
	IsVirtual   bool   `json:"is_virtual"`
}

// customField is one entry of an object's custom_fields. Value's shape depends on the field's type: a string for text, rich text, date and picker fields, a list of strings for a multi-picker, and a list of object keys for object set, people set and reference fields.
type customField struct {
	FieldID   int             `json:"field_id"`
	FieldName string          `json:"field_name"`
	Value     json.RawMessage `json:"value"`
	// SourceTagAppliedState is not_applied for a source tag the object does not carry.
	SourceTagAppliedState string `json:"source_tag_applied_state"`
}

// objectKey names one catalog object, such as {"otype": "user", "oid": 1}.
type objectKey struct {
	OType string `json:"otype"`
	OID   int    `json:"oid"`
}

func (k objectKey) String() string { return strings.ToLower(k.OType) + ":" + strconv.Itoa(k.OID) }

// text returns a string value, or "" when the value is not a string.
func (f customField) text() (string, bool) {
	var s string
	if json.Unmarshal(f.Value, &s) != nil {
		return "", false
	}
	return s, true
}

// strings returns a multi-picker value.
func (f customField) strings() ([]string, bool) {
	var out []string
	if json.Unmarshal(f.Value, &out) != nil {
		return nil, false
	}
	return out, true
}

// objects returns an object set, people set or reference value.
func (f customField) objects() ([]objectKey, bool) {
	var raw []map[string]json.RawMessage
	if json.Unmarshal(f.Value, &raw) != nil || len(raw) == 0 {
		return nil, false
	}
	out := make([]objectKey, 0, len(raw))
	for _, r := range raw {
		var k objectKey
		if json.Unmarshal(r["otype"], &k.OType) != nil || k.OType == "" {
			return nil, false
		}
		// oid is an integer in the specification; a string id is read too.
		if json.Unmarshal(r["oid"], &k.OID) != nil {
			var s string
			if json.Unmarshal(r["oid"], &s) != nil {
				return nil, false
			}
			n, err := strconv.Atoi(s)
			if err != nil {
				return nil, false
			}
			k.OID = n
		}
		out = append(out, k)
	}
	return out, true
}

type schemaObject struct {
	ID           int           `json:"id"`
	Name         string        `json:"name"`
	Title        string        `json:"title"`
	Description  string        `json:"description"`
	DSID         int           `json:"ds_id"`
	Key          string        `json:"key"`
	URL          string        `json:"url"`
	CustomFields []customField `json:"custom_fields"`
	DBComment    string        `json:"db_comment"`
}

type tableObject struct {
	ID           int           `json:"id"`
	Name         string        `json:"name"`
	Title        string        `json:"title"`
	Description  string        `json:"description"`
	DSID         int           `json:"ds_id"`
	Key          string        `json:"key"`
	URL          string        `json:"url"`
	CustomFields []customField `json:"custom_fields"`
	TableType    string        `json:"table_type"`
	SchemaID     int           `json:"schema_id"`
	SchemaName   string        `json:"schema_name"`
	TableComment string        `json:"table_comment"`
}

type columnObject struct {
	ID            int           `json:"id"`
	Name          string        `json:"name"`
	Title         string        `json:"title"`
	Description   string        `json:"description"`
	DSID          int           `json:"ds_id"`
	Key           string        `json:"key"`
	CustomFields  []customField `json:"custom_fields"`
	ColumnType    string        `json:"column_type"`
	ColumnComment string        `json:"column_comment"`
	Index         *columnIndex  `json:"index"`
	Nullable      *bool         `json:"nullable"`
	TableID       int           `json:"table_id"`
	Position      *float64      `json:"position"`
}

type columnIndex struct {
	IsPrimaryKey bool `json:"isPrimaryKey"`
	IsForeignKey bool `json:"isForeignKey"`
}

// term is a glossary term from /integration/v2/term/. Its custom_fields carry no field_name.
type term struct {
	ID           int           `json:"id"`
	Deleted      bool          `json:"deleted"`
	Title        string        `json:"title"`
	Description  string        `json:"description"`
	GlossaryIDs  []int         `json:"glossary_ids"`
	CustomFields []customField `json:"custom_fields"`
}

// document is a Document Hub document from /integration/v2/document/.
type document struct {
	ID               int           `json:"id"`
	Deleted          bool          `json:"deleted"`
	Title            string        `json:"title"`
	Description      string        `json:"description"`
	ParentFolderID   *int          `json:"parent_folder_id"`
	ParentDocumentID *int          `json:"parent_document_id"`
	DocumentHubID    int           `json:"document_hub_id"`
	CustomFields     []customField `json:"custom_fields"`
}

// folder is a Document Hub folder from /integration/v2/folder/.
type folder struct {
	ID            int    `json:"id"`
	Deleted       bool   `json:"deleted"`
	Title         string `json:"title"`
	DocumentHubID int    `json:"document_hub_id"`
}

// searchResults is a page of /integration/v1/search/, read for glossaries, whose otype is glossary_v3.
type searchResults struct {
	Total   int `json:"total"`
	Results []struct {
		ID    int    `json:"id"`
		OType string `json:"otype"`
		Title string `json:"title"`
		Name  string `json:"name"`
		Text  string `json:"text"`
	} `json:"results"`
}

// lineageObject is one element of a lineage path segment. Key is api/<external id> for a dataflow and <ds_id>.[<db>.]<schema>.<table> for a table.
type lineageObject struct {
	OType string `json:"otype"`
	Key   string `json:"key"`
}

type dataflowPage struct {
	DataflowObjects []dataflow          `json:"dataflow_objects"`
	Paths           [][][]lineageObject `json:"paths"`
}

type dataflow struct {
	ID          float64 `json:"id"`
	ExternalID  string  `json:"external_id"`
	Title       string  `json:"title"`
	Description string  `json:"description"`
	Content     string  `json:"content"`
	GroupName   string  `json:"group_name"`
}

// flag is a trust check flag from /integration/flag/. The flag's user is never read.
type flag struct {
	FlagType     string `json:"flag_type"`
	IsPropagated bool   `json:"is_propagated"`
	Subject      struct {
		ID        json.RawMessage `json:"id"`
		OType     string          `json:"otype"`
		IsDeleted bool            `json:"is_deleted"`
	} `json:"subject"`
}

// person is a user or group, read with values=id,display_name so nothing else is asked for.
type person struct {
	ID          int    `json:"id"`
	DisplayName string `json:"display_name"`
}

type biServer struct {
	ID          int    `json:"id"`
	URI         string `json:"uri"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

type biReport struct {
	ID                  int      `json:"id"`
	Name                string   `json:"name"`
	ExternalID          string   `json:"external_id"`
	SourceURL           string   `json:"source_url"`
	BIObjectType        string   `json:"bi_object_type"`
	DescriptionAtSource string   `json:"description_at_source"`
	ReportType          string   `json:"report_type"`
	ParentFolder        string   `json:"parent_folder"`
	ParentDatasources   []string `json:"parent_datasources"`
}
