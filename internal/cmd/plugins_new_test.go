package cmd

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// templateFixture holds the lines of the plugin template that marmot plugins new rewrites, as the template has them.
var templateFixture = map[string]string{
	"go.mod":                        "module github.com/marmotdata/marmot-plugin-template\n\ngo 1.26.5\n\nrequire github.com/marmotdata/plugin-sdk v0.1.0\n",
	"marmot-plugin.yaml":            "schema_version: 1\nname: example\ndisplay_name: Example\ndescription: Catalogs the web service at the address you set\ncategory: other\nicon: example\n",
	"main.go":                       "// Command marmot-plugin-example is a Marmot plugin.\npackage main\n",
	"source.go":                     "package main\n\nfunc mrn() []string { return []string{\"example\", \"https://example.com\"} }\n",
	"source_test.go":                "package main\n\nconst id = \"example\"\n",
	"LICENSE":                       "MIT License\n\nCopyright (c) 2026 Marmot Data\n\nPermission is hereby granted\n",
	"README.md":                     "# Marmot plugin template\n",
	".github/workflows/init.yml":    "name: Set up the plugin\n",
	".github/workflows/release.yml": "name: Release\n",
}

func writeTemplateFixture(t *testing.T, dir string) {
	t.Helper()
	for name, content := range templateFixture {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

func TestNewPluginOptionsFrom(t *testing.T) {
	o, err := newPluginOptionsFrom("kelp-data/warehouse", "", "")
	require.NoError(t, err)
	assert.Equal(t, newPluginOptions{owner: "kelp-data", name: "warehouse", module: "github.com/kelp-data/marmot-plugin-warehouse", dir: "marmot-plugin-warehouse"}, o)

	o, err = newPluginOptionsFrom("warehouse", "gitlab.com/kelp-data/tools/marmot-plugin-warehouse", "src/wh")
	require.NoError(t, err)
	assert.Equal(t, newPluginOptions{name: "warehouse", module: "gitlab.com/kelp-data/tools/marmot-plugin-warehouse", dir: "src/wh"}, o)

	o, err = newPluginOptionsFrom("kelp-data/warehouse", "https://git.example.com/kelp/marmot-plugin-warehouse.git", "")
	require.NoError(t, err)
	assert.Equal(t, "git.example.com/kelp/marmot-plugin-warehouse", o.module, "a repository URL is read as its module path")

	o, err = newPluginOptionsFrom("warehouse", "", "")
	require.NoError(t, err)
	assert.Empty(t, o.module, "a bare name leaves the module path to ask for")

	for _, bad := range []struct{ arg, module string }{
		{"Warehouse", ""},
		{"w", ""},
		{"-warehouse", ""},
		{"ware_house", ""},
		{"Kelp/warehouse", ""},
		{"kelp/ware/house", ""},
		{"marmot-plugin-warehouse", ""},
		{"warehouse", "marmot-plugin-warehouse"},
		{"warehouse", "gitlab.com/kelp data/marmot-plugin-warehouse"},
		{"warehouse", "gitlab.com/kelp/../marmot-plugin-warehouse"},
	} {
		_, err := newPluginOptionsFrom(bad.arg, bad.module, "")
		assert.Error(t, err, "%s --module %q", bad.arg, bad.module)
		assert.Equal(t, ExitUsage, ExitCode(err), "%s --module %q", bad.arg, bad.module)
	}
}

func TestCheckNewPluginDir(t *testing.T) {
	dir := t.TempDir()
	assert.NoError(t, checkNewPluginDir(filepath.Join(dir, "missing")))
	assert.NoError(t, checkNewPluginDir(dir))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "go.mod"), nil, 0o644))
	assert.Error(t, checkNewPluginDir(dir))
}

func TestLatestTemplateTag(t *testing.T) {
	out := "aaa\trefs/tags/v0.1.0\nbbb\trefs/tags/v0.10.0\nccc\trefs/tags/v0.9.0\nddd\trefs/tags/v1.0.0-rc.1\neee\trefs/tags/latest\n"
	assert.Equal(t, "v0.10.0", latestTemplateTag(out))
	assert.Empty(t, latestTemplateTag(""))
	assert.Empty(t, latestTemplateTag("ddd\trefs/tags/v1.0.0-rc.1\n"))
}

