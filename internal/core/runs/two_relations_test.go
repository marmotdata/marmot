package runs

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func linkOf(kind string) LineageInput {
	return LineageInput{Source: customersMRN, Target: ordersMRN, Type: kind}
}

func (e *docsTestEnv) said(t *testing.T) []string {
	t.Helper()
	return stringsOf(t, e.pool, `SELECT concat_ws(' by ', type, declared_by) FROM lineage_edges WHERE origin = 'declared' ORDER BY 1`)
}

func TestTwoPipelinesSayTwoThingsOfOnePair(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"DEPLOYS", "EXPOSES", "REFERENCES"} {
		t.Run(first, func(t *testing.T) {
			t.Parallel()
			e := newDocsTestEnv(t)
			e.run(t, "one", "user:one", docAssets, []LineageInput{linkOf(first)}, nil)
			out, _ := e.run(t, "two", "schedule:two", docAssets, []LineageInput{linkOf("FEEDS")}, nil)
			assert.Equal(t, StatusCreated, out.Lineage[0].Status)
			assert.ElementsMatch(t, []string{first + " by one", "FEEDS by two"}, e.said(t))

			// Each run after that leaves the other's alone
			again, _ := e.run(t, "one", "user:one", docAssets, []LineageInput{linkOf(first)}, nil)
			assert.Equal(t, StatusUnchanged, again.Lineage[0].Status)
			assert.ElementsMatch(t, []string{first + " by one", "FEEDS by two"}, e.said(t))

			// The one that stops saying it takes off its own only
			gone, _ := e.run(t, "one", "user:one", docAssets, nil, nil)
			assert.Equal(t, 1, gone.LineageDeleted)
			assert.Equal(t, []string{"FEEDS by two"}, e.said(t))
		})
	}
}

func TestOneRunSaysTwoThingsOfOnePair(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	out, _ := e.run(t, "one", "", docAssets, []LineageInput{linkOf("FEEDS"), linkOf("FOREIGN_KEY"), linkOf("feeds")}, nil)
	assert.Len(t, out.Lineage, 3)
	assert.Equal(t, []string{"FEEDS by one", "FOREIGN_KEY by one"}, e.said(t), "capitals make no other relation")

	out, _ = e.run(t, "one", "", docAssets, []LineageInput{linkOf("FOREIGN_KEY")}, nil)
	assert.Equal(t, 1, out.LineageDeleted)
	assert.Equal(t, []string{"FOREIGN_KEY by one"}, e.said(t))
}

func TestALinkWithoutATypeIsWithdrawnToo(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	e.run(t, "one", "", docAssets, []LineageInput{linkOf(""), linkOf("DIRECT")}, nil)
	assert.Equal(t, []string{"DIRECT by one"}, e.said(t))
	e.run(t, "one", "", docAssets, nil, nil)
	assert.Empty(t, e.said(t))
}

// Letters that Go and Postgres write in different capitals make no new link on every run.
func TestATypeInOtherLettersIsStoredOnce(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	for range 3 {
		e.run(t, "one", "", docAssets, []LineageInput{linkOf("straße ŉ ı")}, nil)
	}
	assert.Len(t, e.said(t), 1)
}

// Both relations a person drew come back with an asset that a run removed and sent again.
func TestTwoRelationsComeBackWithTheirAsset(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	orders, customers := docAssets[:1], docAssets[1:]
	e.run(t, "keeps", "", customers, nil, nil)
	e.run(t, e.pipeline, "", orders, nil, nil)
	for _, kind := range []string{"FEEDS", "REFERENCES"} {
		_, err := e.lineage.CreateDeclaredLineage(t.Context(), customersMRN, ordersMRN, kind, "", "Ana Lopez", nil)
		require.NoError(t, err)
	}
	e.run(t, e.pipeline, "", []CreateAssetInput{tableInput("else")}, nil, nil)
	require.Empty(t, e.said(t))
	e.run(t, e.pipeline, "", orders, nil, nil)
	assert.Equal(t, []string{"FEEDS by Ana Lopez", "REFERENCES by Ana Lopez"}, e.said(t))
}
