package runs

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/lineage"
)

func TestLinksOfUnknownTypesAreBoundedAndTheRunSaysSo(t *testing.T) {
	t.Parallel()
	for name, wrap := range map[string]func(lineage.Service) lineage.Service{
		"together":   func(s lineage.Service) lineage.Service { return s },
		"one by one": func(s lineage.Service) lineage.Service { return oneByOne{s} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newDocsTestEnv(t)
			e.run(t, "tables", "", docAssets, nil, nil)
			e.service, _, _ = linkService(e.pool, wrap)
			links := make([]LineageInput, 25)
			for i := range links {
				links[i] = linkOf(fmt.Sprintf("R%d", i))
			}
			out, _ := e.run(t, "many", "user:ana", docAssets, links, nil)
			failed := 0
			for _, l := range out.Lineage {
				if l.Status == StatusFailed {
					failed++
					assert.Contains(t, l.Error, "at most 20 links")
				}
			}
			assert.Equal(t, 5, failed)
			require.Len(t, out.Warnings, 1)
			assert.Contains(t, out.Warnings[0], "5 items of lineage left out, between "+customersMRN+" and "+ordersMRN)
			assert.Equal(t, []string{"two assets can have at most 20 links of types that Marmot doesn't know"}, stringsOf(t, e.pool, `SELECT DISTINCT error_message FROM run_entities WHERE entity_type = 'lineage' AND status = 'failed'`))
			assert.Len(t, e.said(t), 20)

			// Five for five others: what goes makes room for what comes
			swapped := slices.Clone(links[:20])
			for i := range 5 {
				swapped[i] = linkOf(fmt.Sprintf("NEW%d", i))
			}
			out, _ = e.run(t, "many", "user:ana", docAssets, swapped, nil)
			assert.Empty(t, out.Warnings)
			assert.Equal(t, 5, out.LineageDeleted)
			for i, l := range out.Lineage {
				want := StatusUnchanged
				if i < 5 {
					want = StatusCreated
				}
				assert.Equal(t, want, l.Status, l.Type)
			}
			assert.Len(t, e.said(t), 20)

			// Types that Marmot knows and whatever a schedule sends still fit
			out, _ = e.run(t, "other", "user:ben", docAssets, []LineageInput{linkOf("DEPENDS_ON"), linkOf("TRIGGERS")}, nil)
			assert.Empty(t, out.Warnings)
			e.run(t, "core", "schedule:1", docAssets, []LineageInput{linkOf("OWN")}, nil)
			assert.Len(t, e.said(t), 23)

			gone, _ := e.run(t, "many", "user:ana", docAssets, nil, nil)
			assert.Equal(t, 20, gone.LineageDeleted)
			assert.Equal(t, []string{"DEPENDS_ON by other", "OWN by core", "TRIGGERS by other"}, e.said(t))
		})
	}
}
