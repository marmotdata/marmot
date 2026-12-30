package gitbook

import (
	"bytes"
	"net/http"
	"slices"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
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
		"a collection the token cannot see":   {change: func(f *fake) { f.item(secondSpaces, "sp2")["parent"] = "col9" }, want: without("On-call", "Escalation")},
		"a closed site":                       {change: set(sitesRoute, "site2", nil), want: without("Partner portal", "On-call", "Escalation")},
		"a closed site with sites turned off": {change: set(sitesRoute, "site2", nil), extra: map[string]any{"include_sites": false}, want: without("Acme docs", "Partner portal", "On-call", "Escalation")},
		"a site with an unknown level":        {change: set(sitesRoute, "site2", "someone"), want: without("Partner portal", "On-call", "Escalation")},
		"an open site in a closed collection": {change: func(f *fake) {
			set(collectionsRoute, "col2", nil)(f)
			set(sitesRoute, "site2", "read")(f)
		}, want: without("Runbooks")},
		"a site that inherits in a closed collection": {change: func(f *fake) {
			set(collectionsRoute, "col2", nil)(f)
			set(sitesRoute, "site2", "inherit")(f)
		}, want: without("Runbooks", "On-call", "Escalation")},
		"a closed public site":  {change: set(sitesRoute, "site1", nil), want: everything},
		"a closed public space": {change: set(firstSpaces, "sp1", nil), want: everything},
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

// Only the levels of collections and spaces tell whether GitBook says who may open what.
func TestASitesLevelDoesNotSpeakForTheRest(t *testing.T) {
	want := names(discover(t, newFake(t), nil))
	f := newFake(t)
	for _, i := range [][2]string{{collectionsRoute, "col1"}, {collectionsRoute, "col2"}, {firstSpaces, "sp1"}, {secondSpaces, "sp2"}, {secondSpaces, "sp3"}} {
		f.item(i[0], i[1])["defaultLevel"] = nil
	}
	f.item(sitesRoute, "site1")["defaultLevel"] = "read"
	assert.Equal(t, want, names(discover(t, f, nil)))
}

func TestTheSmallestPlanWithTheRestTurnedOff(t *testing.T) {
	for _, status := range []int{http.StatusPaymentRequired, http.StatusForbidden, http.StatusNotFound} {
		f := newFake(t)
		f.fail["/orgs/org1/sites"], f.fail["/orgs/org1/members"] = []int{status}, []int{status}
		result := discover(t, f, map[string]any{"include_sites": false, "include_members": false, "include_content": false, "include_links": false})
		assert.Contains(t, names(result), "On-call")
		assert.NotContains(t, names(result), "Partner portal")
	}
}

// closedOrg is an organization whose members may open nothing unless something says so.
func closedOrg(t *testing.T) *fake {
	f := newFake(t)
	f.item("/orgs", "org1")["defaultRole"] = nil
	return f
}

// Null is also what GitBook sends when people who join by themselves become guests while every member may read, so it closes nothing.
func TestAnOrganizationWithoutADefaultRoleKeepsWhatInherits(t *testing.T) {
	everything := names(discover(t, newFake(t), nil))
	inherit := func(route, id string) func(*fake) {
		return func(f *fake) { f.item(route, id)["defaultLevel"] = inheritLevel }
	}
	for name, tc := range map[string]struct {
		change func(*fake)
		warns  bool
	}{
		"nothing inherits all the way up": {change: func(*fake) {}},
		"a collection":                    {change: inherit(collectionsRoute, "col1"), warns: true},
		"a space in no collection":        {change: func(f *fake) { delete(f.item(secondSpaces, "sp2"), "parent") }, warns: true},
		"a site":                          {change: inherit(sitesRoute, "site2"), warns: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := closedOrg(t)
			tc.change(f)
			var out bytes.Buffer
			was := log.Logger
			log.Logger = zerolog.New(&out)
			t.Cleanup(func() { log.Logger = was })
			assert.Equal(t, everything, names(discover(t, f, nil)))
			assert.Equal(t, tc.warns, strings.Contains(out.String(), `"organization":"org1","message":"GitBook names no default role`), out.String())
		})
	}

	// A level of its own still closes.
	f := closedOrg(t)
	f.item(collectionsRoute, "col1")["defaultLevel"] = inheritLevel
	f.item(collectionsRoute, "col2")["defaultLevel"] = nil
	got := names(discover(t, f, nil))
	assert.Contains(t, got, "Engineering")
	assert.NotContains(t, got, "Runbooks")
	assert.NotContains(t, got, "On-call")
}

