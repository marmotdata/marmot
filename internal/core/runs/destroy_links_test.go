package runs

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/lineage"
)

func TestDestroyPipeline_TakesOnlyWhatItSaidItself(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		others func(*testing.T, *docsTestEnv)
		left   []string
	}{
		"another relation": {func(t *testing.T, e *docsTestEnv) {
			e.run(t, "other", "", docAssets, []LineageInput{linkOf("FEEDS")}, nil)
		}, []string{"FEEDS by other"}},
		"the same relation": {func(t *testing.T, e *docsTestEnv) {
			e.run(t, "other", "", docAssets, []LineageInput{linkOf("DEPLOYS")}, nil)
		}, []string{"DEPLOYS by other"}},
		"the same relation, said last by the one that goes": {func(t *testing.T, e *docsTestEnv) {
			e.run(t, "other", "", docAssets, []LineageInput{linkOf("DEPLOYS")}, nil)
			e.run(t, e.pipeline, "", docAssets, []LineageInput{linkOf("DEPLOYS")}, nil)
		}, []string{"DEPLOYS by docs-pipeline"}},
		"a person after it": {func(t *testing.T, e *docsTestEnv) {
			_, err := e.lineage.CreateDeclaredLineage(t.Context(), customersMRN, ordersMRN, "DEPLOYS", "", "Ana Lopez", nil)
			require.NoError(t, err)
		}, []string{"DEPLOYS by Ana Lopez"}},
		"an agent that was seen": {func(t *testing.T, e *docsTestEnv) {
			require.NoError(t, e.lineage.BatchObservedLineage(t.Context(), []lineage.ObservedEdge{{Source: customersMRN, Target: ordersMRN, Type: "DEPLOYS"}}))
		}, []string{}},
		"its own other owner": {func(t *testing.T, e *docsTestEnv) {
			e.run(t, e.pipeline, "user:second", docAssets, []LineageInput{linkOf("DEPLOYS")}, nil)
		}, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newDocsTestEnv(t)
			// The assets are another pipeline's, so that they stay
			e.run(t, "tables", "", docAssets, nil, nil)
			e.run(t, e.pipeline, "", docAssets, []LineageInput{linkOf("DEPLOYS")}, nil)
			tc.others(t, e)
			_, err := e.service.DestroyPipeline(t.Context(), e.pipeline)
			require.NoError(t, err)
			assert.ElementsMatch(t, tc.left, e.said(t))
			if name == "an agent that was seen" {
				assert.True(t, e.edgeExists(t, customersMRN, ordersMRN))
			}
		})
	}
}
