package asset

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// Forms that tools write every day, each with a field or its nullability that must not go missing.
func TestColumns_ReadsWhatToolsReallyWrite(t *testing.T) {
	const note = `{"type":"object","required":["note"],"properties":{"note":{"anyOf":[{"type":"string"},{"type":"null"}]}}}`
	for name, c := range map[string]struct {
		schema map[string]string
		want   []string
	}{
		"an Avro record used a second time by its name": {
			map[string]string{"orders-value": `{"type":"record","name":"Order","fields":[
				{"name":"billing","type":{"type":"record","name":"Address","fields":[{"name":"city","type":"string"}]}},
				{"name":"shipping","type":["null","Address"]}]}`},
			[]string{"billing record not null", "billing.city string not null", "shipping record null", "shipping.city string not null"},
		},
		"a topic with several records, beside its key": {
			map[string]string{
				"orders-key":   `{"type":"record","name":"Key","fields":[{"name":"id","type":"long"}]}`,
				"orders-value": `[{"type":"record","name":"Placed","fields":[{"name":"total","type":"double"}]},{"type":"record","name":"Cancelled","fields":[{"name":"reason","type":"string"}]}]`,
			},
			[]string{"id long not null", "total double not null", "reason string not null"},
		},
		"an optional value as Pydantic writes it": {map[string]string{"value": note}, []string{"note string null"}},
		"an enum behind an allOf, as Pydantic writes it": {
			map[string]string{"value": `{"type":"object","required":["status"],"properties":{"status":{"allOf":[{"$ref":"#/definitions/S"}],"description":"State"}},"definitions":{"S":{"type":"string","enum":["open"]}}}`},
			[]string{"status string not null"},
		},
		"required beside an allOf": {
			map[string]string{"200:application/json": `{"required":["id"],"allOf":[{"type":"object","properties":{"id":{"type":"integer"}}}]}`},
			[]string{"id integer not null"},
		},
		"an answer that is one of several": {
			map[string]string{"200:application/json": `{"oneOf":[{"type":"object","required":["id"],"properties":{"id":{"type":"integer"}}},{"type":"object","required":["error"],"properties":{"error":{"type":"string"}}}]}`},
			[]string{"id integer not null", "error string not null"},
		},
		"an AsyncAPI payload that names its schema's format": {
			map[string]string{"placed_payload": `{"schemaFormat":"application/vnd.apache.avro;version=1.9.0","schema":{"type":"record","name":"Order","fields":[{"name":"id","type":"long"}]}}`},
			[]string{"id long not null"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			for _, c := range Columns(c.schema) {
				null := "unknown"
				if c.Nullable != nil {
					null = map[bool]string{true: "null", false: "not null"}[*c.Nullable]
				}
				got = append(got, c.Name+" "+c.Type+" "+null)
			}
			assert.ElementsMatch(t, c.want, got)
		})
	}
}

// The documents have 10 KB and 70 KB, and a card or an answer waits for as long as one is read.
func TestColumns_IsQuickOnAHostileDocument(t *testing.T) {
	refs := func(n int, to string) string { return strings.TrimSuffix(strings.Repeat(`{"$ref":"`+to+`"},`, n), ",") }
	var properties, required []string
	for i := range 2000 {
		properties, required = append(properties, fmt.Sprintf(`"c%d":{"type":"string"}`, i)), append(required, fmt.Sprintf(`"c%d"`, i))
	}
	for name, doc := range map[string]string{
		"a long reference, followed many times": `{"allOf":[` + refs(200, "#/d") + `],"d":{"allOf":[` + refs(200, "#/l") + `]},"l":{"$ref":"#` + strings.Repeat("/a", 2000) + `"}}`,
		"a wide object, referred to many times": `{"allOf":[` + refs(300, "#/d") + `],"d":{"properties":{` + strings.Join(properties, ",") + `},"required":[` + strings.Join(required, ",") + `]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			Columns(map[string]string{"value": doc})
			assert.Less(t, time.Since(start), time.Second, "%d bytes", len(doc))
		})
	}
}
