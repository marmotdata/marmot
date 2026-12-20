package pulsar

import (
	"encoding/json"
	"strings"
)

// column is one field of a topic's record schema.
type column struct {
	Name        string `json:"column_name"`
	DataType    string `json:"data_type"`
	Nullable    bool   `json:"is_nullable"`
	Description string `json:"description,omitempty"`
}

// recordSchemaTypes are the schema types whose data Pulsar stores as an Avro record definition: Avro itself, JSON and the generated-class form of Protobuf.
var recordSchemaTypes = map[string]bool{"AVRO": true, "JSON": true, "PROTOBUF": true}

// schemaColumns turns a topic schema into columns. Record schemas give one column per field, nested records flattened with dots; primitive, native Protobuf and key/value schemas give none.
func schemaColumns(s *schemaInfo) []column {
	if s == nil || !recordSchemaTypes[strings.ToUpper(s.Type)] {
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(s.Data), &root); err != nil {
		return nil
	}
	if root["type"] != "record" {
		return nil
	}
	var out []column
	appendFields(&out, "", root)
	return out
}

func appendFields(out *[]column, prefix string, record map[string]any) {
	fields, _ := record["fields"].([]any)
	for _, f := range fields {
		field, ok := f.(map[string]any)
		if !ok {
			continue
		}
		name, _ := field["name"].(string)
		if name == "" {
			continue
		}
		dataType, nullable, nested := avroType(field["type"])
		doc, _ := field["doc"].(string)
		*out = append(*out, column{Name: prefix + name, DataType: dataType, Nullable: nullable, Description: doc})
		if nested != nil {
			appendFields(out, prefix+name+".", nested)
		}
	}
}

// avroType names an Avro type for a column, reports whether null is allowed and returns a nested record whose fields become columns of their own.
func avroType(t any) (string, bool, map[string]any) {
	switch v := t.(type) {
	case string:
		return v, v == "null", nil
	case []any:
		nullable := false
		var rest []any
		for _, branch := range v {
			if branch == "null" {
				nullable = true
				continue
			}
			rest = append(rest, branch)
		}
		if len(rest) == 1 {
			name, _, nested := avroType(rest[0])
			return name, nullable, nested
		}
		names := make([]string, 0, len(rest))
		for _, branch := range rest {
			name, _, _ := avroType(branch)
			names = append(names, name)
		}
		return "union<" + strings.Join(names, ",") + ">", nullable, nil
	case map[string]any:
		if logical, ok := v["logicalType"].(string); ok {
			return logical, false, nil
		}
		kind, _ := v["type"].(string)
		switch kind {
		case "record":
			return "record", false, v
		case "array":
			items, _, _ := avroType(v["items"])
			return "array<" + items + ">", false, nil
		case "map":
			values, _, _ := avroType(v["values"])
			return "map<" + values + ">", false, nil
		case "":
			return "unknown", false, nil
		}
		return kind, false, nil
	}
	return "unknown", false, nil
}
