package gitlab

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// A pipeline on the plugin's branch runs that branch's own CI definition, with the project's CI/CD variables, before anyone has reviewed it. So a change to a file that defines CI is refused unless the runner allows it.

const defaultCIConfig = ".gitlab-ci.yml"

// ciConfigPath is the project's CI file, and whether it is in the project itself rather than at a URL or in another project.
func ciConfigPath(p *project) (string, bool) {
	if p.CIConfigPath == "" {
		return defaultCIConfig, true
	}
	if strings.Contains(p.CIConfigPath, "://") || strings.Contains(p.CIConfigPath, "@") {
		return "", false
	}
	return cleanLocal(p.CIConfigPath), true
}

func cleanLocal(p string) string { return strings.TrimLeft(strings.TrimPrefix(p, "./"), "/") }

// isCIPath reports whether a path defines CI by its name alone. Matched without case, as checkouts can be.
func isCIPath(p *project, path string) bool {
	lower := strings.ToLower(path)
	config, local := ciConfigPath(p)
	return strings.HasPrefix(lower, ".gitlab/") || strings.HasSuffix(lower, ".gitlab-ci.yml") || strings.HasSuffix(lower, ".gitlab-ci.yaml") ||
		(local && strings.EqualFold(path, config))
}

func isYAML(path string) bool {
	lower := strings.ToLower(path)
	return strings.HasSuffix(lower, ".yml") || strings.HasSuffix(lower, ".yaml")
}

type lintResult struct {
	Valid      bool   `json:"valid"`
	MergedYAML string `json:"merged_yaml"`
	Includes   []struct {
		Type           string         `json:"type"`
		Location       string         `json:"location"`
		Extra          map[string]any `json:"extra"`
		ContextProject string         `json:"context_project"`
	} `json:"includes"`
}

// checkCIPaths refuses a change to a file that defines CI at commit: one named so, one the CI file includes, or one a job runs as a child pipeline. GitLab resolves the includes itself, and only YAML can be included.
func (e *engine) checkCIPaths(ctx context.Context, w *treeWalker, p *project, commit string, paths []string) error {
	if e.config.Tools.AllowCIChanges {
		return nil
	}
	refuse := func(path string) error {
		return fmt.Errorf("%s is %w, which a pipeline on the new branch would run before anyone reviews it; set tools.allow_ci_changes to allow it", path, ErrCIPath)
	}
	for _, path := range paths {
		if isCIPath(p, path) {
			return refuse(path)
		}
	}
	config, local := ciConfigPath(p)
	if !local || !slices.ContainsFunc(paths, isYAML) {
		return nil
	}
	if entry, err := w.lookupOptional(ctx, commit, config); err != nil || entry == nil {
		return err
	}
	var lint lintResult
	if err := e.client.do(ctx, http.MethodGet, projectPath(p)+"/ci/lint", url.Values{"content_ref": {commit}}, nil, &lint); err != nil {
		return fmt.Errorf("checking which files the project's CI includes: %w", err)
	}
	if !lint.Valid {
		return fmt.Errorf("GitLab finds %s invalid at %s, so it cannot be told which YAML files are %w; set tools.allow_ci_changes to change one anyway", config, shortSHA(commit), ErrCIPath)
	}
	patterns := childPipelineFiles(p, lint.MergedYAML)
	for _, inc := range lint.Includes {
		project, _ := inc.Extra["project"].(string)
		switch {
		case inc.Type == "local" && (inc.ContextProject == "" || strings.EqualFold(inc.ContextProject, p.PathWithNamespace)),
			inc.Type == "file" && strings.EqualFold(project, p.PathWithNamespace):
			patterns = append(patterns, inc.Location)
		}
	}
	for _, path := range paths {
		if slices.ContainsFunc(patterns, func(pattern string) bool { return matchesLocal(pattern, path) }) {
			return refuse(path)
		}
	}
	return nil
}

// childPipelineFiles lists the project's own files that jobs run as child pipelines, which GitLab does not report as includes.
func childPipelineFiles(p *project, merged string) []string {
	var jobs map[string]any
	if yaml.Unmarshal([]byte(merged), &jobs) != nil {
		return nil
	}
	var out []string
	var add func(v any)
	add = func(v any) {
		switch x := v.(type) {
		case string:
			if !strings.Contains(x, "://") {
				out = append(out, x)
			}
		case []any:
			for _, item := range x {
				add(item)
			}
		case map[string]any:
			add(x["local"])
			if other, _ := x["project"].(string); strings.EqualFold(other, p.PathWithNamespace) {
				add(x["file"])
			}
		}
	}
	for _, job := range jobs {
		if j, ok := job.(map[string]any); ok {
			if trigger, ok := j["trigger"].(map[string]any); ok {
				add(trigger["include"])
			}
		}
	}
	return out
}

var wildcard = regexp.MustCompile(`\*\*|\*|\$\{?[A-Za-z_][A-Za-z0-9_]*\}?`)

// matchesLocal reports whether a local include names path. A variable in it may be anything.
func matchesLocal(pattern, path string) bool {
	pattern = cleanLocal(pattern)
	var re strings.Builder
	at := 0
	for _, m := range wildcard.FindAllStringIndex(pattern, -1) {
		re.WriteString(regexp.QuoteMeta(pattern[at:m[0]]))
		if pattern[m[0]:m[1]] == "*" {
			re.WriteString(`[^/]*`)
		} else {
			re.WriteString(`.*`)
		}
		at = m[1]
	}
	re.WriteString(regexp.QuoteMeta(pattern[at:]))
	ok, err := regexp.MatchString(`(?i)^`+re.String()+`$`, path)
	return ok && err == nil
}
