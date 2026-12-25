package assistant

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/marmotdata/marmot/internal/core/asset"
)

// withoutListedValues is an answer of the API whose asset schemas do not say which values a column may hold. The answer has every column as its source describes it, held or not, and fetch tells the values of those that are not held.
func withoutListedValues(body []byte) []byte {
	if !bytes.Contains(body, []byte(`"schema"`)) {
		return body
	}
	doc, ok := decoded(body)
	if !ok {
		return body
	}
	changed := false
	eachObject(doc, func(o map[string]any) bool {
		schemas, _ := o["schema"].(map[string]any)
		for key, v := range schemas {
			raw, _ := v.(string)
			if plain := schemaWithoutValues(raw); plain != raw {
				schemas[key], changed = plain, true
			}
		}
		return true
	})
	if out, ok := encoded(doc); changed && ok {
		return out
	}
	return body
}

// schemaWithoutValues is one schema of an asset without the values it lists: a document in JSON, or a column's type by itself.
func schemaWithoutValues(raw string) string {
	doc, ok := decoded([]byte(raw))
	if !ok {
		if strings.Contains(raw, "\n") {
			return raw
		}
		return asset.TypeAlone(raw)
	}
	changed := false
	eachObject(doc, func(o map[string]any) bool {
		for key, v := range o {
			switch v := v.(type) {
			case []any:
				if key == "allowed_values" || key == "enum" || key == "symbols" {
					delete(o, key)
					changed = true
				}
			case string:
				if plain := asset.TypeAlone(v); strings.HasSuffix(key, "type") && plain != v {
					o[key], changed = plain, true
				}
			}
		}
		return true
	})
	if out, ok := encoded(doc); changed && ok {
		return string(out)
	}
	return raw
}

func decoded(raw []byte) (doc any, ok bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return doc, dec.Decode(&doc) == nil && !dec.More()
}

func encoded(doc any) ([]byte, bool) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	err := enc.Encode(doc)
	return bytes.TrimSpace(b.Bytes()), err == nil
}