func TestARefusedSiteIsSkippedAlone(t *testing.T) {
	for _, off := range []bool{false, true} {
		f := newFake(t)
		f.item(sitesRoute, "site2")["defaultLevel"] = nil
		f.fail["/orgs/org1/sites/site1/site-spaces"] = []int{http.StatusForbidden}
		result := discover(t, f, map[string]any{"include_sites": !off})
		got := names(result)
		assert.NotContains(t, got, "On-call", "the other site still closes its space")
		assert.Equal(t, !off, slices.Contains(got, "Acme docs"), "the site itself was read")
		assert.Empty(t, result.NotRead, "Marmot would keep the spaces that closed since")
	}
}

func TestSitesAreNotReadWhenNobodyAsksWhoMayOpenASpace(t *testing.T) {
	f := newFake(t)
	discover(t, f, map[string]any{"include_sites": false, "spaces": []any{"sp2"}, "include_limited": true})
	assert.NotContains(t, f.paths(), "GET /orgs/org1/sites")
}

func TestOnlyTheTextsOfSpacesEveryMemberMayOpenAreOpen(t *testing.T) {
	set := func(route, id string, level any) func(*fake) {
		return func(f *fake) { f.item(route, id)["defaultLevel"] = level }
	}
	// Escalation is a page of sp2, which is in the collection col2 and on site2.
	for name, tc := range map[string]struct {
		change func(*fake)
		extra  map[string]any
		open   bool
	}{
		"a level of its own":            {change: set(secondSpaces, "sp2", "read"), open: true},
		"a public space":                {change: func(f *fake) { f.item(secondSpaces, "sp2")["visibility"] = "public" }, open: true},
		"an open site":                  {change: set(sitesRoute, "site2", "read"), open: true},
		"an open collection":            {change: func(f *fake) { set(collectionsRoute, "col2", "read")(f); set(sitesRoute, "site2", inheritLevel)(f) }, open: true},
		"an organization that says":     {change: func(f *fake) { inheritAll(f); f.item("/orgs", "org1")["defaultRole"] = "read" }, open: true},
		"an organization that does not": {change: func(f *fake) { inheritAll(f); f.item("/orgs", "org1")["defaultRole"] = nil }},
		"a site that does not say":      {change: func(f *fake) { delete(f.item(sitesRoute, "site2"), "defaultLevel") }},
		"a site that is refused":        {change: func(f *fake) { f.fail["/orgs/org1/sites/site2/site-spaces"] = []int{http.StatusForbidden} }},
		"limited but named":             {change: set(secondSpaces, "sp2", nil), extra: map[string]any{"spaces": []any{"sp2"}}},
		"open and named":                {change: set(sitesRoute, "site2", "read"), extra: map[string]any{"spaces": []any{"sp2"}, "include_sites": false}, open: true},
		"limited but included":          {change: set(secondSpaces, "sp2", nil), extra: map[string]any{"include_limited": true}, open: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			set(secondSpaces, "sp2", inheritLevel)(f)
			tc.change(f)
			result := discover(t, f, tc.extra)
			found := false
			for _, a := range result.Assets {
				if a.Type != pageType || *a.Name != "Escalation" {
					continue
				}
				found = true
				assert.Equal(t, tc.open, slices.Contains(result.Statistics, pluginsdk.Statistic{AssetMRN: *a.MRN, MetricName: "marmot.text.open", Value: 1}))
				assert.Equal(t, !tc.open, a.Metadata["text_closed_reason"] != nil)
			}
			assert.True(t, found)
		})
	}
}

func inheritAll(f *fake) {
	for _, i := range [][2]string{{collectionsRoute, "col1"}, {collectionsRoute, "col2"}, {secondSpaces, "sp2"}, {sitesRoute, "site2"}} {
		f.item(i[0], i[1])["defaultLevel"] = inheritLevel
	}
}
