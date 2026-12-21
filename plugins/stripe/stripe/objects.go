package stripe

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
)

// objects.json is the documented fields of Stripe's core objects, taken from components.schemas in spec3.json of Stripe's published OpenAPI description (github.com/stripe/openapi, MIT, release v2608, API version 2026-09-30.endive). Each field keeps its name, a simplified type (an expandable reference is a string ID, a unix-time integer a timestamp, a nested object an object, a list object a list), whether it is nullable and the first sentence of its description with Markdown links reduced to their text; the "object" field is left out. No account is read to build it.
//
//go:embed objects.json
var objectsJSON []byte

type objectField struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Nullable    bool   `json:"nullable"`
	Description string `json:"description,omitempty"`
}

type objectSchema struct {
	Description string        `json:"description"`
	Fields      []objectField `json:"fields"`
}

type objectCatalog struct {
	APIVersion string                  `json:"api_version"`
	Objects    map[string]objectSchema `json:"objects"`
}

var catalog = mustLoadCatalog()

func mustLoadCatalog() objectCatalog {
	var c objectCatalog
	if err := json.Unmarshal(objectsJSON, &c); err != nil {
		panic(fmt.Sprintf("decoding objects.json: %v", err))
	}
	return c
}

// knownObjects is every object the plugin can describe, sorted.
func knownObjects() []string {
	names := make([]string, 0, len(catalog.Objects))
	for name := range catalog.Objects {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// pipelineTable is the table Stripe Data Pipeline and Sigma give an object: its name in the plural.
func pipelineTable(object string) string {
	return object + "s"
}

// objectColumns is an object's documented fields as columns, with id as the primary key.
func objectColumns(object string) []objectColumn {
	schema := catalog.Objects[object]
	cols := make([]objectColumn, 0, len(schema.Fields))
	for _, f := range schema.Fields {
		cols = append(cols, objectColumn{Name: f.Name, DataType: f.Type, Nullable: f.Nullable, PrimaryKey: f.Name == "id", Description: f.Description})
	}
	return cols
}

// objectColumn is one documented field of a Stripe object.
type objectColumn struct {
	Name        string `json:"column_name"`
	DataType    string `json:"data_type"`
	Nullable    bool   `json:"is_nullable"`
	PrimaryKey  bool   `json:"is_primary_key,omitempty"`
	Description string `json:"description,omitempty"`
}
