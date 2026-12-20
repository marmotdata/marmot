package azuredevops

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestResolveResource(t *testing.T) {
	for name, tc := range map[string]struct {
		typ, name string
		want      resourceRef
		ok        bool
	}{
		"same project":    {typ: "git", name: "orders-service", want: resourceRef{key: "retail/orders-service"}, ok: true},
		"other project":   {typ: "git", name: "Platform/Templates", want: resourceRef{key: "platform/templates"}, ok: true},
		"tfsgit":          {typ: "TfsGit", name: "dbt", want: resourceRef{key: "retail/dbt"}, ok: true},
		"github":          {typ: "github", name: "marmotdata/marmot", want: resourceRef{mrn: "mrn://asset/repository/github/marmotdata.marmot"}, ok: true},
		"github no owner": {typ: "github", name: "marmot"},
		"bitbucket":       {typ: "bitbucket", name: "team/repo"},
		"too deep":        {typ: "git", name: "a/b/c"},
	} {
		t.Run(name, func(t *testing.T) {
			got, ok := resolveResource("Retail", tc.typ, tc.name)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}
