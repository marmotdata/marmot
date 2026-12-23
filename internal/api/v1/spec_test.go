package v1

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The generated Go client wraps a named type that has a description of its own in a struct. It cannot read that from anything but an object, so an answer with such a field fails as a whole.
func TestEveryDescribedFieldCanBeReadByTheGoSDK(t *testing.T) {
	raw, err := os.ReadFile("../../../docs/swagger.json")
	require.NoError(t, err)
	type property struct {
		AllOf []struct {
			Ref string `json:"$ref"`
		} `json:"allOf"`
	}
	var spec struct {
		Definitions map[string]struct {
			Type       string              `json:"type"`
			Properties map[string]property `json:"properties"`
		} `json:"definitions"`
	}
	require.NoError(t, json.Unmarshal(raw, &spec))
	require.NotEmpty(t, spec.Definitions)
	for name, d := range spec.Definitions {
		for field, p := range d.Properties {
			for _, of := range p.AllOf {
				to := strings.TrimPrefix(of.Ref, "#/definitions/")
				assert.Equal(t, "object", spec.Definitions[to].Type, `%s.%s is a %s: give the field swaggertype:"string" and its enums, or replace the type in .swaggo when another module defines it`, name, field, to)
			}
		}
	}
}
