package discourse

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

func TestARestrictedCategoryGoesWithWhatIsBelowIt(t *testing.T) {
	for name, restricted := range map[string]any{"restricted": true, "not sent": nil} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.categories[0]["read_restricted"] = restricted
			r, err := (&Source{noSleep: true}).Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(map[string]any{"topic_categories": []any{"engineering/runbooks"}}))
			require.NoError(t, err)
			at := func(kind, part string) string { return "mrn://asset/" + kind + `/discourse/"` + f.host() + `".` + part }
			for m, a := range byMRN(r) {
				if a.Type == categoryType || a.Type == topicType {
					assert.True(t, a.AttachOnly, m)
					assert.Nil(t, a.Name)
				}
			}
			// The tag deploy is sent empty, so Marmot is told what went from it.
			for _, m := range []string{at("category", "1"), at("category", "2"), at("category", "3"), at("topic", "10"), at("topic", "11"), at("tag", "layoffs")} {
				assert.Contains(t, byMRN(r), m)
			}
			assert.Empty(t, r.Documentation)
			assert.NotContains(t, edges(r), at("category", "1")+" CONTAINS "+at("category", "2"))

			r = discover(t, f, map[string]any{"restricted_topics": true})
			assert.Contains(t, byMRN(r), at("category", "3"))
			assert.Contains(t, byMRN(r), at("topic", "15"))
		})
	}
}

func TestWhoMaySeeGroupsAndTagGroups(t *testing.T) {
	level := func(n int) *int { return &n }
	assert.True(t, open(level(0)))
	assert.True(t, open(level(1)))
	assert.False(t, open(level(2)))
	assert.False(t, open(nil))
	assert.True(t, tagGroup{Permissions: map[string]int{"0": 3, "3": 1}}.open())
	assert.True(t, tagGroup{Permissions: map[string]int{"everyone": 1}}.open())
	assert.False(t, tagGroup{Permissions: map[string]int{"3": 1}}.open())
	assert.False(t, tagGroup{}.open())
}

// With tags_listed_by_group, Discourse lists grouped tags under extras and not among the tags.
func TestAHiddenTagLeavesTopicsWhenTagsAreListedByGroup(t *testing.T) {
	f := newFake(t)
	f.tagsByGroup = true
	raw, err := json.Marshal(discover(t, f, nil))
	require.NoError(t, err)
	assert.NotContains(t, string(raw), `"layoffs"`)
	assert.Contains(t, string(raw), "orders")
}
