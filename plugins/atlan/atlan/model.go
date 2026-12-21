package atlan

import (
	"encoding/json"
	"strings"
)

// The shapes below follow Atlan's Atlas-derived metadata API under /api/meta as its open-source SDKs model it (github.com/atlanhq/atlan-python, Apache-2.0: pyatlan/model/search.py, pyatlan/model/assets, pyatlan/model/typedef.py and the entity fixtures in tests/unit/data) and the raw REST examples in Atlan's developer documentation. Only the fields the plugin reads are declared.

// ref points at another asset from a relationship attribute: an AtlasObjectId or AtlasRelatedObjectId, with the attributes asked for in relationAttributes.
type ref struct {
	GUID               string         `json:"guid"`
	TypeName           string         `json:"typeName"`
	UniqueAttributes   map[string]any `json:"uniqueAttributes"`
	Attributes         map[string]any `json:"attributes"`
	DisplayText        string         `json:"displayText"`
	EntityStatus       string         `json:"entityStatus"`
	RelationshipStatus string         `json:"relationshipStatus"`
}

// qualifiedName returns the referenced asset's qualified name, from its unique attributes or the relation attributes the search returned.
func (r ref) qualifiedName() string {
	if s, ok := r.UniqueAttributes["qualifiedName"].(string); ok && s != "" {
		return s
	}
	s, _ := r.Attributes["qualifiedName"].(string)
	return s
}

// name returns the referenced asset's name, or its display text.
func (r ref) name() string {
	if s, ok := r.Attributes["name"].(string); ok && strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(r.DisplayText)
}

func (r ref) deleted() bool {
	return strings.EqualFold(r.EntityStatus, "DELETED") || strings.EqualFold(r.RelationshipStatus, "DELETED")
}

// classification is an Atlan tag on an asset. TypeName is Atlan's internal ID for the tag, which the CLASSIFICATION typedefs map to its display name; EntityGUID is the asset it was assigned to, which differs from the asset carrying it when Atlan propagated it.
type classification struct {
	TypeName   string `json:"typeName"`
	EntityGUID string `json:"entityGuid"`
}

// meaning is a term assignment header on an asset in a search result.
type meaning struct {
	TermGUID string `json:"termGuid"`
}

// entity is one asset in a search result: an AtlasEntityHeader with the attributes asked for.
type entity struct {
	GUID               string                     `json:"guid"`
	TypeName           string                     `json:"typeName"`
	Status             string                     `json:"status"`
	Attributes         map[string]json.RawMessage `json:"attributes"`
	Classifications    []classification           `json:"classifications"`
	BusinessAttributes map[string]map[string]any  `json:"businessAttributes"`
	Meanings           []meaning                  `json:"meanings"`
}

// str returns a string attribute, trimmed, or "".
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

// strings returns a list-of-strings attribute, such as ownerUsers.
func (e *entity) strings(key string) []string {
	raw, ok := e.Attributes[key]
	if !ok {
		return nil
	}
	var list []string
	if json.Unmarshal(raw, &list) != nil {
		return nil
	}
	return list
}

func (e *entity) boolean(key string) (bool, bool) {
	raw, ok := e.Attributes[key]
	if !ok {
		return false, false
	}
	var b bool
	if json.Unmarshal(raw, &b) != nil {
		return false, false
	}
	return b, true
}

func (e *entity) number(key string) (float64, bool) {
	raw, ok := e.Attributes[key]
	if !ok {
		return 0, false
	}
	var n float64
	if json.Unmarshal(raw, &n) != nil {
		return 0, false
	}
	return n, true
}

// refs returns the live assets a relationship attribute points at. A single reference is returned as a list of one.
func (e *entity) refs(key string) []ref {
	raw, ok := e.Attributes[key]
	if !ok || isNull(raw) {
		return nil
	}
	var list []ref
	if json.Unmarshal(raw, &list) != nil {
		var one ref
		if json.Unmarshal(raw, &one) != nil || one.GUID == "" && one.qualifiedName() == "" {
			return nil
		}
		list = []ref{one}
	}
	out := list[:0]
	for _, r := range list {
		if !r.deleted() {
			out = append(out, r)
		}
	}
	return out
}

func isNull(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s == "" || s == "null"
}

func (e *entity) deleted() bool {
	return strings.EqualFold(e.Status, "DELETED") || strings.EqualFold(e.Status, "PURGED")
}

// Atlan type names the plugin treats specially.
const (
	typeConnection    = "Connection"
	typeColumn        = "Column"
	typeProcess       = "Process"
	typeColumnProcess = "ColumnProcess"
	typeBIProcess     = "BIProcess"
	typeGlossary      = "AtlasGlossary"
	typeCategory      = "AtlasGlossaryCategory"
	typeTerm          = "AtlasGlossaryTerm"
)

// searchResponse is an IndexSearchResults body.
type searchResponse struct {
	ApproximateCount int64    `json:"approximateCount"`
	Entities         []entity `json:"entities"`
}

// typedefResponse is the part of a TypeDefResponse the plugin reads: the Atlan tag and custom metadata definitions, which map Atlan's internal IDs to display names.
type typedefResponse struct {
	ClassificationDefs   []typedef `json:"classificationDefs"`
	BusinessMetadataDefs []typedef `json:"businessMetadataDefs"`
}

type typedef struct {
	Name          string         `json:"name"`
	DisplayName   string         `json:"displayName"`
	AttributeDefs []attributeDef `json:"attributeDefs"`
}

type attributeDef struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Options     struct {
		IsArchived any `json:"isArchived"`
	} `json:"options"`
}

// archived reports whether a custom metadata attribute was archived. Atlan sends the option as a string in some versions and a bool in others.
func (a attributeDef) archived() bool {
	switch v := a.Options.IsArchived.(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(v, "true")
	}
	return false
}
