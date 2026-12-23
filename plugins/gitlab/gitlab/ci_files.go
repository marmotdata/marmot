package gitlab

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// A pipeline on the plugin's branch runs that branch's own CI definition, with the project's CI/CD variables, before anyone has reviewed it. So a change to a file that defines CI is refused unless the runner allows it.

const (
	defaultCIConfig = ".gitlab-ci.yml"
	// maxCIFiles bounds the CI files read to find what they include.
	maxCIFiles = 100
)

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

func refuseCI(path string) error {
	return fmt.Errorf("%s is %w, which a pipeline on the new branch would run before anyone reviews it; set tools.allow_ci_changes to allow it", path, ErrCIPath)
}

// checkCINames refuses a path whose name alone says it defines CI, before anything is read.
func (e *engine) checkCINames(p *project, paths []string) error {
	for _, path := range paths {
		if isCIPath(p, path) && !e.config.Tools.AllowCIChanges {
			return refuseCI(path)
		}
	}
	return nil
}

// checkCIPaths refuses a change to a file that defines CI at commit: one named so, one a CI file includes, or one a job runs as a child pipeline. Only YAML can be included. When it cannot be told, the change is refused.
func (e *engine) checkCIPaths(ctx context.Context, w *treeWalker, p *project, commit string, paths []string) error {
	if e.config.Tools.AllowCIChanges {
		return nil
	}
	if err := e.checkCINames(p, paths); err != nil {
		return err
	}
	if !slices.ContainsFunc(paths, isYAML) {
		return nil
	}
	config, local := ciConfigPath(p)
	if !local {
		return fmt.Errorf("the project's CI file is kept outside it, so it cannot be told which YAML files are %w; set tools.allow_ci_changes to change one anyway", ErrCIPath)
	}
	if entry, err := w.lookupOptional(ctx, commit, config); err != nil || entry == nil {
		return err
	}
	patterns, err := e.ciPatterns(ctx, w, p, commit, config)
	if err != nil {
		return err
	}
	for _, path := range paths {
		if slices.ContainsFunc(patterns, func(pattern string) bool { return matchesLocal(pattern, path) }) {
			return refuseCI(path)
		}
	}
	return nil
}

// ciPatterns lists what the project's CI includes from the project itself. GitLab resolves includes from elsewhere, but reports only those whose rules match as it lints and no child pipelines, so the project's own CI files are read too, whatever the rules in them.
func (e *engine) ciPatterns(ctx context.Context, w *treeWalker, p *project, commit, config string) ([]string, error) {
	unknown := func(why string) error {
		return fmt.Errorf("%s at %s, so it cannot be told which YAML files are %w; set tools.allow_ci_changes to change one anyway", why, shortSHA(commit), ErrCIPath)
	}
	var lint lintResult
	if err := e.client.do(ctx, http.MethodGet, projectPath(p)+"/ci/lint", url.Values{"content_ref": {commit}}, nil, &lint); err != nil {
		return nil, fmt.Errorf("checking which files the project's CI includes: %w", err)
	}
	if !lint.Valid {
		return nil, unknown("GitLab finds " + config + " invalid")
	}
	if lint.MergedYAML == "" || lint.Includes == nil {
		return nil, unknown("GitLab does not say what " + config + " includes")
	}
	patterns, err := ciIncludes(p, lint.MergedYAML)
	if err != nil {
		return nil, unknown("the CI definition GitLab merged cannot be read")
	}
	for _, inc := range lint.Includes {
		project, _ := inc.Extra["project"].(string)
		switch {
		case inc.Type == "local" && (inc.ContextProject == "" || strings.EqualFold(inc.ContextProject, p.PathWithNamespace)),
			inc.Type == "file" && mayBeOwn(p, project):
			patterns = append(patterns, inc.Location)
		case inc.Type == "component":
			patterns = append(patterns, componentFiles(p, inc.Location)...)
		}
	}

	read := map[string]bool{}
	queue := []string{config}
	for next := 0; ; {
		// The patterns grow as files are read, and each may name more files.
		for ; next < len(patterns); next++ {
			if !wildcard.MatchString(patterns[next]) {
				queue = append(queue, cleanLocal(patterns[next]))
				continue
			}
			files, err := w.allFiles(ctx, commit)
			if err != nil {
				return nil, err
			}
			for _, f := range files {
				if isYAML(f) && matchesLocal(patterns[next], f) {
					queue = append(queue, f)
				}
			}
		}
		if len(queue) == 0 {
			return patterns, nil
		}
		path := queue[0]
		queue = queue[1:]
		if read[path] {
			continue
		}
		if read[path] = true; len(read) > maxCIFiles {
			return nil, unknown(fmt.Sprintf("the project's CI is made of more than %d files", maxCIFiles))
		}
		entry, err := w.lookupOptional(ctx, commit, path)
		if err != nil {
			return nil, err
		}
		if entry == nil {
			continue
		}
		text, err := w.text(ctx, entry, path, maxFileBytesCeiling)
		if err != nil {
			return nil, unknown(err.Error())
		}
		more, err := ciIncludes(p, text)
		if err != nil {
			return nil, unknown("the CI file " + path + " cannot be read")
		}
		for _, m := range more {
			if !slices.Contains(patterns, m) {
				patterns = append(patterns, m)
			}
		}
	}
}

// ciIncludes lists the project's own files a CI definition names under any include key: its own includes and those of child pipelines.
func ciIncludes(p *project, text string) ([]string, error) {
	var out []string
	var add, walk func(v any)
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
			if other, _ := x["project"].(string); other != "" && mayBeOwn(p, other) {
				add(x["file"])
			}
			if component, _ := x["component"].(string); component != "" {
				out = append(out, componentFiles(p, component)...)
			}
		}
	}
	walk = func(v any) {
		switch x := v.(type) {
		case []any:
			for _, item := range x {
				walk(item)
			}
		case map[any]any:
			for _, item := range x {
				walk(item)
			}
		case map[string]any:
			add(x["include"])
			for _, item := range x {
				walk(item)
			}
		}
	}
	docs := yaml.NewDecoder(strings.NewReader(text))
	for {
		var doc any
		err := docs.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		walk(doc)
	}
}

// mayBeOwn reports whether a project named in CI is this one. A variable in the name may be anything.
func mayBeOwn(p *project, name string) bool {
	return strings.Contains(name, "$") || strings.EqualFold(strings.Trim(name, "/"), p.PathWithNamespace)
}

// componentFiles are the files a CI/CD component named <host>/<project>/<name>@<version> can be in, when the project is this one.
func componentFiles(p *project, address string) []string {
	address, _, _ = strings.Cut(address, "@")
	_, rest, _ := strings.Cut(address, "/")
	at := strings.LastIndex(rest, "/")
	if at < 0 || !mayBeOwn(p, rest[:at]) {
		return nil
	}
	name := rest[at+1:]
	return []string{"templates/" + name + ".yml", "templates/" + name + "/template.yml"}
}

var wildcard = regexp.MustCompile(`\*\*|\*|\$\[\[.*?\]\]|\$\{?[A-Za-z_][A-Za-z0-9_]*\}?`)

// matchesLocal reports whether a local include names path. A variable or input in it may be anything.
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
