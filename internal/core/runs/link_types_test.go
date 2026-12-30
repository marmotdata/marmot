package runs

import (
	"fmt"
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
			assert.Contains(t, out.Warnings[0], "5 items of lineage left out")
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
