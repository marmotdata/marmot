package cmd

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
	"golang.org/x/term"

	"github.com/marmotdata/marmot/internal/plugin"
)

// pluginTemplateURL is the plugin template marmot plugins new copies.
const pluginTemplateURL = "https://github.com/marmotdata/marmot-plugin-template"

// templateModule is the template's own module path, which the copy replaces.
const templateModule = "github.com/marmotdata/marmot-plugin-template"

var pluginsNewCmd = &cobra.Command{
	Use:   "new <owner/name | name>",
	Short: "Create a community plugin in a new folder from the plugin template",
	Long: `Create a community plugin from the plugin template: copy the latest release of
the template with git, name the plugin, set its Go module path, manifest,
licence and README, then start a git repository with a first commit.

The name is lower case: 2 to 39 letters, digits and hyphens. Given as
<owner>/<name>, the module path is github.com/<owner>/marmot-plugin-<name>.
For any other git host, such as GitLab or Gitea, pass the full path with
--module, such as gitlab.com/<owner>/marmot-plugin-<name>; without it the
command asks on a terminal.

The folder is marmot-plugin-<name>, or the one --dir names, and must be empty
or not exist. The first commit is left out when git has no user.name or
user.email set. It needs git and a connection to GitHub to fetch the template.`,
	Example: `  marmot plugins new kelp-data/warehouse
  marmot plugins new warehouse --module gitlab.com/kelp-data/marmot-plugin-warehouse
  marmot plugins new kelp-data/warehouse --dir ~/src/warehouse`,
	Args: cobra.ExactArgs(1),
	RunE: runPluginsNew,
}

// newPluginOptions are what marmot plugins new creates: the plugin's name, the owner it was given with, its module path and folder.
type newPluginOptions struct {
	owner  string
	name   string
	module string
	dir    string
}

func runPluginsNew(cmd *cobra.Command, args []string) error {
	modulePath, _ := cmd.Flags().GetString("module")
	dir, _ := cmd.Flags().GetString("dir")
	templateURL, _ := cmd.Flags().GetString("template")

	o, err := newPluginOptionsFrom(args[0], modulePath, dir)
	if err != nil {
		return err
	}
	if o.module == "" {
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return usageError("pass --module with the plugin's Go module path, such as gitlab.com/<owner>/marmot-plugin-%s, or name the plugin as <owner>/<name> to use github.com/<owner>/marmot-plugin-%s", o.name, o.name)
		}
		fmt.Fprintf(os.Stderr, "Go module path, such as gitlab.com/<owner>/marmot-plugin-%s: ", o.name)
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if o.module, err = checkPluginModule(strings.TrimSpace(line)); err != nil {
			return err
		}
	}
	if err := checkNewPluginDir(o.dir); err != nil {
		return err
	}
	if _, err := exec.LookPath("git"); err != nil {
		return errors.New("marmot plugins new needs git to fetch the plugin template and start the repository; install git and run it again")
	}

	ref, err := createPluginFromTemplate(cmd.Context(), templateURL, o, time.Now().UTC().Year())
	if err != nil {
		return err
	}
	committed, note := commitNewPlugin(cmd.Context(), o.dir, o.name)
	printNewPluginNextSteps(os.Stdout, o, ref, committed, note)
	return nil
}

// newPluginOptionsFrom checks the name, module path and folder given, filling in the module path for <owner>/<name> and the folder from the name.
func newPluginOptionsFrom(arg, modulePath, dir string) (newPluginOptions, error) {
	var o newPluginOptions
	if strings.Contains(arg, "/") {
		owner, name, err := plugin.SplitCommunityID(arg)
		if err != nil {
			return o, usageError("%v", err)
		}
		o.owner, o.name = owner, name
	} else {
		if strings.HasPrefix(arg, "marmot-plugin-") {
			return o, usageError("name the plugin without the marmot-plugin- prefix, such as %s", strings.TrimPrefix(arg, "marmot-plugin-"))
		}
		if err := plugin.ValidateCommunityName(arg); err != nil {
			return o, usageError("%v", err)
		}
		o.name = arg
	}
	switch {
	case modulePath != "":
		m, err := checkPluginModule(modulePath)
		if err != nil {
			return o, err
		}
		o.module = m
	case o.owner != "":
		o.module = "github.com/" + o.owner + "/marmot-plugin-" + o.name
	}
	o.dir = dir
	if o.dir == "" {
		o.dir = "marmot-plugin-" + o.name
	}
	return o, nil
}

// checkPluginModule refuses a module path Go would refuse, and one without a host such as github.com in front.
func checkPluginModule(path string) (string, error) {
	path = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(path, "https://"), "http://"), ".git")
	if path == "" {
		return "", usageError("the module path is empty: give one such as gitlab.com/<owner>/marmot-plugin-<name>")
	}
	if err := module.CheckPath(path); err != nil {
		return "", usageError("%q is not a Go module path: %v", path, err)
	}
	if !strings.Contains(path, "/") {
		return "", usageError("%q is not a module path a repository can serve: write the host, owner and repository, such as gitlab.com/<owner>/marmot-plugin-<name>", path)
	}
	return path, nil
}

