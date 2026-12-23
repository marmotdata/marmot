package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// A pull request from a branch in the same repository runs that branch's own workflows and actions, with the repository's secrets, before anyone reviews it. So a change to a file that defines CI is refused unless the runner allows it.

// maxCIFiles bounds the workflows, and the actions, read to find what they run.
const maxCIFiles = 300

// errNotYAML is a file GitHub cannot run either, or a link or a file too large to be one.
var errNotYAML = errors.New("not YAML")

// ciNames are files that define what an action, another CI system or a codespace runs, whatever directory they are in.
var ciNames = []string{
	"action.yml", "action.yaml", ".travis.yml", ".gitlab-ci.yml", ".cirrus.yml", ".drone.yml", ".drone.yaml", ".drone.star", ".drone.jsonnet", ".cirrus.star", "atlantis.yaml", "netlify.toml", "vercel.json", "codemagic.yml", "screwdriver.yaml", ".zuul.yaml", ".readthedocs.yaml", ".pre-commit-config.yaml", ".woodpecker.yml", ".woodpecker.yaml", "appveyor.yml", ".appveyor.yml",
	"azure-pipelines.yml", "azure-pipelines.yaml", "bitbucket-pipelines.yml", "bitrise.yml", "buildspec.yml", "buildspec.yaml", "cloudbuild.yml", "cloudbuild.yaml", "cloudbuild.json",
	"jenkinsfile", "codemagic.yaml", ".devcontainer.json",
}

var ciDirs = []string{".github", ".circleci", ".buildkite", ".woodpecker", ".semaphore", ".tekton", ".gitlab", ".devcontainer", ".teamcity", ".harness", ".azure-pipelines"}

// isCIPath reports whether a path defines CI by its name alone. Matched without case so no spelling slips past on a case-insensitive checkout.
func isCIPath(p string) bool {
	lower := strings.ToLower(p)
	base := path.Base(lower)
	top, _, nested := strings.Cut(lower, "/")
	return (nested && slices.Contains(ciDirs, top)) || slices.Contains(ciNames, base) ||
		strings.HasPrefix(base, "jenkinsfile.") || strings.HasSuffix(base, ".jenkinsfile") || (strings.HasPrefix(base, "azure-pipelines") && slices.Contains([]string{".yml", ".yaml"}, path.Ext(base)))
}

func refuseCI(p, why string) error {
	return fmt.Errorf("%s is %w%s, which a pull request from this repository would run unreviewed with its secrets; set tools.allow_ci_changes to allow it: %w", p, ErrCIPath, why, ErrOutOfScope)
}

// checkCIPath refuses a path whose name alone says it defines CI, before anything is read.
func (e *engine) checkCIPath(p string) error {
	if isCIPath(p) && !e.config.Tools.AllowCIChanges {
		return refuseCI(p, "")
	}
	return nil
}

// checkActionFiles refuses a change to a file of an action kept in the repository, which can be in any directory: one with an action.yml, with what that runs from elsewhere, or one with only a Dockerfile that a workflow or another action uses.
func (e *engine) checkActionFiles(ctx context.Context, w *treeWalker, rootTree string, paths []string) error {
	if e.config.Tools.AllowCIChanges {
		return nil
	}
	actions, uses, err := e.actionsIn(ctx, w, rootTree)
	if err != nil {
		return err
	}
	for _, p := range paths {
		for _, a := range actions {
			if a.runs(p) {
				return refuseCI(p, " (run by "+a.manifest+")")
			}
		}
		for dir, at := path.Dir(p), ""; at != "."; dir = path.Dir(dir) {
			at = dir
			if !slices.Contains(uses, dir) {
				continue
			}
			names, err := w.names(ctx, rootTree, dir)
			if err != nil {
				return err
			}
			if slices.Contains(names, "Dockerfile") || slices.Contains(names, "dockerfile") {
				return refuseCI(p, " (part of the action in "+dir+")")
			}
		}
	}
	return nil
}

