package collibra

import (
	"encoding/json"
	"strconv"
	"strings"
)

// The shapes below follow the Collibra Data Governance Center Core API 2.0 OpenAPI document (dgc-rest.json): CommunityImpl, DomainImpl, AssetImpl, AttributeImpl, RelationImpl, RelationTypeImpl, ResponsibilityImpl, AssetTypeImpl, Tag, User and UserGroupImpl. Only the fields the plugin reads are declared.

// ref is a NamedResourceReference or ResourceReference.
type ref struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	ResourceType string `json:"resourceType"`
}

type community struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Parent      *ref   `json:"parent"`
}

type domain struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Type        ref    `json:"type"`
	Community   ref    `json:"community"`
}

type asset struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Domain      ref    `json:"domain"`
	Type        ref    `json:"type"`
	Status      ref    `json:"status"`
}

type attribute struct {
	ID    string          `json:"id"`
	Asset ref             `json:"asset"`
	Type  ref             `json:"type"`
	Value json.RawMessage `json:"value"`
}

// text returns the attribute's value as text: a string as it is, a number or boolean in its JSON form.
func (a attribute) text() string {
	var s string
	if json.Unmarshal(a.Value, &s) == nil {
		return s
	}
	raw := strings.TrimSpace(string(a.Value))
	if raw == "null" {
		return ""
	}
	return raw
}

// value returns the attribute's value decoded: a string, number or boolean.
func (a attribute) value() any {
	var v any
	if json.Unmarshal(a.Value, &v) != nil {
		return nil
	}
	return v
}

// boolean reads a boolean attribute, which Collibra sends as true or false, or as the text "true" or "false".
func (a attribute) boolean() (bool, bool) {
	switch v := a.value().(type) {
	case bool:
		return v, true
	case string:
		b, err := strconv.ParseBool(strings.TrimSpace(v))
		return b, err == nil
	}
	return false, false
}

// number reads a numeric attribute.
func (a attribute) number() (float64, bool) {
	switch v := a.value().(type) {
	case float64:
		return v, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return f, err == nil
	}
	return 0, false
}

type relation struct {
	ID     string `json:"id"`
	Source ref    `json:"source"`
	Target ref    `json:"target"`
	Type   ref    `json:"type"`
}

type relationType struct {
	ID         string `json:"id"`
	PublicID   string `json:"publicId"`
	Role       string `json:"role"`
	CoRole     string `json:"coRole"`
	SourceType ref    `json:"sourceType"`
	TargetType ref    `json:"targetType"`
}

type responsibility struct {
	ID           string `json:"id"`
	Role         ref    `json:"role"`
	BaseResource ref    `json:"baseResource"`
	Owner        ref    `json:"owner"`
}

type assetType struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	PublicID string `json:"publicId"`
	Parent   *ref   `json:"parent"`
}

type tag struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	AssetsCount int    `json:"assetsCount"`
}

// user holds only the parts of a Collibra user the plugin may record: the name. Email addresses, phone numbers and other contact details in the answer are not decoded.
type user struct {
	ID        string `json:"id"`
	FirstName string `json:"firstName"`
	LastName  string `json:"lastName"`
}

func (u user) fullName() string {
	return strings.TrimSpace(strings.TrimSpace(u.FirstName) + " " + strings.TrimSpace(u.LastName))
}

type userGroup struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// page is a PagedResponse. NextCursor is set on cursor-paged answers while more results remain.
type page[T any] struct {
	Total      int64  `json:"total"`
	Offset     int64  `json:"offset"`
	Limit      int64  `json:"limit"`
	NextCursor string `json:"nextCursor"`
	Results    []T    `json:"results"`
}
