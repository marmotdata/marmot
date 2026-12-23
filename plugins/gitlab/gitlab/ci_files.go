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

// checkCIPaths refuses a change to a file that defines CI at commit: one named so, one a CI file includes, or one a job runs as a child pipeline. Only YAML can be included. When it cannot be told, the change is refused. It returns warnings for the plan.
func (e *engine) checkCIPaths(ctx context.Context, w *treeWalker, p *project, commit string, paths []string) ([]string, error) {
	if e.config.Tools.AllowCIChanges {
		return nil, nil
	}
	if err := e.checkCINames(p, paths); err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(paths, isYAML) {
		return nil, nil
	}
	config, local := ciConfigPath(p)
	if !local {
		return nil, fmt.Errorf("the project's CI file is kept outside it, so it cannot be told which YAML files are %w; set tools.allow_ci_changes to change one anyway", ErrCIPath)
	}
	if entry, err := w.lookupOptional(ctx, commit, config); err != nil || entry == nil {
		return nil, err
	}
	included, err := e.ciPatterns(ctx, w, p, commit, config)
	if err != nil {
		return nil, err
	}
	for _, path := range paths {
		if slices.ContainsFunc(included.own, func(pattern string) bool { return matchesLocal(pattern, path) }) {
			return nil, refuseCI(path)
		}
	}
	var warnings []string
	for _, other := range included.foreignChildren {
		warnings = append(warnings, fmt.Sprintf("the project's CI runs a child pipeline from %s, which can include files of this project; it was not checked whether it includes one changed here", oneLine(other)))
	}
	slices.Sort(warnings)
	return slices.Compact(warnings), nil
}

// ciPatterns lists what the project's CI includes from the project itself. GitLab resolves includes from elsewhere, but reports only those whose rules match as it lints and no child pipelines, so the project's own CI files are read too, whatever the rules in them.
func (e *engine) ciPatterns(ctx context.Context, w *treeWalker, p *project, commit, config string) (*ciIncluded, error) {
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
	found, err := ciIncludes(p, lint.MergedYAML)
	if err != nil {
		return nil, unknown("the CI definition GitLab merged cannot be read")
	}
	for _, inc := range lint.Includes {
		project, _ := inc.Extra["project"].(string)
		switch {
		case inc.Type == "local" && (inc.ContextProject == "" || strings.EqualFold(inc.ContextProject, p.PathWithNamespace)),
			inc.Type == "file" && mayBeOwn(p, project):
			found.own = append(found.own, inc.Location)
		case inc.Type == "component":
			found.own = append(found.own, componentFiles(p, inc.Location)...)
		}
	}

	read := map[string]bool{}
	queue := []string{config}
	for next := 0; ; {
		// The patterns grow as files are read, and each may name more files.
		for ; next < len(found.own); next++ {
			pattern := cleanLocal(found.own[next])
			at := wildcard.FindStringIndex(pattern)
			if at == nil {
				queue = append(queue, pattern)
				continue
			}
			files, err := w.filesUnder(ctx, commit, pattern[:max(strings.LastIndex(pattern[:at[0]], "/"), 0)])
			if err != nil {
				return nil, err
			}
			for _, f := range files {
				if isYAML(f) && matchesLocal(pattern, f) {
					queue = append(queue, f)
				}
			}
		}
		if len(queue) == 0 {
			return &found, nil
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
		found.foreignChildren = append(found.foreignChildren, more.foreignChildren...)
		for _, m := range more.own {
			if !slices.Contains(found.own, m) {
				found.own = append(found.own, m)
			}
		}
	}
}

// ciIncluded is what a CI definition names under any include key: files of this project, and files from elsewhere that run as child pipelines. GitLab looks for what the latter include in this project, and does not report it.
type ciIncluded struct {
	own, foreignChildren []string
}

var errReference = errors.New("an include is a !reference")

// ciIncludes reads the YAML as nodes, since GitLab takes files that do not decode, such as ones with the same key twice.
func ciIncludes(p *project, text string) (ciIncluded, error) {
	var out ciIncluded
	docs := yaml.NewDecoder(strings.NewReader(text))
	for {
		var doc yaml.Node
		err := docs.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err == nil {
			err = out.walk(p, &doc)
		}
		if err != nil {
			return out, err
		}
	}
}

// walk looks for include keys. An alias is not followed, as what it stands for is walked where it is written.
func (c *ciIncluded) walk(p *project, n *yaml.Node) error {
	for i, child := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 1 {
			var err error
			switch n.Content[i-1].Value {
			case "include":
				err = c.add(p, child, false, map[*yaml.Node]bool{})
			case "trigger":
				for _, include := range fieldsOf(child)["include"] {
					err = errors.Join(err, c.add(p, include, true, map[*yaml.Node]bool{}))
				}
			}
			if err != nil {
				return err
			}
		}
		if err := c.walk(p, child); err != nil {
			return err
		}
	}
	return nil
}