// action is an action kept in the repository: its manifest and the files and directories it runs.
type action struct {
	manifest string
	files    []string
	// all is an action that runs from the root, so it can load anything in the repository.
	all bool
}

func isProse(p string) bool {
	return strings.EqualFold(path.Ext(p), ".md") || strings.EqualFold(path.Base(p), "LICENSE")
}

func (a action) runs(p string) bool {
	if dir := path.Dir(a.manifest); dir != "." && within(p, dir) {
		return true
	}
	return (a.all && !isProse(p)) || slices.ContainsFunc(a.files, func(f string) bool { return within(p, f) })
}

// actionsIn lists the actions with a manifest in the repository, and what its workflows and those actions use from it. When GitHub cuts the list of files short, only the actions in use are found.
func (e *engine) actionsIn(ctx context.Context, w *treeWalker, rootTree string) ([]action, []string, error) {
	all, err := w.tree(ctx, rootTree, true)
	if err != nil {
		return nil, nil, fmt.Errorf("listing the repository's files: %w", err)
	}
	asked, err := e.workflowUses(ctx, w, rootTree)
	if err != nil {
		return nil, nil, err
	}
	var manifests []string
	add := func(p string) {
		if base := path.Base(p); (base == "action.yml" || base == "action.yaml") && !slices.Contains(manifests, p) {
			manifests = append(manifests, p)
		}
	}
	for _, entry := range all.Tree {
		if entry.Type == "blob" {
			add(entry.Path)
		}
	}
	var actions []action
	var uses []string
	rootUsed := false
	for next, found := 0, 0; ; next++ {
		for ; found < len(asked); found++ {
			dir, ok, err := w.usedDir(ctx, rootTree, asked[found])
			if err != nil {
				return nil, nil, err
			}
			// A path that is not there can be the repository checked out under another name.
			rootUsed = rootUsed || !ok || dir == "."
			if !ok || slices.Contains(uses, dir) {
				continue
			}
			uses = append(uses, dir)
			if !all.Truncated {
				continue
			}
			names, err := w.names(ctx, rootTree, dir)
			if err != nil {
				return nil, nil, err
			}
			for _, n := range names {
				add(path.Join(dir, n))
			}
		}
		if next == len(manifests) {
			break
		}
		if next == maxCIFiles {
			return nil, nil, unknownCI("every action.yml")
		}
		a, used, err := e.readAction(ctx, w, rootTree, manifests[next])
		if err != nil {
			return nil, nil, err
		}
		actions, asked = append(actions, a), append(asked, used...)
	}
	for i := range actions {
		if path.Dir(actions[i].manifest) == "." {
			actions[i].all = actions[i].all && rootUsed
		}
	}
	return actions, uses, nil
}

// usedDir is the directory a workflow means by a local path. A checkout can be in a directory of its own, so when the path is not there each shorter one is tried.
func (w *treeWalker) usedDir(ctx context.Context, rootTree, use string) (string, bool, error) {
	if use == "." {
		return use, true, nil
	}
	for dir, more := use, true; more; _, dir, more = strings.Cut(dir, "/") {
		entry, err := w.lookup(ctx, rootTree, dir)
		if err == nil && entry.Type == "tree" {
			return dir, true, nil
		}
		if err != nil && !errors.Is(err, errNoPath) {
			return "", false, err
		}
	}
	return "", false, nil
}

func within(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }

// names lists what is in a directory, "." being the root. One that does not exist is empty.
func (w *treeWalker) names(ctx context.Context, rootTree, dir string) ([]string, error) {
	at := dir
	if dir == "." {
		at = ""
	}
	entry, err := w.lookup(ctx, rootTree, at)
	if errors.Is(err, errNoPath) || (err == nil && entry.Type != "tree") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t, err := w.tree(ctx, entry.SHA, false)
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", dir, err)
	}
	names := make([]string, 0, len(t.Tree))
	for _, e := range t.Tree {
		names = append(names, e.Path)
	}
	return names, nil
}

