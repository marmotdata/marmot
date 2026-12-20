package azuredevops

import (
	"encoding/json"
	"fmt"
	"strings"

	"sigs.k8s.io/yaml"
)

// repoResource is one entry of a YAML pipeline's resources.repositories.
type repoResource struct {
	Alias string `json:"repository"`
	Type  string `json:"type"`
	Name  string `json:"name"`
}

// pipelineParam is one entry of a YAML pipeline's top-level parameters.
type pipelineParam struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Default any    `json:"default"`
	Values  []any  `json:"values"`
}

type pipelineYAML struct {
	Resources struct {
		Repositories []repoResource `json:"repositories"`
	} `json:"resources"`
	Parameters []pipelineParam `json:"parameters"`
}

// parsePipeline reads the parts of a pipeline YAML file the plugin uses. Templates it extends or includes are not followed: they live in other files, possibly in other repositories (R-PLUGIN-7).
func parsePipeline(text string) (*pipelineYAML, error) {
	data, err := yaml.YAMLToJSON([]byte(text))
	if err != nil {
		return nil, fmt.Errorf("parsing the pipeline YAML: %w", err)
	}
	var p pipelineYAML
	// A file whose top level is not a mapping, or whose sections have another shape, carries nothing the plugin reads.
	if err := json.Unmarshal(data, &p); err != nil {
		var top any
		if json.Unmarshal(data, &top) == nil {
			if _, ok := top.(map[string]any); !ok {
				return &pipelineYAML{}, nil
			}
		}
		return nil, fmt.Errorf("reading the pipeline YAML: %w", err)
	}
	return &p, nil
}

// pipelineKeys are top-level keys only a pipeline or a pipeline template has. A dbt or Kubernetes YAML file has none of them.
var pipelineKeys = []string{"steps", "jobs", "stages", "extends", "trigger", "pr", "resources", "pool"}

// looksLikePipeline reports whether a file's text parses as YAML with a pipeline's top-level keys, which is how a template another pipeline includes is recognised. A YAML file that does not parse counts as one.
func looksLikePipeline(path, text string) bool {
	lower := strings.ToLower(path)
	if !strings.HasSuffix(lower, ".yml") && !strings.HasSuffix(lower, ".yaml") {
		return false
	}
	// A file that does not parse as a mapping cannot be told apart, so it counts as one.
	data, err := yaml.YAMLToJSON([]byte(text))
	if err != nil {
		return true
	}
	var top map[string]any
	if json.Unmarshal(data, &top) != nil {
		return top != nil || strings.TrimSpace(text) != ""
	}
	for _, k := range pipelineKeys {
		if _, ok := top[k]; ok {
			return true
		}
	}
	return false
}