func TestPluginDisplayName(t *testing.T) {
	assert.Equal(t, "Warehouse", pluginDisplayName("warehouse"))
	assert.Equal(t, "Kelp Warehouse", pluginDisplayName("kelp-warehouse"))
	assert.Equal(t, "S3 2go", pluginDisplayName("s3-2go"))
}

func TestRenameTemplate(t *testing.T) {
	dir := t.TempDir()
	writeTemplateFixture(t, dir)
	o := newPluginOptions{owner: "kelp-data", name: "kelp-warehouse", module: "github.com/kelp-data/marmot-plugin-kelp-warehouse"}
	require.NoError(t, renameTemplate(dir, o, 2027))

	assert.Equal(t, "module github.com/kelp-data/marmot-plugin-kelp-warehouse\n\ngo 1.26.5\n\nrequire github.com/marmotdata/plugin-sdk v0.1.0\n", readFile(t, filepath.Join(dir, "go.mod")))
	assert.Equal(t, "schema_version: 1\nname: kelp-warehouse\ndisplay_name: Kelp Warehouse\ndescription: Catalogs the web service at the address you set\ncategory: other\nicon: kelp-warehouse\n", readFile(t, filepath.Join(dir, "marmot-plugin.yaml")))
	assert.Equal(t, "// Command marmot-plugin-kelp-warehouse is a Marmot plugin.\npackage main\n", readFile(t, filepath.Join(dir, "main.go")))
	assert.Equal(t, "package main\n\nfunc mrn() []string { return []string{\"kelp-warehouse\", \"https://example.com\"} }\n", readFile(t, filepath.Join(dir, "source.go")))
	assert.Equal(t, "package main\n\nconst id = \"kelp-warehouse\"\n", readFile(t, filepath.Join(dir, "source_test.go")))
	assert.Equal(t, "MIT License\n\nCopyright (c) 2027 kelp-data\n\nPermission is hereby granted\n", readFile(t, filepath.Join(dir, "LICENSE")))

	readme := readFile(t, filepath.Join(dir, "README.md"))
	assert.True(t, strings.HasPrefix(readme, "# Kelp Warehouse\n"), readme)
	assert.Contains(t, readme, "marmot plugins install kelp-data/kelp-warehouse")

	assert.NoFileExists(t, filepath.Join(dir, ".github", "workflows", "init.yml"))
	assert.FileExists(t, filepath.Join(dir, ".github", "workflows", "release.yml"))
}

func TestRenameTemplateOnAnotherHost(t *testing.T) {
	dir := t.TempDir()
	writeTemplateFixture(t, dir)
	o := newPluginOptions{name: "warehouse", module: "gitlab.com/kelp-data/marmot-plugin-warehouse"}
	require.NoError(t, renameTemplate(dir, o, 2027))

	assert.Contains(t, readFile(t, filepath.Join(dir, "go.mod")), "module gitlab.com/kelp-data/marmot-plugin-warehouse\n")
	assert.Contains(t, readFile(t, filepath.Join(dir, "LICENSE")), "Copyright (c) 2027 kelp-data\n")
	assert.NotContains(t, readFile(t, filepath.Join(dir, "README.md")), "marmot plugins install", "the registry lists GitHub repositories only")
}

func TestRenameTemplateRefusesAChangedTemplate(t *testing.T) {
	dir := t.TempDir()
	writeTemplateFixture(t, dir)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644))
	err := renameTemplate(dir, newPluginOptions{name: "warehouse", module: "github.com/kelp/marmot-plugin-warehouse"}, 2027)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "main.go")
}

// gitTemplate makes a local git repository of the template fixture with the tags given, to clone without a network.
func gitTemplate(t *testing.T, tags ...string) string {
	t.Helper()
	dir := t.TempDir()
	writeTemplateFixture(t, dir)
	for _, args := range [][]string{
		{"init", "--quiet", "--initial-branch", "main"},
		{"add", "--all"},
		{"-c", "user.name=Template", "-c", "user.email=template@example.com", "-c", "commit.gpgSign=false", "commit", "--quiet", "--message", "template"},
	} {
		_, err := runGit(context.Background(), dir, args...)
		require.NoError(t, err)
	}
	for _, tag := range tags {
		_, err := runGit(context.Background(), dir, "tag", tag)
		require.NoError(t, err)
	}
	return "file://" + dir
}

