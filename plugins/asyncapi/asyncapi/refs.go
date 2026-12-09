package asyncapi

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	asyncapi "github.com/charlie-haley/asyncapi-go"
	"github.com/charlie-haley/asyncapi-go/spec"
	"github.com/rs/zerolog/log"
	"sigs.k8s.io/yaml"
)

// parseSpecFile parses an AsyncAPI file and follows only $refs within the same document, so cataloguing a spec never reaches beyond the spec itself.
func parseSpecFile(path string) (spec.Document, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading file: %w", err)
	}

	trimmed := strings.TrimSpace(string(data))
	if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
		if data, err = yaml.YAMLToJSON(data); err != nil {
			return nil, fmt.Errorf("converting YAML to JSON: %w", err)
		}
	}

	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parsing JSON: %w", err)
	}

	dropped := 0
	raw = dropExternalRefs(raw, &dropped)
	if dropped > 0 {
		log.Warn().Str("path", path).Int("refs", dropped).Msg("Left $refs outside the spec unresolved; only refs within the same document are followed")
	}

	cleaned, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("encoding spec: %w", err)
	}

	return asyncapi.ParseFromJSON(cleaned)
}

// dropExternalRefs removes every $ref that does not start with "#" and counts it in dropped, leaving any sibling keys in place so the field stays in the spec unresolved.
func dropExternalRefs(v any, dropped *int) any {
	switch val := v.(type) {
	case map[string]any:
		if ref, ok := val["$ref"].(string); ok && !strings.HasPrefix(ref, "#") {
			*dropped++
			delete(val, "$ref")
		}
		for k, child := range val {
			val[k] = dropExternalRefs(child, dropped)
		}
		return val
	case []any:
		for i, child := range val {
			val[i] = dropExternalRefs(child, dropped)
		}
		return val
	default:
		return v
	}
}
