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

// maxWorkflowFiles bounds the workflows read to find the actions they use.
const maxWorkflowFiles = 100

// ciNames are files that define what an action, another CI system or a codespace runs, whatever directory they are in.
var ciNames = []string{
	"action.yml", "action.yaml", ".travis.yml", ".gitlab-ci.yml", ".cirrus.yml", ".drone.yml", ".woodpecker.yml", ".woodpecker.yaml", "appveyor.yml", ".appveyor.yml",
	"azure-pipelines.yml", "azure-pipelines.yaml", "bitbucket-pipelines.yml", "bitrise.yml", "buildspec.yml", "buildspec.yaml", "cloudbuild.yml", "cloudbuild.yaml", "cloudbuild.json",
	"jenkinsfile", "codemagic.yaml", ".devcontainer.json",
}

var ciDirs = []string{".github", ".circleci", ".buildkite", ".woodpecker", ".semaphore", ".tekton", ".gitlab", ".devcontainer"}

// isCIPath reports whether a path defines CI by its name alone. Matched without case so no spelling slips past on a case-insensitive checkout.
func isCIPath(p string) bool {
	lower := strings.ToLower(p)
	top, _, nested := strings.Cut(lower, "/")
	return (nested && slices.Contains(ciDirs, top)) || slices.Contains(ciNames, path.Base(lower))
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

// checkActionFiles refuses a change to a file of an action kept in the repository, which can be in any directory: one with an action.yml, or one with only a Dockerfile that a workflow uses.
func (e *engine) checkActionFiles(ctx context.Context, w *treeWalker, rootTree string, paths []string) error {
	if e.config.Tools.AllowCIChanges {
		return nil
	}
	var used []string
	for _, p := range paths {
		for dir := path.Dir(p); ; dir = path.Dir(dir) {
			names, err := w.names(ctx, rootTree, dir)
			if err != nil {
				return err
			}
			manifest := slices.IndexFunc(names, func(n string) bool { return n == "action.yml" || n == "action.yaml" })
			switch {
			case manifest >= 0 && dir != ".":
				return refuseCI(p, " (part of the action in "+dir+")")
			case manifest >= 0:
				// The repository is itself an action, so only what the manifest runs is one of its files.
				runs, err := e.rootAction(ctx, w, rootTree, names[manifest])
				if err != nil {
					return err
				}
				if slices.ContainsFunc(runs, func(r string) bool { return within(p, r) }) {
					return refuseCI(p, " (run by "+names[manifest]+")")
				}
			case slices.Contains(names, "Dockerfile"):
				if used == nil {
					if used, err = e.usedActions(ctx, w, rootTree); err != nil {
						return err
					}
				}
				if slices.Contains(used, dir) {
					return refuseCI(p, " (part of the action in "+dir+")")
				}
			}
			if dir == "." {
				break
			}
		}
	}
	return nil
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
		return nil, unknownCI(file)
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
			return nil, unknownCI(file)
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

// rootAction lists what the action at the root of the repository runs: its entry points, with the directory each is in, as they load what is beside them.
func (e *engine) rootAction(ctx context.Context, w *treeWalker, rootTree, manifest string) ([]string, error) {
	docs, err := e.yamlAt(ctx, w, rootTree, manifest)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, v := range valuesOf(docs, "main", "pre", "post", "image", "entrypoint", "pre-entrypoint", "post-entrypoint") {
		if v == "" || strings.Contains(v, "://") {
			continue
		}
		file := path.Clean(strings.TrimPrefix(v, "/"))
		out = append(out, file)
		if dir := path.Dir(file); dir != "." {
			out = append(out, dir)
		}
	}
	return out, nil
}

// usedActions lists the directories of this repository that its workflows use as actions.
func (e *engine) usedActions(ctx context.Context, w *treeWalker, rootTree string) ([]string, error) {
	const dir = ".github/workflows"
	names, err := w.names(ctx, rootTree, dir)
	if err != nil {
		return nil, err
	}
	out, read := []string{}, 0
	for _, name := range names {
		if ext := path.Ext(name); ext != ".yml" && ext != ".yaml" {
			continue
		}
		if read++; read > maxWorkflowFiles {
			return nil, unknownCI("all of " + dir)
		}
		docs, err := e.yamlAt(ctx, w, rootTree, dir+"/"+name)
		if err != nil {
			return nil, err
		}
		for _, v := range valuesOf(docs, "uses") {
			if strings.HasPrefix(v, "./") {
				out = append(out, path.Clean(v))
			}
		}
	}
	return out, nil
}
