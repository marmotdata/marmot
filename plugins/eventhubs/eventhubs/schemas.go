package eventhubs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The schema registry is read through its data plane REST API (azure-rest-api-specs, specification/schemaregistry/data-plane, 2023-07-01). That API lists schema groups and the versions of a named schema but not the schemas in a group, so the config names the schemas to read.

const (
	schemaRegistryVersion = "2023-07-01"
	// maxSchemaBytes bounds one schema the plugin reads.
	maxSchemaBytes = 1 << 20
	// maxColumnDepth bounds how deep nested records are flattened into columns.
	maxColumnDepth = 8
)

type registrySchema struct {
	Group      string
	Name       string
	Format     string
	ID         string
	Version    int
	Definition string
	Columns    []pluginsdk.Column
}

// schemaEndpoint is the data plane address of a namespace's schema registry.
func (s *Source) schemaEndpoint(ns string) string {
	if s != nil && s.schemaBase != "" {
		return s.schemaBase
	}
	return "https://" + strings.ToLower(ns) + ".servicebus.windows.net"
}

// readSchema reads the latest version of one schema, with an Entra token for the Event Hubs data plane. A schema that is missing or unreadable fails the run.
func (c *client) readSchema(ctx context.Context, endpoint, group, name string) (*registrySchema, error) {
	token, err := c.accessToken(ctx, dataPlaneScope)
	if err != nil {
		return nil, err
	}
	path := "/$schemaGroups/" + url.PathEscape(group) + "/schemas/" + url.PathEscape(name)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+path+"?api-version="+schemaRegistryVersion, nil)
	if err != nil {
		return nil, fmt.Errorf("building the schema request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("reading schema %s/%s: %w", group, name, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSchemaBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading schema %s/%s: %w", group, name, err)
	}
	if resp.StatusCode != http.StatusOK {
		e := &apiError{Status: resp.StatusCode}
		var body struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &body) == nil {
			e.Code, e.Message = body.Error.Code, body.Error.Message
		}
		return nil, fmt.Errorf("reading schema %s/%s: %w", group, name, e)
	}
	if len(raw) > maxSchemaBytes {
		return nil, fmt.Errorf("reading schema %s/%s: larger than %d bytes", group, name, maxSchemaBytes)
	}
	out := &registrySchema{
		Group:      group,
		Name:       name,
		Format:     formatOf(resp.Header.Get("Content-Type")),
		ID:         resp.Header.Get("Schema-Id"),
		Definition: string(raw),
	}
	out.Version, _ = strconv.Atoi(resp.Header.Get("Schema-Version"))
	switch out.Format {
	case "Avro":
		out.Columns, err = avroColumns(raw)
	case "Json":
		out.Columns, err = jsonSchemaColumns(raw)
	}
	if err != nil {
		return nil, fmt.Errorf("reading schema %s/%s: %w", group, name, err)
	}
	return out, nil
}

// formatOf reads the schema format from the Content-Type the registry answers with: application/json; serialization=Avro, application/json; serialization=Json, text/vnd.ms.protobuf or text/plain for a custom format.
func formatOf(contentType string) string {
	ct := strings.ToLower(contentType)
	switch {
	case strings.Contains(ct, "serialization=avro"):
		return "Avro"
	case strings.Contains(ct, "serialization=json"):
		return "Json"
	case strings.Contains(ct, "protobuf"):
		return "Protobuf"
	}
	return "Custom"
}

// avroColumns turns an Avro record's fields into columns, nested records flattened as parent.child. A union with null is nullable.
func avroColumns(raw []byte) ([]pluginsdk.Column, error) {
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("the Avro schema is not a JSON object: %w", err)
	}
	if root["type"] != "record" {
		return []pluginsdk.Column{}, nil
	}
	cols := []pluginsdk.Column{}
	avroFields(root, "", 0, &cols)
	return cols, nil
}