// fieldsOf returns every value a mapping has for each key, merged mappings included. Which of several GitLab takes does not matter, as any of them may name a file.
func fieldsOf(n *yaml.Node) map[string][]*yaml.Node {
	fields, seen := map[string][]*yaml.Node{}, map[*yaml.Node]bool{}
	var collect func(n *yaml.Node)
	collect = func(n *yaml.Node) {
		if n.Kind == yaml.AliasNode {
			n = n.Alias
		}
		if seen[n] {
			return
		}
		seen[n] = true
		if n.Kind == yaml.SequenceNode {
			for _, item := range n.Content {
				collect(item)
			}
		}
		if n.Kind != yaml.MappingNode {
			return
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			key, v := n.Content[i].Value, n.Content[i+1]
			if key == "<<" {
				collect(v)
				continue
			}
			if v.Kind == yaml.AliasNode {
				v = v.Alias
			}
			fields[key] = append(fields[key], v)
		}
	}
	collect(n)
	return fields
}

// add records what one include value names. child says a job runs it as a child pipeline.
func (c *ciIncluded) add(p *project, n *yaml.Node, child bool, seen map[*yaml.Node]bool) error {
	if seen[n] {
		return nil
	}
	seen[n] = true
	foreign := func(from string) {
		if child {
			c.foreignChildren = append(c.foreignChildren, from)
		}
	}
	switch {
	case n.Tag == "!reference":
		return errReference
	case n.Kind == yaml.AliasNode:
		return c.add(p, n.Alias, child, seen)
	case n.Kind == yaml.ScalarNode && strings.Contains(n.Value, "://"):
		foreign(n.Value)
	case n.Kind == yaml.ScalarNode && n.Tag != "!!null":
		c.own = append(c.own, n.Value)
	case n.Kind == yaml.SequenceNode:
		for _, item := range n.Content {
			if err := c.add(p, item, child, seen); err != nil {
				return err
			}
		}
	case n.Kind == yaml.MappingNode:
		fields := fieldsOf(n)
		files := fields["local"]
		for _, remote := range fields["remote"] {
			foreign(remote.Value)
		}
		for _, component := range fields["component"] {
			own := componentFiles(p, component.Value)
			if c.own = append(c.own, own...); own == nil {
				foreign(component.Value)
			}
		}
		for _, project := range fields["project"] {
			if mayBeOwn(p, project.Value) {
				files = append(files, fields["file"]...)
			}
			if !isOwn(p, project.Value) {
				foreign(project.Value)
			}
		}
		for _, file := range files {
			if err := c.add(p, file, child, seen); err != nil {
				return err
			}
		}
	}
	return nil
}

func isOwn(p *project, name string) bool {
	return name == "$CI_PROJECT_PATH" || name == "${CI_PROJECT_PATH}" || strings.EqualFold(strings.Trim(name, "/"), p.PathWithNamespace)
}

// mayBeOwn reports whether a project named in CI is this one. A variable in the name may be anything.
func mayBeOwn(p *project, name string) bool {
	return strings.Contains(name, "$") || isOwn(p, name)
}

// componentFiles are the files a CI/CD component named <host>/<project>/<name>@<version> can be in, when the project is this one.
func componentFiles(p *project, address string) []string {
	address, _, _ = strings.Cut(address, "@")
	at := strings.LastIndex(address, "/")
	if at < 0 {
		return nil
	}
	where, name := address[:at], address[at+1:]
	// One variable can hold host and project both.
	if _, project, ok := strings.Cut(where, "/"); ok {
		where = project
	}
	if !mayBeOwn(p, where) {
		return nil
	}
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
