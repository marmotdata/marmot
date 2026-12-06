package markdown

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestKindOf(t *testing.T) {
	for _, name := range []string{"brand-voice", "Brand Voice", "brand_voice", " BRAND VOICE "} {
		k, ok := kindOf(name)
		require.True(t, ok, name)
		assert.Equal(t, "Brand Voice", k.assetType)
	}
	_, ok := kindOf("memo")
	assert.False(t, ok)
	assert.Len(t, kindIDs(), 10, "every kind Marmot offers")
}

func TestStatusOf(t *testing.T) {
	incident, _ := kindOf("incident")
	v, ok := incident.statusOf("Published")
	assert.True(t, ok)
	assert.Equal(t, "active", v, "the label of an agreed incident write-up")
	policy, _ := kindOf("policy")
	for _, s := range []string{"in_review", "In review", "in-review"} {
		v, ok := policy.statusOf(s)
		assert.True(t, ok, s)
		assert.Equal(t, "in_review", v)
	}
	_, ok = policy.statusOf("accepted")
	assert.False(t, ok, "a decision status is not a policy's")
}

func TestCleanFields(t *testing.T) {
	incident, _ := kindOf("incident")
	fields, problems := incident.cleanFields("active", map[string]any{
		"started_at":   time.Date(2026, 3, 4, 0, 0, 0, 0, time.UTC),
		"severity":     "sev9",
		"incident_url": "ftp://pager.example.com/1",
		"follow_ups": []any{
			map[string]any{"action": "Alert on lag", "owner": "Data", "status": "open"},
			map[string]any{"action": " "},
		},
	})
	assert.Equal(t, map[string]any{
		"started_at": "2026-03-04",
		"follow_ups": []any{map[string]any{"action": "Alert on lag", "owner": "Data", "status": "open"}},
	}, fields, "empty rows are dropped as Marmot drops them")
	assert.ElementsMatch(t, []string{
		"severity must be one of sev1, sev2, sev3, sev4",
		"incident_url must be a link starting with http:// or https://",
	}, problems)

	_, problems = incident.cleanFields("active", map[string]any{})
	assert.Equal(t, []string{"a incident needs started_at once it is active"}, problems)

	_, problems = incident.cleanFields("active", map[string]any{"started_at": "2026-01-01", "follow_ups": []any{map[string]any{"who": "x"}}})
	assert.Equal(t, []string{`follow_ups has no column "who"`}, problems)

	design, _ := kindOf("design-system")
	fields, problems = design.cleanFields("active", map[string]any{
		"version":   4.2,
		"platforms": "Web",
		"sources":   []any{map[string]any{"kind": "storybook", "url": "https://storybook.example.com"}},
	})
	assert.Empty(t, problems)
	assert.Equal(t, "4.2", fields["version"], "a number YAML read is still text")
	assert.Equal(t, []any{"Web"}, fields["platforms"], "one value is a one-item list")
}