func unknownCI(file string) error {
	return fmt.Errorf("%s cannot be read, so it cannot be told which files are %w; set tools.allow_ci_changes to change one anyway: %w", file, ErrCIPath, ErrOutOfScope)
}

// yamlAt reads a file as YAML nodes, which takes what does not decode.
func (e *engine) yamlAt(ctx context.Context, w *treeWalker, rootTree, file string) ([]*yaml.Node, error) {
	entry, err := w.lookup(ctx, rootTree, file)
	if err != nil {
		return nil, err
	}
	if entry.Type != "blob" || entry.Mode == symlinkMode || entry.Size > maxFileBytesCeiling {
		return nil, fmt.Errorf("%w: %w", errNotYAML, unknownCI(file))
	}
	data, err := w.blob(ctx, entry.SHA)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", file, err)
	}
	var docs []*yaml.Node
	for dec := yaml.NewDecoder(strings.NewReader(string(data))); ; {
		var doc yaml.Node
		switch err := dec.Decode(&doc); {
		case errors.Is(err, io.EOF):
			return docs, nil
		case err != nil:
			return nil, fmt.Errorf("%w: %w", errNotYAML, unknownCI(file))
		}
		docs = append(docs, &doc)
	}
}

// valuesOf collects the scalar values of the given keys at any depth.
func valuesOf(nodes []*yaml.Node, keys ...string) []string {
	var out []string
	for _, n := range nodes {
		for i, child := range n.Content {
			if n.Kind == yaml.MappingNode && i%2 == 1 && slices.Contains(keys, n.Content[i-1].Value) {
				v := child
				if v.Kind == yaml.AliasNode {
					v = v.Alias
				}
				if v.Kind == yaml.ScalarNode {
					out = append(out, v.Value)
				}
			}
		}
		out = append(out, valuesOf(n.Content, keys...)...)
	}
	return out
}

// readAction reads what an action runs: its entry points, with the directory each is in, as they load what is beside them.
func (e *engine) readAction(ctx context.Context, w *treeWalker, rootTree, manifest string) (action, []string, error) {
	a, dir := action{manifest: manifest}, path.Dir(manifest)
	docs, err := e.yamlAt(ctx, w, rootTree, manifest)
	if errors.Is(err, errNotYAML) && dir != "." {
		// It cannot run until its manifest is changed, which is refused.
		return a, nil, nil
	}
	if err != nil {
		return a, nil, err
	}
	a.all = dir == "." && slices.Contains(valuesOf(docs, "using"), "composite")
	for _, v := range valuesOf(docs, "main", "pre", "post", "image") {
		file := path.Join(dir, v)
		if v == "" || strings.Contains(v, "://") || strings.HasPrefix(file, "../") {
			continue
		}
		a.files = append(a.files, file)
		if beside := path.Dir(file); beside != "." {
			a.files = append(a.files, beside)
		} else {
			a.all = true
		}
	}
	return a, localUses(docs), nil
}

func localUses(docs []*yaml.Node) []string {
	var out []string
	for _, v := range valuesOf(docs, "uses") {
		if strings.HasPrefix(v, "./") {
			out = append(out, path.Clean(v))
		}
	}
	return out
}

// workflowUses lists the directories of this repository that its workflows use as actions.
func (e *engine) workflowUses(ctx context.Context, w *treeWalker, rootTree string) ([]string, error) {
	const dir = ".github/workflows"
	names, err := w.names(ctx, rootTree, dir)
	if err != nil {
		return nil, err
	}
	var out []string
	read := 0
	for _, name := range names {
		if ext := path.Ext(name); ext != ".yml" && ext != ".yaml" {
			continue
		}
		if read++; read > maxCIFiles {
			return nil, unknownCI("every file in " + dir)
		}
		docs, err := e.yamlAt(ctx, w, rootTree, dir+"/"+name)
		if errors.Is(err, errNotYAML) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, localUses(docs)...)
	}
	return out, nil
}