func avroFields(record map[string]any, prefix string, depth int, cols *[]pluginsdk.Column) {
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
		typ, nullable := avroType(field["type"])
		col := pluginsdk.Column{Name: prefix + name, DataType: typ, Nullable: nullable}
		col.Description, _ = field["doc"].(string)
		if d, ok := field["default"]; ok && d != nil {
			col.Default = d
		}
		*cols = append(*cols, col)
		if nested := avroRecord(field["type"]); nested != nil && depth < maxColumnDepth {
			avroFields(nested, prefix+name+".", depth+1, cols)
		}
	}
}

// avroRecord returns the record a field's type is, alone or in a union with null.
func avroRecord(t any) map[string]any {
	switch v := t.(type) {
	case map[string]any:
		if v["type"] == "record" {
			return v
		}
	case []any:
		var found map[string]any
		for _, m := range v {
			if m == "null" {
				continue
			}
			r, ok := m.(map[string]any)
			if !ok || r["type"] != "record" || found != nil {
				return nil
			}
			found = r
		}
		return found
	}
	return nil
}

func avroType(t any) (string, bool) {
	switch v := t.(type) {
	case string:
		return v, v == "null"
	case []any:
		var parts []string
		nullable := false
		for _, m := range v {
			if m == "null" {
				nullable = true
				continue
			}
			name, _ := avroType(m)
			parts = append(parts, name)
		}
		return strings.Join(parts, " | "), nullable
	case map[string]any:
		if lt, ok := v["logicalType"].(string); ok {
			return lt, false
		}
		switch v["type"] {
		case "array":
			items, _ := avroType(v["items"])
			return "array<" + items + ">", false
		case "map":
			values, _ := avroType(v["values"])
			return "map<" + values + ">", false
		case "record", "enum", "fixed":
			if name, ok := v["name"].(string); ok && name != "" {
				return name, false
			}
			s, _ := v["type"].(string)
			return s, false
		}
		inner, _ := avroType(v["type"])
		return inner, false
	}
	return "unknown", false
}

// jsonSchemaColumns turns a JSON Schema object's properties into columns, in name order, nested objects flattened as parent.child. A property not in required is nullable.
func jsonSchemaColumns(raw []byte) ([]pluginsdk.Column, error) {
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("the JSON schema is not a JSON object: %w", err)
	}
	cols := []pluginsdk.Column{}
	jsonProperties(root, "", 0, &cols)
	return cols, nil
}

func jsonProperties(obj map[string]any, prefix string, depth int, cols *[]pluginsdk.Column) {
	props, _ := obj["properties"].(map[string]any)
	required := map[string]bool{}
	if list, ok := obj["required"].([]any); ok {
		for _, r := range list {
			if s, ok := r.(string); ok {
				required[s] = true
			}
		}
	}
	names := make([]string, 0, len(props))
	for name := range props {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		prop, ok := props[name].(map[string]any)
		if !ok {
			continue
		}
		typ, nullable := jsonType(prop)
		col := pluginsdk.Column{Name: prefix + name, DataType: typ, Nullable: nullable || !required[name]}
		col.Description, _ = prop["description"].(string)
		if d, ok := prop["default"]; ok && d != nil {
			col.Default = d
		}
		*cols = append(*cols, col)
		if typ == "object" && depth < maxColumnDepth {
			jsonProperties(prop, prefix+name+".", depth+1, cols)
		}
	}
}

func jsonType(prop map[string]any) (string, bool) {
	switch v := prop["type"].(type) {
	case string:
		if v == "array" {
			if items, ok := prop["items"].(map[string]any); ok {
				inner, _ := jsonType(items)
				return "array<" + inner + ">", false
			}
		}
		if f, ok := prop["format"].(string); ok && v == "string" {
			return f, false
		}
		return v, false
	case []any:
		var parts []string
		nullable := false
		for _, t := range v {
			s, _ := t.(string)
			if s == "null" {
				nullable = true
				continue
			}
			parts = append(parts, s)
		}
		return strings.Join(parts, " | "), nullable
	}
	if _, ok := prop["$ref"]; ok {
		return "ref", false
	}
	return "any", false
}
