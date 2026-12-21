package atlas

import (
	"encoding/json"
	"strings"
)

// The shapes below follow the Atlas v2 REST API (atlas.apache.org/api/v2, Swagger 2.0) and the Purview Data Map API 2023-09-01 (azure-rest-api-specs purviewdatamap.json), which share them. Only the fields the plugin reads are declared.

// objectID points at an entity: AtlasObjectId, or AtlasRelatedObjectId in relationship attributes, which adds the display text and the status of the relationship.
type objectID struct {
	GUID               string         `json:"guid"`
	TypeName           string         `json:"typeName"`
	UniqueAttributes   map[string]any `json:"uniqueAttributes"`
	DisplayText        string         `json:"displayText"`
	RelationshipStatus string         `json:"relationshipStatus"`
	EntityStatus       string         `json:"entityStatus"`
}

// qualifiedName returns the qualifiedName unique attribute, when the reference carries one.
func (o objectID) qualifiedName() string {
	s, _ := o.UniqueAttributes["qualifiedName"].(string)
	return s
}

// deleted reports whether the reference points at a deleted entity or through a deleted relationship.
func (o objectID) deleted() bool {
	return strings.EqualFold(o.RelationshipStatus, "DELETED") || strings.EqualFold(o.EntityStatus, "DELETED")
}

// classification is an AtlasClassification. EntityGUID is the entity it was assigned to, which differs from the entity carrying it when Atlas propagated it along lineage.
type classification struct {
	TypeName   string `json:"typeName"`
	EntityGUID string `json:"entityGuid"`
}

// termAssignment is an AtlasTermAssignmentHeader, the form Purview gives an entity's meanings in.
type termAssignment struct {
	TermGUID    string `json:"termGuid"`
	DisplayText string `json:"displayText"`
}

// entity is an AtlasEntity.
type entity struct {
	GUID                   string                     `json:"guid"`
	TypeName               string                     `json:"typeName"`
	Status                 string                     `json:"status"`
	Attributes             map[string]json.RawMessage `json:"attributes"`
	RelationshipAttributes map[string]json.RawMessage `json:"relationshipAttributes"`
	Classifications        []classification           `json:"classifications"`
	BusinessAttributes     map[string]map[string]any  `json:"businessAttributes"`
	CustomAttributes       map[string]string          `json:"customAttributes"`
	Labels                 []string                   `json:"labels"`
	Meanings               []termAssignment           `json:"meanings"`
	CollectionID           string                     `json:"collectionId"`
}

