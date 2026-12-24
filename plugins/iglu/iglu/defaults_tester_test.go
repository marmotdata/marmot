package iglu

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The form for a new pipeline writes every default of the spec, so a config of the address and the defaults alone must be valid.
func TestValidateTakesTheDefaultsOfItsOwnForm(t *testing.T) {
	warehouse := map[string]any{}
	for _, field := range Meta().ConfigSpec {
		if field.Name != "warehouse" {
			continue
		}
		for _, f := range field.Fields {
			if f.Default != nil {
				warehouse[f.Name] = f.Default
			}
		}
	}
	if _, err := (&Source{}).Validate(pluginsdk.RawConfig{"url": "https://example.com", "warehouse": warehouse}); err != nil {
		t.Errorf("warehouse %v: %v", warehouse, err)
	}
}