// checkNewPluginDir refuses a folder that already holds anything.
func checkNewPluginDir(dir string) error {
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return err
	case len(entries) > 0:
		return usageError("%s already exists and is not empty: pass --dir with a new or empty folder", dir)
	}
	return nil
}

var templateTagPattern = regexp.MustCompile(`refs/tags/(v[0-9][^\s^]*)$`)

// latestTemplateTag is the newest release tag in git ls-remote output, leaving out pre-releases, or "" when there is none.
func latestTemplateTag(lsRemote string) string {
	latest := ""
	for line := range strings.SplitSeq(lsRemote, "\n") {
		m := templateTagPattern.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil || !semver.IsValid(m[1]) || semver.Prerelease(m[1]) != "" {
			continue
		}
		if latest == "" || semver.Compare(m[1], latest) > 0 {
			latest = m[1]
		}
	}
	return latest
}

// createPluginFromTemplate copies the template's latest release, or its default branch when it has none, into the plugin's folder and renames it, returning the tag or branch it copied.
func createPluginFromTemplate(ctx context.Context, templateURL string, o newPluginOptions, year int) (string, error) {
	printStep("Fetching the plugin template from " + templateURL + "...")
	tags, err := runGit(ctx, "", "ls-remote", "--tags", "--refs", templateURL)
	if err != nil {
		return "", fmt.Errorf("listing the plugin template's releases: %w", err)
	}
	ref := latestTemplateTag(tags)

	parent := filepath.Dir(filepath.Clean(o.dir))
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(parent, ".marmot-plugin-new-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	work := filepath.Join(tmp, "plugin")

	clone := []string{"-c", "advice.detachedHead=false", "clone", "--quiet", "--depth", "1"}
	if ref != "" {
		clone = append(clone, "--branch", ref)
	}
	if _, err := runGit(ctx, "", append(clone, templateURL, work)...); err != nil {
		return "", fmt.Errorf("copying the plugin template: %w", err)
	}
	if ref == "" {
		ref = "the default branch"
	}
	if err := os.RemoveAll(filepath.Join(work, ".git")); err != nil {
		return "", err
	}
	if err := renameTemplate(work, o, year); err != nil {
		return "", fmt.Errorf("setting up the plugin from the template: %w", err)
	}
	// An empty folder was checked above; it goes so the copy can take its place.
	if err := os.Remove(o.dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.Rename(work, o.dir); err != nil {
		return "", err
	}
	return ref, nil
}

// templateEdit is one replacement renameTemplate makes in a file of the template, which must match so a changed template fails here rather than leaving the example's names behind.
type templateEdit struct {
	file    string
	pattern *regexp.Regexp
	replace string
}

// renameTemplate names the copy of the template in dir after the plugin, as the template's set-up workflow does: the module path, the manifest's name, display name and icon, the binary's name, the plugin ID in the code and tests, the licence holder and year and a README of its own. The set-up workflow goes, as the plugin is already set up.
func renameTemplate(dir string, o newPluginOptions, year int) error {
	display := pluginDisplayName(o.name)
	holder := o.owner
	if holder == "" {
		holder = moduleOwner(o.module)
	}
	edits := []templateEdit{
		{"go.mod", regexp.MustCompile(`(?m)^module ` + regexp.QuoteMeta(templateModule) + `$`), "module " + o.module},
		{"marmot-plugin.yaml", regexp.MustCompile(`(?m)^name: example$`), "name: " + o.name},
		{"marmot-plugin.yaml", regexp.MustCompile(`(?m)^display_name: Example$`), "display_name: " + display},
		{"marmot-plugin.yaml", regexp.MustCompile(`(?m)^icon: example$`), "icon: " + o.name},
		{"main.go", regexp.MustCompile(`marmot-plugin-example`), "marmot-plugin-" + o.name},
		{"source.go", regexp.MustCompile(`"example"`), `"` + o.name + `"`},
		{"source_test.go", regexp.MustCompile(`"example"`), `"` + o.name + `"`},
		{"LICENSE", regexp.MustCompile(`(?m)^Copyright \(c\) [0-9]+ .*$`), fmt.Sprintf("Copyright (c) %d %s", year, holder)},
	}
	for _, e := range edits {
		path := filepath.Join(dir, e.file)
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !e.pattern.Match(data) {
			return fmt.Errorf("the template's %s has no %s to replace; the template may have changed, so update marmot or set the plugin up by hand", e.file, e.pattern)
		}
		data = e.pattern.ReplaceAllLiteral(data, []byte(e.replace))
		// The file exists, so it keeps the mode the template gave it.
		if err := os.WriteFile(path, data, 0o600); err != nil { //nolint:gosec // G703: a fixed file name in the copy of the template this command made
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte(newPluginReadme(o, display)), 0o600); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, ".github", "workflows", "init.yml")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// pluginDisplayName is the name with each hyphen-separated word capitalised, such as Kelp Warehouse for kelp-warehouse.
func pluginDisplayName(name string) string {
	words := strings.Split(name, "-")
	for i, w := range words {
		if w != "" {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(words, " ")
}

// moduleOwner is the path element after the host, such as kelp-data in gitlab.com/kelp-data/marmot-plugin-warehouse.
func moduleOwner(modulePath string) string {
	parts := strings.Split(modulePath, "/")
	if len(parts) < 2 {
		return modulePath
	}
	return parts[1]
}

// newPluginReadme is the plugin's README, which replaces the template's; its install section is for a plugin on GitHub, which the plugin registry can list.
func newPluginReadme(o newPluginOptions, display string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\nA [Marmot](https://github.com/marmotdata/marmot) community plugin.\n\n", display)
	onGitHub := strings.HasPrefix(o.module, "github.com/")
	if onGitHub {
		fmt.Fprintf(&b, "## Install\n\n```bash\nmarmot plugins install %s/%s\n```\n\n", strings.ToLower(moduleOwner(o.module)), o.name)
	}
	b.WriteString("## Develop\n\nWrite discovery in `source.go`, declare every host it connects to in `marmot-plugin.yaml`, and run `go test ./...`. `marmot plugins dev` runs it in the sandbox.")
	if onGitHub {
		b.WriteString(" To release, push a tag such as `v0.1.0`.")
	}
	b.WriteString("\n")
	return b.String()
}

// commitNewPlugin starts a git repository on main in dir and commits the plugin when git knows who the user is, returning whether it committed and, if not, why.
func commitNewPlugin(ctx context.Context, dir, name string) (bool, string) {
	if _, err := runGit(ctx, dir, "init", "--quiet", "--initial-branch", "main"); err != nil {
		return false, fmt.Sprintf("git init failed, so the folder is not a git repository yet: %v", err)
	}
	for _, key := range []string{"user.name", "user.email"} {
		if v, _ := runGit(ctx, dir, "config", key); strings.TrimSpace(v) == "" {
			return false, fmt.Sprintf("git has no %s set, so there is no first commit yet. Set it with git config --global %s, then run git add -A and git commit", key, key)
		}
	}
	if _, err := runGit(ctx, dir, "add", "--all"); err != nil {
		return false, fmt.Sprintf("git add failed, so there is no first commit yet: %v", err)
	}
	if _, err := runGit(ctx, dir, "commit", "--quiet", "--message", "Set up "+name+" from the plugin template"); err != nil {
		return false, fmt.Sprintf("git commit failed, so there is no first commit yet: %v", err)
	}
	return true, ""
}

// runGit runs git in dir, or the current folder when dir is "", never asking for credentials, and returns its output or an error with what it wrote to stderr.
func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	c := exec.CommandContext(ctx, "git", args...) //nolint:gosec // G204: the user's git with arguments this command chose
	c.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var stderr bytes.Buffer
	c.Stderr = &stderr
	out, err := c.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", fmt.Errorf("git %s: %s", args[0], msg)
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return string(out), nil
}

// printNewPluginNextSteps says what was made and what to do next: test it, then publish it on GitHub to list it in the registry, or, on another host, how it can run from there.
func printNewPluginNextSteps(w io.Writer, o newPluginOptions, ref string, committed bool, note string) {
	fmt.Fprintf(w, "Created plugin %s in %s, module %s, from the plugin template at %s.\n", o.name, o.dir, o.module, ref)
	if !committed {
		fmt.Fprintf(w, "Note: %s.\n", note)
	}
	fmt.Fprintf(w, "\nTry it:\n  cd %s\n  go test ./...\n  marmot plugins dev --dry-run\n", o.dir)
	repo := strings.TrimPrefix(o.module, "github.com/")
	if repo != o.module && strings.Count(repo, "/") == 1 {
		fmt.Fprintf(w, "\nPublish it on GitHub. The plugin registry lists public repositories with the marmot-plugin topic:\n")
		fmt.Fprintf(w, "  gh repo create %s --public --source . --push\n  gh repo edit %s --add-topic marmot-plugin\n", repo, repo)
		fmt.Fprintf(w, "\nThen push a tag such as v0.1.0 to release it. See https://marmotdata.io/docs/Develop/create-community-plugin\n")
		return
	}
	fmt.Fprintf(w, "\nPush it to your git host as usual. marmot plugins dev runs it from anywhere. The plugin registry lists GitHub repositories only today, and marmot plugins install takes images signed by a GitHub release workflow, so elsewhere run your build as a local plugin, unsandboxed. See https://marmotdata.io/docs/Develop/plugin-sdk-reference#run-a-local-build\n")
}

func init() {
	pluginsNewCmd.Flags().String("module", "", "the plugin's Go module path, such as gitlab.com/<owner>/marmot-plugin-<name>; by default github.com/<owner>/marmot-plugin-<name> for <owner>/<name>")
	pluginsNewCmd.Flags().String("dir", "", "the folder to create the plugin in, by default marmot-plugin-<name>")
	pluginsNewCmd.Flags().String("template", pluginTemplateURL, "the git repository of the plugin template")
	_ = pluginsNewCmd.Flags().MarkHidden("template")
	pluginsCmd.AddCommand(pluginsNewCmd)
}