// isolateGit points git at a global config of the content given, so the user's own config and signing settings play no part.
func isolateGit(t *testing.T, config string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	path := filepath.Join(t.TempDir(), "gitconfig")
	require.NoError(t, os.WriteFile(path, []byte(config), 0o644))
	t.Setenv("GIT_CONFIG_GLOBAL", path)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, key := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "EMAIL"} {
		t.Setenv(key, "")
		require.NoError(t, os.Unsetenv(key))
	}
}

func TestCreatePluginFromTemplate(t *testing.T) {
	isolateGit(t, "[user]\n\tname = Kelp Dev\n\temail = dev@kelp-data.example\n[tag]\n\tgpgSign = false\n[commit]\n\tgpgSign = false\n")
	template := gitTemplate(t, "v0.1.0", "v0.2.0", "v0.3.0-rc.1")

	dir := filepath.Join(t.TempDir(), "marmot-plugin-warehouse")
	require.NoError(t, os.Mkdir(dir, 0o755))
	o := newPluginOptions{owner: "kelp-data", name: "warehouse", module: "github.com/kelp-data/marmot-plugin-warehouse", dir: dir}
	ref, err := createPluginFromTemplate(context.Background(), template, o, 2027)
	require.NoError(t, err)
	assert.Equal(t, "v0.2.0", ref)
	assert.NoDirExists(t, filepath.Join(dir, ".git"), "the template's history is not kept")
	assert.Contains(t, readFile(t, filepath.Join(dir, "marmot-plugin.yaml")), "name: warehouse\n")
	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(dir), ".marmot-plugin-new-*"))
	assert.Empty(t, leftovers)

	committed, note := commitNewPlugin(context.Background(), dir, o.name)
	require.True(t, committed, note)
	subject, err := runGit(context.Background(), dir, "log", "--format=%s", "-1")
	require.NoError(t, err)
	assert.Equal(t, "Set up warehouse from the plugin template\n", subject)
	branch, err := runGit(context.Background(), dir, "branch", "--show-current")
	require.NoError(t, err)
	assert.Equal(t, "main\n", branch)
	status, err := runGit(context.Background(), dir, "status", "--porcelain")
	require.NoError(t, err)
	assert.Empty(t, status)
}

func TestCreatePluginFromTemplateWithoutReleases(t *testing.T) {
	isolateGit(t, "")
	template := gitTemplate(t)

	dir := filepath.Join(t.TempDir(), "plugin")
	o := newPluginOptions{name: "warehouse", module: "gitlab.com/kelp-data/marmot-plugin-warehouse", dir: dir}
	ref, err := createPluginFromTemplate(context.Background(), template, o, 2027)
	require.NoError(t, err)
	assert.Equal(t, "the default branch", ref)

	committed, note := commitNewPlugin(context.Background(), dir, o.name)
	assert.False(t, committed)
	assert.Contains(t, note, "user.name")
	assert.DirExists(t, filepath.Join(dir, ".git"), "the repository is started even without a commit")

	var out bytes.Buffer
	printNewPluginNextSteps(&out, o, ref, committed, note)
	assert.Contains(t, out.String(), "Note: git has no user.name set")
	assert.Contains(t, out.String(), "lists GitHub repositories only")
	assert.NotContains(t, out.String(), "gh repo create")
}

func TestNewPluginNextStepsOnGitHub(t *testing.T) {
	var out bytes.Buffer
	o := newPluginOptions{owner: "kelp-data", name: "warehouse", module: "github.com/kelp-data/marmot-plugin-warehouse", dir: "marmot-plugin-warehouse"}
	printNewPluginNextSteps(&out, o, "v0.2.0", true, "")
	assert.Contains(t, out.String(), "cd marmot-plugin-warehouse\n")
	assert.Contains(t, out.String(), "gh repo create kelp-data/marmot-plugin-warehouse --public --source . --push\n")
	assert.Contains(t, out.String(), "gh repo edit kelp-data/marmot-plugin-warehouse --add-topic marmot-plugin\n")
	assert.NotContains(t, out.String(), "Note:")
}
