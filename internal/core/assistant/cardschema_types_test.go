package assistant_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	actionsapi "github.com/marmotdata/marmot/internal/api/v1/actions"
	tasksapi "github.com/marmotdata/marmot/internal/api/v1/tasks"
	"github.com/marmotdata/marmot/internal/core/assistant"
)

// schema is as much of a card's JSON Schema as is held to the Go type the card is sent from.
type schema struct {
	Type        any                `json:"type"`
	Ref         string             `json:"$ref"`
	Format      string             `json:"format"`
	Enum        []string           `json:"enum"`
	Required    []string           `json:"required"`
	Properties  map[string]*schema `json:"properties"`
	Additional  json.RawMessage    `json:"additionalProperties"`
	Items       *schema            `json:"items"`
	Definitions map[string]*schema `json:"definitions"`
}

// TestCardsMatchTheirSchemas holds the schemas of the cards Ask Marmot shows (web/marmot/src/lib/assistant/schemas) to the types they are sent from, both ways: the same fields, of the same types, required where the server always sends them. The messages that have no type are held to theirs in cardschema_test.go.
func TestCardsMatchTheirSchemas(t *testing.T) {
	for name, sent := range map[string]reflect.Type{
		"query": reflect.TypeFor[assistant.QueryCard](),
		"items": reflect.TypeFor[struct {
			Items []assistant.Item `json:"items"`
		}](),
		"change":      reflect.TypeFor[assistant.Action](),
		"agent-draft": reflect.TypeFor[tasksapi.AgentDraftCard](),
		"tool-change": reflect.TypeFor[actionsapi.Action](),
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "..", "..", "web", "marmot", "src", "lib", "assistant", "schemas", name+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var root schema
			if err := json.Unmarshal(raw, &root); err != nil {
				t.Fatal(err)
			}
			c := comparer{t: t, definitions: root.Definitions, used: map[string]bool{}}
			c.compare(name, &root, sent, "")
			for def := range root.Definitions {
				if !c.used[def] {
					t.Errorf("the definition %s is not used", def)
				}
			}
		})
	}
}

type comparer struct {
	t           *testing.T
	definitions map[string]*schema
	used        map[string]bool
}

func (c *comparer) compare(at string, s *schema, sent reflect.Type, enums string) {
	c.t.Helper()
	if s == nil {
		c.t.Errorf("%s: the schema says nothing of it", at)
		return
	}
	if name, ok := strings.CutPrefix(s.Ref, "#/definitions/"); ok {
		if s = c.definitions[name]; s == nil {
			c.t.Errorf("%s: no definition %s", at, name)
			return
		}
		if c.used[name] {
			return
		}
		c.used[name] = true
	}
	if sent.Kind() == reflect.Pointer {
		sent = sent.Elem()
	}
	// What a plugin or a request holds is not the server's to say, and is shown as JSON under Details
	if sent == reflect.TypeFor[json.RawMessage]() || sent.Kind() == reflect.Interface {
		return
	}
	kind := map[reflect.Kind]string{reflect.String: "string", reflect.Bool: "boolean", reflect.Int: "integer", reflect.Int64: "integer", reflect.Slice: "array", reflect.Map: "object", reflect.Struct: "object"}[sent.Kind()]
	if sent == reflect.TypeFor[time.Time]() {
		kind = "string"
		if s.Format != "date-time" {
			c.t.Errorf("%s: a time has the format date-time in the schema, not %q", at, s.Format)
		}
	}
	types, ok := s.Type.([]any)
	if !ok {
		types = []any{s.Type}
	}
	if kind == "" || !slices.Contains(types, any(kind)) {
		c.t.Errorf("%s: %s is sent and the schema has %v", at, sent, s.Type)
		return
	}
	switch {
	case sent.Kind() == reflect.Slice:
		c.compare(at+"[]", s.Items, sent.Elem(), enums)
	case sent.Kind() == reflect.Map && sent.Elem().Kind() != reflect.Interface:
		var values *schema
		if s.Additional != nil && json.Unmarshal(s.Additional, &values) != nil {
			c.t.Errorf("%s: additionalProperties has to say what the values are", at)
			return
		}
		c.compare(at+"{}", values, sent.Elem(), "")
	case sent.Kind() == reflect.Struct && kind == "object":
		if string(s.Additional) != "false" {
			c.t.Errorf("%s: the schema has to refuse fields it does not name", at)
		}
		fields := map[string]reflect.StructField{}
		var required []string
		for _, f := range reflect.VisibleFields(sent) {
			name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
			if f.Anonymous || !f.IsExported() || name == "-" {
				continue
			}
			fields[name] = f
			if !strings.Contains(opts, "omitempty") {
				required = append(required, name)
			}
		}
		if got, want := slices.Sorted(maps.Keys(s.Properties)), slices.Sorted(maps.Keys(fields)); !slices.Equal(got, want) {
			c.t.Errorf("%s: the schema has the fields %v and the server sends %v", at, got, want)
			return
		}
		if got, want := slices.Sorted(slices.Values(s.Required)), slices.Sorted(slices.Values(required)); !slices.Equal(got, want) {
			c.t.Errorf("%s: the schema requires %v and the server always sends %v", at, got, want)
		}
		for name, f := range fields {
			c.compare(at+"."+name, s.Properties[name], f.Type, f.Tag.Get("enums"))
		}
	case enums != "" && !slices.Equal(s.Enum, strings.Split(enums, ",")):
		c.t.Errorf("%s: the schema has the values %v and the server %s", at, s.Enum, enums)
	}
}
