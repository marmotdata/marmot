package markdown

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// roundTrip applies edits, works out their undo and checks the undo
// restores the original exactly.
func roundTrip(t *testing.T, before string, edits []edit) (string, []edit) {
	t.Helper()
	after, hunks, err := applyEdits(before, edits)
	require.NoError(t, err)
	undo, err := undoEdits(before, after, hunks)
	require.NoError(t, err)
	restored, _, err := applyEdits(after, undo)
	require.NoError(t, err)
	require.Equal(t, before, restored)
	return after, undo
}

func TestApplyAndUndoEdits(t *testing.T) {
	doc := "---\nkind: runbook\nstatus: draft\n---\n# Restart\n\n1. Scale down.\n2. Scale up.\n"

	t.Run("a replacement", func(t *testing.T) {
		after, undo := roundTrip(t, doc, []edit{{old: "status: draft", new: "status: active"}})
		assert.Contains(t, after, "status: active")
		assert.Equal(t, []edit{{old: "status: active", new: "status: draft"}}, undo)
	})
	t.Run("a deletion needs context to undo", func(t *testing.T) {
		after, undo := roundTrip(t, doc, []edit{{old: "2. Scale up.\n", new: ""}})
		assert.NotContains(t, after, "Scale up")
		require.Len(t, undo, 1)
		assert.NotEmpty(t, undo[0].old)
	})
	t.Run("three edits, two of them touching", func(t *testing.T) {
		roundTrip(t, doc, []edit{
			{old: "Scale down.", new: "Scale the consumer down."},
			{old: "consumer down.\n2.", new: "consumer down.\n2. Wait.\n3."},
			{old: "kind: runbook", new: "kind: guide"},
		})
	})
	t.Run("an edit inside an earlier edit's text", func(t *testing.T) {
		roundTrip(t, doc, []edit{
			{old: "# Restart", new: "# Restart the consumers"},
			{old: "the consumers", new: "the Kafka consumers"},
		})
	})
	t.Run("a replacement whose new text repeats elsewhere", func(t *testing.T) {
		text := "a\nsame\nb\nother\nc\n"
		after, undo := roundTrip(t, text, []edit{{old: "other", new: "same"}})
		assert.Equal(t, "a\nsame\nb\nsame\nc\n", after)
		assert.Greater(t, len(undo[0].old), len("same"), "widened until unique")
	})
	t.Run("not found and ambiguous", func(t *testing.T) {
		_, _, err := applyEdits(doc, []edit{{old: "missing", new: "x"}})
		assert.ErrorIs(t, err, errNoMatch)
		_, _, err = applyEdits(doc, []edit{{old: "Scale", new: "x"}})
		assert.ErrorContains(t, err, "occurs 2 times")
	})
	t.Run("too large to undo", func(t *testing.T) {
		big := strings.Repeat("x", 1000)
		text := "start\n" + big + "\nend\n"
		after, hunks, err := applyEdits(text, []edit{{old: "start\n" + big[:900], new: ""}})
		require.NoError(t, err)
		_, err = undoEdits(text, after, hunks)
		assert.NoError(t, err)
		text = strings.Repeat("line\n", 300) + "unique\n"
		after, hunks, err = applyEdits(text, []edit{{old: "unique\n", new: "line\n"}})
		require.NoError(t, err)
		_, err = undoEdits(text, after, hunks)
		assert.Error(t, err, "every line is the same, so no passage short enough is unique")
	})
}

func TestUnifiedDiff(t *testing.T) {
	var lines []string
	for i := 0; i < 30; i++ {
		lines = append(lines, fmt.Sprintf("line %d", i))
	}
	before := strings.Join(lines, "\n")
	after, hunks, err := applyEdits(before, []edit{
		{old: "line 10\n", new: "line ten\n"},
		{old: "line 25", new: "line 25\nline 25b"},
		{old: "line 12", new: "line twelve"},
	})
	require.NoError(t, err)
	diff := unifiedDiff("a.md", before, after, hunks)
	assert.Equal(t, `--- a/a.md
+++ b/a.md
@@ -8,9 +8,9 @@
 line 7
 line 8
 line 9
-line 10
+line ten
 line 11
-line 12
+line twelve
 line 13
 line 14
 line 15
@@ -23,7 +23,8 @@
 line 22
 line 23
 line 24
-line 25
+line 25
+line 25b
 line 26
 line 27
 line 28
`, diff)
}