// str returns a string attribute, or "".
func (e *entity) str(key string) string {
	raw, ok := e.Attributes[key]
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

// has reports whether the entity carries an attribute, even a null one.
func (e *entity) has(key string) bool {
	_, ok := e.Attributes[key]
	return ok
}

// stringMap returns a map attribute of strings, such as hive parameters.
func (e *entity) stringMap(key string) map[string]string {
	var out map[string]any
	if raw, ok := e.Attributes[key]; !ok || json.Unmarshal(raw, &out) != nil {
		return nil
	}
	m := make(map[string]string, len(out))
	for k, v := range out {
		if s, ok := v.(string); ok {
			m[k] = s
		}
	}
	return m
}

// refs returns the entities a relationship attribute points at, or the plain attribute of that name when the relationship is absent, leaving out deleted ones. A single reference is returned as a list of one.
func (e *entity) refs(key string) []objectID {
	raw, ok := e.RelationshipAttributes[key]
	if !ok || isNull(raw) {
		raw, ok = e.Attributes[key]
	}
	if !ok || isNull(raw) {
		return nil
	}
	var list []objectID
	if json.Unmarshal(raw, &list) != nil {
		var one objectID
		if json.Unmarshal(raw, &one) != nil || one.GUID == "" && one.qualifiedName() == "" {
			return nil
		}
		list = []objectID{one}
	}
	out := list[:0]
	for _, o := range list {
		if !o.deleted() {
			out = append(out, o)
		}
	}
	return out
}

func isNull(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s == "" || s == "null"
}

// deleted reports whether Atlas marks the entity deleted.
func (e *entity) deleted() bool {
	return strings.EqualFold(e.Status, "DELETED") || strings.EqualFold(e.Status, "PURGED")
}

// isProcess reports whether the entity is a process: every Process subtype carries inputs and outputs.
func (e *entity) isProcess() bool {
	return e.has("inputs") || e.has("outputs")
}

// isColumnLineage reports whether the entity is a process between columns, such as hive_column_lineage, rather than between datasets.
func (e *entity) isColumnLineage() bool {
	if strings.HasSuffix(strings.ToLower(e.TypeName), "_column_lineage") {
		return true
	}
	ios := append(e.refs("inputs"), e.refs("outputs")...)
	if len(ios) == 0 {
		return false
	}
	for _, o := range ios {
		if !isColumnType(o.TypeName) {
			return false
		}
	}
	return true
}

// isColumnType reports whether a type is a column, which the plugin imports as part of its table and never as an asset.
func isColumnType(typeName string) bool {
	t := strings.ToLower(typeName)
	return t == "column" || strings.HasSuffix(t, "_column")
}

// skipType reports whether entities of a type never become assets of their own: columns, which come with their table, Hive storage descriptors, process executions, which change at every run of a process, Purview's tabular schemas, and Atlas's internal types.
func skipType(typeName string) bool {
	t := strings.ToLower(typeName)
	return isColumnType(t) ||
		strings.HasPrefix(t, "__") ||
		strings.HasPrefix(t, "atlasglossary") ||
		strings.HasSuffix(t, "_storagedesc") ||
		strings.HasSuffix(t, "_process_execution") ||
		t == "tabular_schema"
}

// searchHeader is one entity a search found: an AtlasEntityHeader from Atlas's basic search, or a search result value from Purview's query API.
type searchHeader struct {
	GUID     string
	TypeName string
	Deleted  bool
}

// bulkResponse is an AtlasEntitiesWithExtInfo.
type bulkResponse struct {
	Entities         []entity          `json:"entities"`
	ReferredEntities map[string]entity `json:"referredEntities"`
}

// glossary is an AtlasGlossary.
type glossary struct {
	GUID             string `json:"guid"`
	Name             string `json:"name"`
	QualifiedName    string `json:"qualifiedName"`
	ShortDescription string `json:"shortDescription"`
	LongDescription  string `json:"longDescription"`
}

// glossaryCategory is an AtlasGlossaryCategory.
type glossaryCategory struct {
	GUID             string `json:"guid"`
	Name             string `json:"name"`
	QualifiedName    string `json:"qualifiedName"`
	ShortDescription string `json:"shortDescription"`
	LongDescription  string `json:"longDescription"`
	ParentCategory   *struct {
		CategoryGUID string `json:"categoryGuid"`
	} `json:"parentCategory"`
}

// relatedTerm is an AtlasRelatedTermHeader.
type relatedTerm struct {
	TermGUID    string `json:"termGuid"`
	DisplayText string `json:"displayText"`
}

// glossaryTerm is an AtlasGlossaryTerm.
type glossaryTerm struct {
	GUID             string `json:"guid"`
	Name             string `json:"name"`
	QualifiedName    string `json:"qualifiedName"`
	ShortDescription string `json:"shortDescription"`
	LongDescription  string `json:"longDescription"`
	Abbreviation     string `json:"abbreviation"`
	Usage            string `json:"usage"`
	Status           string `json:"status"`
	Categories       []struct {
		CategoryGUID string `json:"categoryGuid"`
	} `json:"categories"`
	AssignedEntities []objectID    `json:"assignedEntities"`
	SeeAlso          []relatedTerm `json:"seeAlso"`
	Synonyms         []relatedTerm `json:"synonyms"`
}
