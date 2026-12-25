package assistant

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAnAnswerOfTheAPITellsOnlyNamesAndTypesOfColumns(t *testing.T) {
	for name, tt := range map[string]struct{ schema, want string }{
		"a list of columns":        {`[{"column_name":"kind","data_type":"enum('canary','x')","comment":"canary"},{"column_name":"size","data_type":"text","allowed_values":["canary"]}]`, "kind enum, size text"},
		"JSON Schema":              {`{"type":"object","properties":{"in":{"type":"object","properties":{"kind":{"type":"string","enum":["canary"],"examples":["canary"]}}}}}`, "in.kind string"},
		"Avro":                     {`{"type":"record","name":"R","fields":[{"name":"kind","type":{"type":"enum","name":"K","symbols":["canary"]},"doc":"canary"}]}`, "kind enum"},
		"defaults":                 {`[{"column_name":"kind","data_type":"text","column_default":"'canary'","default_expression":"canary"}]`, "kind text"},
		"defaults in JSON Schema":  {`{"type":"object","properties":{"kind":{"type":"string","default":"canary","const":"canary","examples":["canary"]}}}`, "kind string"},
		"default of an Avro enum":  {`{"type":"record","name":"R","fields":[{"name":"kind","default":"canary","type":{"type":"enum","name":"K","symbols":["canary"],"default":"canary"}}]}`, "kind enum"},
		"Protobuf":                 {"syntax = \"proto3\";\nenum Kind { canary = 0; }", schemaLeftOut},
		"GraphQL on a line":        {"enum Kind { canary }", schemaLeftOut},
		"YAML without an enum":     {"example: canary", schemaLeftOut},
		"Protobuf without an enum": {"// canary\nmessage M {}", schemaLeftOut},
		"XML":                      {`<enumeration value="canary"/>`, schemaLeftOut},
		"YAML":                     {"kind:\n  enum:\n    - canary", schemaLeftOut},
		"a sample row":             {`{"kind":"canary"}`, schemaLeftOut},
		"sample rows":              {`[{"kind":"canary"}]`, schemaLeftOut},
		"a type by itself":         {`Enum8('canary' = 1)`, "kind Enum8"},
	} {
		asset := map[string]any{"id": "a", "rows": json.Number("12345678901234567"), "schema": map[string]string{"kind": tt.schema}}
		for where, answer := range map[string]any{"an asset": asset, "a list": map[string]any{"assets": []any{asset}}, "lineage": map[string]any{"nodes": []any{map[string]any{"asset": asset}}}} {
			body, err := json.Marshal(answer)
			if err != nil {
				t.Fatal(err)
			}
			got := describeAnswer(t.Context(), nil, "/api/v1/assets/a", &apiResult{Status: 200, Body: body})
			if strings.Contains(got, "canary") || !strings.Contains(got, tt.want) || !strings.Contains(got, "12345678901234567") || !strings.HasSuffix(got, columnsTold) {
				t.Errorf("%s, %s: %s", name, where, got)
			}
		}
	}
	for _, other := range []string{`{"id":"p","schema":{"type":"object","properties":{}},"note":"the 'canary' one"}`, `{"id":"s","schema":"public"}`, `not JSON`} {
		if got := describeAnswer(t.Context(), nil, "/api/v1/x", &apiResult{Status: 200, Body: []byte(other)}); got != "HTTP 200\n"+other {
			t.Errorf("an answer without an asset's schema has changed: %s", got)
		}
	}
}

