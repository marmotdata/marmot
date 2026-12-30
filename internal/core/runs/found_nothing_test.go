package runs

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/plugin"
)

func TestWithNothing(t *testing.T) {
	t.Parallel()
	const filter, zones = "The pipeline's filter leaves out every asset Marmot found (1): check its patterns.", "Runs of this pipeline in another zone still keep assets"
	links, assets := emptiedWarning(0, nil, 0, "id"), emptiedWarning(2, nil, 0, "id")
	for name, c := range map[string]struct {
		warnings []string
		nothing  string
		filtered bool
		want     []string
		found    bool
	}{
		"something was found":                         {warnings: []string{zones}, want: []string{zones}},
		"nothing, and nothing before":                 {nothing: "Nothing.", want: []string{"Nothing."}, found: true},
		"another warning stays":                       {warnings: []string{zones}, nothing: "Nothing.", want: []string{"Nothing.", zones}, found: true},
		"what was kept says so already":               {warnings: []string{zones, assets}, nothing: "Nothing.", want: []string{assets, zones}, found: true},
		"the filter is why no links came":             {warnings: []string{links, zones}, nothing: filter, filtered: true, want: []string{filter, zones}, found: true},
		"assets the filter lets through were kept":    {warnings: []string{assets}, nothing: filter, filtered: true, want: []string{assets}, found: true},
		"a container emptied beside others was found": {warnings: []string{emptiedWarning(1, []plugin.MissingInside{{Name: "shop"}}, 1, "id")}, want: []string{emptiedWarning(1, []plugin.MissingInside{{Name: "shop"}}, 1, "id")}, found: true},
	} {
		t.Run(name, func(t *testing.T) {
			got, found := WithNothing(c.warnings, c.nothing, c.filtered)
			assert.Equal(t, c.want, got)
			assert.Equal(t, c.found, found)
		})
	}
}
