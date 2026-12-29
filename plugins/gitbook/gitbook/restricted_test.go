package gitbook

import (
	"slices"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

// item finds one entry of a list the fake serves.
func (f *fake) item(route, id string) map[string]any {
	for _, i := range f.routes[route].(map[string]any)["items"].([]any) {
		if m := i.(map[string]any); m["id"] == id {
			return m
		}
	}
	f.t.Fatalf("no %s in %s", id, route)
	return nil
}

const (
	collectionsRoute = "/orgs/org1/collections"
	firstSpaces      = "/orgs/org1/spaces"
	secondSpaces     = "/orgs/org1/spaces?page=p2"
	sitesRoute       = "/orgs/org1/sites"
)

func names(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, a := range result.Assets {
		out = append(out, *a.Name)
	}
	slices.Sort(out)
	return out
}

func TestDiscoverLeavesOutWhatNotEveryMemberMayOpen(t *testing.T) {
	everything := names(discover(t, newFake(t), nil))
	without := func(gone ...string) []string {
		return slices.DeleteFunc(slices.Clone(everything), func(n string) bool { return slices.Contains(gone, n) })
	}
	set := func(route, id string, level any) func(*fake) {
		return func(f *fake) { f.item(route, id)["defaultLevel"] = level }
	}
	for name, tc := range map[string]struct {
		change func(*fake)
		extra  map[string]any
		want   []string
	}{
		"a space with no access":        {change: set(secondSpaces, "sp2", nil), want: without("On-call", "Escalation")},
		"a space with an unknown level": {change: set(secondSpaces, "sp2", "someone"), want: without("On-call", "Escalation")},
		"a space without the field":     {change: func(f *fake) { delete(f.item(secondSpaces, "sp2"), "defaultLevel") }, want: without("On-call", "Escalation")},
		"a space every member may read": {change: set(secondSpaces, "sp2", "read"), want: everything},
		"below a closed collection":     {change: set(collectionsRoute, "col2", nil), want: without("Runbooks", "On-call", "Escalation")},
		// Handbook is public, so it stays when the collection around it goes.
		"two levels below a closed collection": {change: set(collectionsRoute, "col1", nil), want: without("Engineering", "Runbooks", "On-call", "Escalation")},
		"opened below a closed collection": {change: func(f *fake) {
			set(collectionsRoute, "col1", nil)(f)
			set(secondSpaces, "sp2", "read")(f)
		}, want: without("Engineering", "Runbooks")},
		"a collection the token cannot see": {change: func(f *fake) { f.item(secondSpaces, "sp2")["parent"] = "col9" }, want: without("On-call", "Escalation")},
		"a closed site":                     {change: set(sitesRoute, "site2", nil), want: without("Partner portal", "On-call", "Escalation")},
		"a closed public site":              {change: set(sitesRoute, "site1", nil), want: everything},
		"a closed public space":             {change: set(firstSpaces, "sp1", nil), want: everything},
		"named in the config": {
			change: func(f *fake) { set(collectionsRoute, "col1", nil)(f); set(secondSpaces, "sp2", nil)(f) },
			extra:  map[string]any{"spaces": []string{"sp1", "sp2"}}, want: without("Engineering", "Runbooks"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			tc.change(f)
			result := discover(t, f, tc.extra)
			assert.Equal(t, tc.want, names(result))
			mrns := byMRN(result)
			for _, e := range result.Lineage {
				if e.Type == containsEdge {
					assert.Contains(t, mrns, e.Source)
					assert.Contains(t, mrns, e.Target)
				}
			}
			if !slices.Contains(tc.want, "On-call") {
				assert.NotContains(t, f.paths(), "GET /spaces/sp2/content")
				assert.Empty(t, result.NotRead)
			}
		})
	}
}

func TestDiscoverKeepsAllWhenGitBookTellsNoLevel(t *testing.T) {
	want := names(discover(t, newFake(t), nil))
	f := newFake(t)
	for _, i := range [][2]string{{collectionsRoute, "col1"}, {collectionsRoute, "col2"}, {firstSpaces, "sp1"}, {secondSpaces, "sp2"}, {secondSpaces, "sp3"}} {
		f.item(i[0], i[1])["defaultLevel"] = nil
	}
	assert.Equal(t, want, names(discover(t, f, nil)))
}
