package plugin

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/asset"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

func TestAFilterLetsThroughWhatARunNamesByItsMRNAlone(t *testing.T) {
	for _, filter := range []map[string]any{{"include": []any{".+"}}, {"include": []any{"^orders$"}}, {"exclude": []any{"^$"}}} {
		closed, named, plain := "mrn://asset/repository/github/a", "mrn://asset/table/snowflake/b", "mrn://asset/table/postgresql/c"
		name, none := "secret", ""
		r := &DiscoveryResult{Assets: []asset.Asset{
			{MRN: &closed, Type: "Repository", AttachOnly: true},
			{MRN: &closed, Name: &none, Type: "Repository", AttachOnly: true},
			{MRN: &named, Name: &name, Type: "Table", AttachOnly: true},
			{MRN: &plain, Type: "Table"},
		}}
		passes := pluginsdk.ShouldIncludeResource(name, filterOf(t, filter))
		FilterDiscoveryResult(r, RawPluginConfig{"filter": filter})
		var got []string
		for _, a := range r.Assets {
			got = append(got, *a.MRN)
		}
		want := []string{closed, closed}
		if passes {
			want = append(want, named)
		}
		assert.Equal(t, want, got, "%v", filter)
	}
}

func filterOf(t *testing.T, filter map[string]any) pluginsdk.Filter {
	t.Helper()
	base, err := UnmarshalPluginConfig[BaseConfig](RawPluginConfig{"filter": filter})
	assert.NoError(t, err)
	return *base.Filter
}

// A run that only names what it leaves out found nothing to catalog, and how much that was is nobody's to know.
func TestWhatARunNamesByItsMRNAloneIsNothingToCatalog(t *testing.T) {
	closed := "mrn://asset/repository/github/a"
	r := &DiscoveryResult{Assets: []asset.Asset{{MRN: &closed, Type: "Repository", AttachOnly: true}}}
	assert.Empty(t, Catalogued(r))
	assert.Equal(t, FoundNothing(pluginsdk.Meta{}, nil, &DiscoveryResult{}, 0), FoundNothing(pluginsdk.Meta{}, nil, r, 0))
	assert.NotEmpty(t, FoundNothing(pluginsdk.Meta{}, nil, r, 0))
}
