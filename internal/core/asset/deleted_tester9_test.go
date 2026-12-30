package asset

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// This test is by someone who did not build the change. It was written at ab401614f. A deleted source comes last among those of its rank and keeps its place before lower ones, whoever changed last and in whatever order they are read.
func TestTheRankOfADeletedSource(t *testing.T) {
	const day = 24 * time.Hour
	now := time.Now()
	said := func(writer, role string, past bool, ago time.Duration, tags ...string) Contribution {
		about := writer + " says"
		return Contribution{Writer: writer, Role: role, Past: past, ChangedAt: now.Add(-ago), LastSeenAt: now.Add(-ago), Fields: ContributionFields{
			Type: "Table", Description: &about, Tags: tags, Schema: map[string]string{writer: "[]"}, Metadata: map[string]interface{}{"owner": writer, writer: "yes"},
		}}
	}
	for name, tc := range map[string]struct {
		all  []Contribution
		wins string
		tags []string
	}{
		"warehouse deleted, dbt stays":              {[]Contribution{said("pg", RoleNative, true, 9*day, "p"), said("dbt", RoleFederated, false, 0, "d")}, "pg", []string{"p", "d"}},
		"dbt deleted, warehouse stays":              {[]Contribution{said("pg", RoleNative, false, 9*day, "p"), said("dbt", RoleFederated, true, 0, "d")}, "pg", []string{"p"}},
		"dbt deleted, warehouse has no tags":        {[]Contribution{said("pg", RoleNative, false, 9*day), said("dbt", RoleFederated, true, 0, "d")}, "pg", []string{"d"}},
		"one of two warehouses deleted":             {[]Contribution{said("old", RoleNative, true, 0, "o"), said("new", RoleNative, false, 9*day, "n")}, "new", []string{"n"}},
		"two deleted, a lower one stays":            {[]Contribution{said("a", RoleNative, true, 9*day, "a"), said("b", RoleNative, true, 0, "b"), said("dbt", RoleFederated, false, 0, "d")}, "b", []string{"a", "b", "d"}},
		"warehouse and one dbt deleted, dbt stays":  {[]Contribution{said("pg", RoleNative, true, 9*day, "p"), said("old", RoleFederated, true, 0, "o"), said("dbt", RoleFederated, false, 9*day, "d")}, "pg", []string{"p", "d"}},
		"warehouse deleted, community plugin stays": {[]Contribution{said("pg", RoleNative, true, 9*day, "p"), said("comm", RoleCommunity, false, 0, "c")}, "pg", []string{"p", "c"}},
		"a person's asset, warehouse deleted":       {[]Contribution{said("api:user:1", RoleManual, false, 9*day, "m"), said("pg", RoleNative, true, 0, "p")}, "api:user:1", []string{"m"}},
	} {
		t.Run(name, func(t *testing.T) {
			for range len(tc.all) {
				tc.all = append(tc.all[1:], tc.all[0])
				merged := MergeContributions(slices.Clone(tc.all))
				assert.Equal(t, tc.wins+" says", *merged.Description)
				assert.Equal(t, tc.wins, merged.Metadata["owner"])
				assert.Contains(t, merged.Schema, tc.wins)
				assert.ElementsMatch(t, tc.tags, merged.Tags)
				for _, c := range tc.all {
					assert.Contains(t, merged.Metadata, c.Writer, "what only one says stays")
				}
			}
		})
	}
}
