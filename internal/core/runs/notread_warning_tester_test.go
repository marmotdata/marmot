package runs

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// By the tester of "not read": can the warning say something false?

func TestWarningTry_EveryCount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		known, guessed int
		want           string
	}{
		{0, 0, "R."},
		{1, 0, "R. Marmot kept the asset it already had from there."},
		{2, 0, "R. Marmot kept the 2 assets it already had from there."},
		{0, 1, "R. Marmot kept an asset that may belong to it."},
		{0, 2, "R. Marmot kept 2 assets that may belong to it."},
		{1, 1, "R. Marmot kept the asset it already had from there, and one more that may belong to it."},
		{1, 2, "R. Marmot kept the asset it already had from there, and 2 more that may belong to it."},
		{2, 1, "R. Marmot kept the 2 assets it already had from there, and one more that may belong to it."},
		{2, 2, "R. Marmot kept the 2 assets it already had from there, and 2 more that may belong to it."},
	} {
		kept := map[string]bool{}
		for i := range tc.known {
			kept[fmt.Sprint("k", i)] = true
		}
		for i := range tc.guessed {
			kept[fmt.Sprint("g", i)] = false
		}
		assert.Equal(t, tc.want, notReadWarning("R.", kept))
	}
}

func TestWarningTry_KnownAndGuessedInEitherOrder(t *testing.T) {
	t.Parallel()
	b, unknown := NotReadInput{Under: at("node/b"), Reason: "R."}, NotReadInput{Under: at("node/new"), Reason: "R."}
	for _, parts := range [][]NotReadInput{{b, unknown}, {unknown, b}} {
		e := newTrial(t)
		e.ok(t, things([]string{"node/a", "node/b", "vm/1", "pool/p"}, [2]string{"node/b", "vm/1"}))
		for range 2 {
			r := e.ok(t, things([]string{"node/a"}), parts...)
			assert.Equal(t, []string{"R. Marmot kept the 2 assets it already had from there, and one more that may belong to it."}, r.Warnings)
			for _, m := range []string{"node/b", "vm/1", "pool/p"} {
				assert.True(t, e.has(t, at(m)))
			}
		}
	}
}

func TestWarningTry_AnAssetKnownElsewhereMayNotBelongToANewNode(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"node/a", "node/b", "vm/1"}, [2]string{"node/b", "vm/1"}))
	r := e.ok(t, things([]string{"node/a"}), NotReadInput{Under: at("node/b"), Reason: "The node b is off."}, NotReadInput{Under: at("node/new"), Reason: "The node new is off."})
	assert.Equal(t, []string{"The node b is off. Marmot kept the 2 assets it already had from there.", "The node new is off."}, r.Warnings)
}

func TestWarningTry_MoreThanTwentyReasons(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	had := []string{"node/a", "node/b"}
	var parts []NotReadInput
	for i := range 22 {
		had = append(had, fmt.Sprintf("kind%d/x", i)) // A kind the pipeline never had is not spoken of
		parts = append(parts, NotReadInput{Type: fmt.Sprintf("kind%d", i), Reason: fmt.Sprintf("Kind %d can't be read.", i)})
	}
	e.ok(t, things(had))
	parts = append(parts, NotReadInput{Under: at("node/b"), Reason: "Kind 21 can't be read."})
	r := e.ok(t, things([]string{"node/a"}), parts...)
	require.Len(t, r.Warnings, 21)
	t.Log("23 parts, 22 reasons, 20 lines shown:", r.Warnings[20])
	assert.True(t, e.has(t, at("node/b")), "kept though its line is not shown")
}

func TestRead_TheWarningWhenEverythingKnownThereHasMoved(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"cluster/c", "node/a", "node/b", "vm/1", "pool/p"}, [2]string{"node/b", "vm/1"}, [2]string{"cluster/c", "pool/p"}))
	r := e.ok(t, things([]string{"cluster/c", "node/a", "node/b", "vm/1"}, [2]string{"node/a", "vm/1"}), NotReadInput{Under: at("node/b"), Reason: "The node b is off."})
	require.Len(t, r.Warnings, 1)
	assert.NotContains(t, r.Warnings[0], "has no record of what was there", "Marmot knew that vm/1 was there")
}

func TestRead_TheWarningDoesNotOfferWhatHoldsThePart(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"cluster/c", "node/a", "node/b", "vm/1"}, [2]string{"cluster/c", "node/a"}, [2]string{"cluster/c", "node/b"}, [2]string{"node/b", "vm/1"}))
	r := e.ok(t, things([]string{"cluster/c", "node/a"}, [2]string{"cluster/c", "node/a"}), NotReadInput{Under: at("vm/1"), Reason: "The guest 1 can't be read."})
	assert.Equal(t, []string{"The guest 1 can't be read. Marmot kept the asset it already had from there."}, r.Warnings, "node/b holds the guest and can't belong to it")
}
