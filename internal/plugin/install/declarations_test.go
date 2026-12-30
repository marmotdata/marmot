package install

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin/recognise"
)

// Every plugins/<name>/recognises.json keeps the rules, names settings its plugin has and does not hold as secrets, and is what the pins carry.
func TestDeclarationsInTheTree(t *testing.T) {
	m, err := CoreManifest()
	require.NoError(t, err)
	root := filepath.Join("..", "..", "..", "plugins")
	files, err := filepath.Glob(filepath.Join(root, "*", "recognises.json"))
	require.NoError(t, err)
	require.NotEmpty(t, files)

	inTree := map[string]*recognise.Declaration{}
	for _, file := range files {
		name := filepath.Base(filepath.Dir(file))
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		d, err := recognise.Parse(name, data)
		if !assert.NoError(t, err, file) {
			continue
		}
		inTree[name] = d
		for _, setting := range d.Settings.Names() {
			tags := settingTags(t, filepath.Join(root, name), setting)
			assert.NotEmpty(t, tags, "%s has no setting %q", name, setting)
			for _, tag := range tags {
				assert.NotContains(t, tag, `sensitive:"true"`, "%s keeps %q as a secret", name, setting)
			}
		}
	}
	assert.Equal(t, inTree, m.Declarations(), "the pins differ from the tree: run go run ./tools/plugin-pin -recognises")
}

// settingTags returns the struct tags of the fields a plugin's source calls by a setting's name.
func settingTags(t *testing.T, dir, setting string) []string {
	t.Helper()
	sources, err := filepath.Glob(filepath.Join(dir, "*", "*.go"))
	require.NoError(t, err)
	field := regexp.MustCompile("`json:\"" + setting + "[,\"][^`]*description:[^`]*`")
	var out []string
	for _, source := range sources {
		data, err := os.ReadFile(source)
		require.NoError(t, err)
		out = append(out, field.FindAllString(string(data), -1)...)
	}
	return out
}

func TestDeclarationsThatBreakTheRulesAreLeftOutAlone(t *testing.T) {
	good := &recognise.Declaration{Plugin: "dbt", Files: []string{"dbt_project.yml"}}
	m := Manifest{Plugins: map[string]ManifestPlugin{
		"dbt":   {Recognises: good},
		"mysql": {Recognises: &recognise.Declaration{Plugin: "postgresql", Schemes: []string{"postgres"}}},
		"redis": {},
	}}
	assert.Equal(t, map[string]*recognise.Declaration{"dbt": good}, m.Declarations())
}

// No address could be of two core plugins, and none is only the name of an account at a host, which holds what a plugin doesn't read as well.
func TestAddressesInTheTreeAreEachOfOnePlugin(t *testing.T) {
	m, err := CoreManifest()
	require.NoError(t, err)
	forms := map[string][]recognise.Address{}
	for name, d := range m.Declarations() {
		forms[name], err = d.Forms()
		require.NoError(t, err, name)
		for i, f := range forms[name] {
			assert.NotEqual(t, recognise.Account, f.Parts[len(f.Parts)-1], "%s: %s", name, d.Addresses[i])
			for other, theirs := range forms {
				for _, o := range theirs {
					assert.False(t, other != name && f.Overlaps(o), "%s and %s: %s", name, other, d.Addresses[i])
				}
			}
		}
	}
	assert.NotEmpty(t, forms["googledrive"])
}

// Pins are signed apart from a release: those from before addresses hold as they are, and what a later release adds to them is passed over.
func TestPinsOfAnotherReleaseAreRead(t *testing.T) {
	var m Manifest
	require.NoError(t, json.Unmarshal([]byte(`{"plugins": {
		"old": {"recognises": {"plugin": "old", "files": ["old.yml"], "settings": {}}},
		"next": {"recognises": {"plugin": "next", "files": ["next.yml"], "settings": {}, "addresses": ["example.com/a/"], "smells": ["of a later release"]}}
	}}`), &m))
	got := m.Declarations()
	require.Len(t, got, 2)
	assert.Empty(t, got["old"].Addresses)
	assert.Equal(t, []string{"example.com/a/"}, got["next"].Addresses)
}