// The words the card for an asset leaves out are left out of an answer too, whichever way it is asked for them.
func TestAnAnswerOfTheAPIHasTheWordsOfAColumnThatTheCardHas(t *testing.T) {
	const marks = `[{"schema":"columns","path":"kind","pii":true,"certified":false,"description":"such as canary","glossary_terms":[{"id":"1","name":"Canary"}]},{"schema":"columns","path":"size","pii":false,"certified":true,"description":"in litres","glossary_terms":[]}]`
	const whole = `{"id":"a/b","mrn":"mrn://table/clickhouse/runs","name":"runs","schema":{"columns":"[{\"column_name\":\"kind\",\"data_type\":\"text\"},{\"column_name\":\"size\",\"data_type\":\"text\"}]"},"field_annotations":` + marks + `}`
	for name, tt := range map[string]struct {
		terms string
		size  bool
	}{
		"one is marked":          {`[]`, true},
		"the whole is held":      {`[{"term_name":"Personal data"}]`, false},
		"nobody knows its terms": {`{`, false},
	} {
		tr := &transport{api: &fakeAPI{get: map[string]string{"/api/v1/assets/a/b": whole, "/api/v1/assets/terms/a/b": tt.terms}}, token: "t"}
		for where, answer := range map[string][2]string{
			"the asset":   {"/api/v1/assets/a%2Fb", whole},
			"its markers": {"/api/v1/assets/field-annotations/a%2Fb?x=1", `{"annotations":` + marks + `}`},
		} {
			got := describeAnswer(t.Context(), tr, answer[0], &apiResult{Status: 200, Body: []byte(answer[1])})
			if strings.Contains(strings.ToLower(got), "canary") || !strings.Contains(got, wordsLeftOut) || strings.Contains(got, "in litres") != tt.size || !strings.Contains(got, `"pii":true`) {
				t.Errorf("%s, %s: %s", name, where, got)
			}
		}
	}
}

func TestAnAnswerOfTheAPIHasTheSQLOfATableWithoutListedValues(t *testing.T) {
	const ddl = "CREATE TABLE lab.r (`kind` Enum8('canary' = 1, 'it\\'s' = 2) DEFAULT 'x') ENGINE = Log"
	body, err := json.Marshal(map[string]any{"assets": []any{map[string]any{"id": "a", "query": ddl, "metadata": map[string]any{"ddl": ddl}}}})
	if err != nil {
		t.Fatal(err)
	}
	got := describeAnswer(t.Context(), nil, "/api/v1/assets/search?q=x", &apiResult{Status: 200, Body: body})
	if strings.Contains(got, "canary") || strings.Count(got, "`kind` Enum8 DEFAULT 'x') ENGINE = Log") != 2 {
		t.Error(got)
	}
	const said = `{"accepted_values":[{"column":"kind","values":["canary"],"source":"dbt","tested":"2026-12-03"}],"ddl":"kind text CHECK (kind IN ('canary'))"}`
	const asset = `{"id":"a","metadata":` + said + `,"sources":[{"name":"dbt","properties":{"metadata":` + said + `,"schema":{"columns":"[{\"name\":\"kind\",\"type\":\"text\",\"allowed_values\":[\"canary\"]}]"}}}]}`
	got = describeAnswer(t.Context(), nil, "/api/v1/assets/a", &apiResult{Status: 200, Body: []byte(asset)})
	if strings.Contains(got, "canary") || strings.Count(got, `"column":"kind"`) != 2 || strings.Count(got, "kind text CHECK (left out)") != 2 {
		t.Error(got)
	}
	if got := describeAnswer(t.Context(), nil, "/api/v1/query/history", &apiResult{Status: 200, Body: body}); !strings.Contains(got, "canary") {
		t.Errorf("a query somebody ran is theirs: %s", got)
	}
	const words = `{"id":"t","definition":"A set (\"open\" or \"shut\") of states. More.","user_description":"enum('a' or b) kept"}`
	if got := describeAnswer(t.Context(), nil, "/api/v1/glossary/t", &apiResult{Status: 200, Body: []byte(words)}); got != "HTTP 200\n"+words {
		t.Errorf("what people wrote has changed: %s", got)
	}
	if got := describeAnswer(t.Context(), nil, "/api/v1/assets/search", &apiResult{Status: 200, Body: body[:len(body)-9]}); strings.Contains(got, "canary") || !strings.Contains(got, answerLeftOut) {
		t.Errorf("an answer that was cut: %s", got)
	}
}
