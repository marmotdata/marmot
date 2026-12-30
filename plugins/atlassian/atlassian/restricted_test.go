package atlassian

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// discoverUnread runs discovery for a Marmot that knows unread parts.
func (f *fakeAtlassian) discoverUnread(t *testing.T, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	result, err := (&Source{gatewayURL: f.srv.URL}).Discover(pluginsdk.AcceptNotRead(t.Context()), f.tokenConfig(extra))
	require.NoError(t, err)
	return result
}

// sent lists the assets a run describes, by the last part of their MRN, and those it only names so that they leave.
func sent(result *pluginsdk.DiscoveryResult) (described, named []string) {
	for _, a := range result.Assets {
		id := (*a.MRN)[strings.LastIndex(*a.MRN, ".")+1:]
		if a.AttachOnly {
			named = append(named, id)
		} else {
			described = append(described, id)
		}
	}
	slices.Sort(described)
	slices.Sort(named)
	return described, named
}

var onlyConfluence = map[string]any{"include_jira": false}

// The fake's tree is p-home, which holds p-run and the folder f-1, which holds p-folder.
func TestAPageOnlySomeMayViewIsLeftOutWithWhatIsBelowIt(t *testing.T) {
	for name, c := range map[string]struct {
		states map[string]string
		want   []string
	}{
		"no limits":             {nil, []string{"eng", "p-folder", "p-home", "p-run"}},
		"editing alone":         {map[string]string{"pages/p-run": "EDIT_RESTRICTED"}, []string{"eng", "p-folder", "p-home", "p-run"}},
		"one page":              {map[string]string{"pages/p-run": "VIEW_RESTRICTED"}, []string{"eng", "p-folder", "p-home"}},
		"an answer not known":   {map[string]string{"pages/p-run": "SOMETHING_NEW"}, []string{"eng", "p-folder", "p-home"}},
		"the folder":            {map[string]string{"folders/f-1": "VIEW_RESTRICTED"}, []string{"eng", "p-home", "p-run"}},
		"the page above it all": {map[string]string{"pages/p-home": "VIEW_RESTRICTED"}, []string{"eng"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.states = c.states
			result := f.discoverUnread(t, onlyConfluence)
			described, named := sent(result)
			assert.Equal(t, c.want, described)
			if len(c.want) == 1 {
				assert.Equal(t, []string{"p-folder", "p-home", "p-run"}, named, "with no page sent Marmot would keep them all")
			} else {
				assert.Empty(t, named)
			}
			assert.Empty(t, result.NotRead, "a page left out is not an unread one, which Marmot would keep")
			assert.Len(t, result.Documentation, len(c.want)-1)
		})
	}
}

func TestAnAnswerWithoutAStateIsALimit(t *testing.T) {
	f := newFake(t)
	f.answer(func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/p-run/restriction-state") }, map[string]any{})
	described, _ := sent(f.discoverUnread(t, onlyConfluence))
	assert.NotContains(t, described, "p-run")
	assert.Contains(t, described, "p-home")
}

func TestAFolderTheLoginMayNotReadIsLeftOutWithItsPages(t *testing.T) {
	for _, path := range []string{"/wiki/api/v2/folders/f-1", "/wiki/api/v2/folders/f-1/restriction-state"} {
		f := newFake(t)
		f.refuse(func(r *http.Request) bool { return r.URL.Path == path })
		result := f.discoverUnread(t, onlyConfluence)
		described, _ := sent(result)
		assert.Equal(t, []string{"eng", "p-home", "p-run"}, described)
		assert.Empty(t, result.NotRead)
	}
}

func TestFoldersThatHoldEachOtherAreLeftOut(t *testing.T) {
	f := newFake(t)
	f.answer(func(r *http.Request) bool { return r.URL.Path == "/wiki/api/v2/folders/f-1" }, map[string]any{"id": "f-1", "parentId": "f-1", "parentType": "folder"})
	described, _ := sent(f.discoverUnread(t, onlyConfluence))
	assert.Equal(t, []string{"eng", "p-home", "p-run"}, described)
}

// In an outage the pages whose limits are not known are unread, so Marmot keeps them, while one known to have a limit is named to leave.
func TestAnOutageKeepsPagesButNotOneKnownToHaveALimit(t *testing.T) {
	f := newFake(t)
	f.states = map[string]string{"pages/p-run": "VIEW_RESTRICTED"}
	next := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/wiki/api/v2/folders/") {
			http.Error(w, "{}", http.StatusBadGateway)
			return
		}
		next.ServeHTTP(w, r)
	})
	result := f.discoverUnread(t, onlyConfluence)
	described, named := sent(result)
	assert.Equal(t, []string{"eng", "p-home"}, described)
	assert.Equal(t, []string{"p-run"}, named)
	require.Len(t, result.NotRead, 1)
	assert.Equal(t, pageType, result.NotRead[0].Type)
	for _, a := range result.Assets {
		if a.AttachOnly {
			assert.Nil(t, a.Name)
			assert.Empty(t, a.Metadata)
		}
	}
}

// A page whose parent falls past max_pages_per_space still gets the parent's limit.
func TestAParentPastTheLimitIsReadByItself(t *testing.T) {
	f := newFake(t)
	f.answer(func(r *http.Request) bool { return r.URL.Path == "/wiki/api/v2/spaces/s1/pages" },
		map[string]any{"results": []any{map[string]any{"id": "p-run", "title": "Runbook", "parentId": "p-far", "parentType": "page"}}, "_links": map[string]any{}})
	f.answer(func(r *http.Request) bool { return r.URL.Path == "/wiki/api/v2/pages/p-far" }, map[string]any{"id": "p-far"})
	f.states = map[string]string{"pages/p-far": "VIEW_RESTRICTED"}
	result := f.discoverUnread(t, map[string]any{"include_jira": false, "max_pages_per_space": 1})
	described, _ := sent(result)
	assert.Equal(t, []string{"eng"}, described)
	assert.Empty(t, result.NotRead, "the space isn't named as unread, or Marmot would keep the pages below the limited one that fall past the limit")
}

func TestAnIssueOnlySomeMaySeeIsLeftOut(t *testing.T) {
	for name, c := range map[string]struct {
		fields string
		out    bool
	}{
		"neither field":         {`{}`, false},
		"both empty":            {`{"security":null,"issuerestriction":null}`, false},
		"no roles":              {`{"issuerestriction":{"issuerestrictions":{},"shouldDisplay":true}}`, false},
		"a security level":      {`{"security":{"id":"10001","name":"Managers"}}`, true},
		"roles":                 {`{"issuerestriction":{"issuerestrictions":{"projectrole":[{"id":"10002"}]},"shouldDisplay":true}}`, true},
		"a shape not known":     {`{"issuerestriction":["10002"]}`, true},
		"an object not known":   {`{"issuerestriction":{"roles":["10002"]}}`, true},
		"a level given by name": {`{"security":"Managers"}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.answer(func(r *http.Request) bool {
				return r.URL.Path == "/rest/api/3/search/jql" && strings.Contains(r.URL.Query().Get("jql"), `"ENG"`)
			}, map[string]any{"isLast": true, "issues": []any{
				map[string]any{"key": "ENG-7", "fields": json.RawMessage(c.fields)},
				map[string]any{"key": "ENG-8", "fields": map[string]any{"summary": "Open"}},
			}})
			result := f.discoverUnread(t, map[string]any{"include_confluence": false})
			described, _ := sent(result)
			assert.Contains(t, described, "eng-8")
			assert.Equal(t, c.out, !slices.Contains(described, "eng-7"))
			assert.Empty(t, result.NotRead)
		})
	}
}

func TestDiscoveryAsksForTheFieldsThatLimitAnIssue(t *testing.T) {
	f := newFake(t)
	f.discover(t, f.tokenConfig(map[string]any{"include_confluence": false}))
	asked := 0
	for _, r := range f.requests {
		if strings.Contains(r, "/search/jql?") {
			assert.Contains(t, r, "security%2Cissuerestriction")
			asked++
		}
	}
	assert.Positive(t, asked)
}

func TestAPrivateProjectIsLeftOutUnlessNamed(t *testing.T) {
	for _, named := range []bool{false, true} {
		f := newFake(t)
		f.answer(func(r *http.Request) bool { return r.URL.Path == "/rest/api/3/project/search" }, map[string]any{"isLast": true, "values": []any{
			map[string]any{"id": "1", "key": "ENG", "name": "Engineering", "isPrivate": true}, map[string]any{"id": "2", "key": "OPS", "name": "Operations"},
		}})
		extra := map[string]any{"include_confluence": false}
		want := []string{"ops"}
		if named {
			extra["projects"], want = []string{"ENG"}, []string{"eng", "eng-2", "eng-3"}
		}
		result := f.discoverUnread(t, extra)
		described, _ := sent(result)
		assert.Equal(t, want, described)
		assert.Empty(t, result.NotRead)
	}
}

// A token that ran out is refused everything, which says nothing about the pages.
func TestALoginThatStopsWorkingKeepsThePages(t *testing.T) {
	f := newFake(t)
	f.refuse(func(r *http.Request) bool {
		return strings.Contains(r.URL.Path, "/wiki/api/v2/") && (strings.HasSuffix(r.URL.Path, "/restriction-state") || r.URL.Query().Get("limit") == "1")
	})
	result := f.discoverUnread(t, onlyConfluence)
	described, named := sent(result)
	assert.Equal(t, []string{"eng"}, described)
	assert.Empty(t, named)
	require.Len(t, result.NotRead, 1)
	assert.Equal(t, pageType, result.NotRead[0].Type)
}

func TestOnePageTheLoginMayNotAskAboutIsLeftOutAlone(t *testing.T) {
	f := newFake(t)
	f.refuse(func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, "/p-run/restriction-state") })
	result := f.discoverUnread(t, onlyConfluence)
	described, _ := sent(result)
	assert.Equal(t, []string{"eng", "p-folder", "p-home"}, described)
	assert.Empty(t, result.NotRead)
}

// With another project's issues unread Marmot keeps issues it does not find, unless they were in a project the run read, so the private project is named.
func TestAPrivateProjectIsNamedWhenIssuesOfAnotherAreUnread(t *testing.T) {
	f := newFake(t)
	f.answer(func(r *http.Request) bool { return r.URL.Path == "/rest/api/3/project/search" }, map[string]any{"isLast": true, "values": []any{
		map[string]any{"id": "1", "key": "ENG", "name": "Engineering", "isPrivate": true}, map[string]any{"id": "2", "key": "OPS", "name": "Operations"},
	}})
	f.refuse(func(r *http.Request) bool { return r.URL.Path == "/rest/api/3/search/jql" })
	described, named := sent(f.discoverUnread(t, map[string]any{"include_confluence": false}))
	assert.Equal(t, []string{"ops"}, described)
	assert.Equal(t, []string{"eng"}, named)
}

// Failures here and there are no outage, so the pages after them are still asked about.
func TestFailuresSpreadOverARunDoNotEndTheReading(t *testing.T) {
	f := newFake(t)
	var pages []any
	for i := range 200 {
		pages = append(pages, map[string]any{"id": fmt.Sprintf("q%03d", i), "title": "Page", "parentType": ""})
	}
	f.answer(func(r *http.Request) bool { return r.URL.Path == "/wiki/api/v2/spaces/s1/pages" }, map[string]any{"results": pages, "_links": map[string]any{}})
	f.states = map[string]string{"pages/q190": "VIEW_RESTRICTED"}
	bad := []string{"/q010/", "/q030/", "/q050/", "/q070/", "/q090/", "/q110/"}
	next := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if slices.ContainsFunc(bad, func(b string) bool { return strings.Contains(r.URL.Path, b) }) {
			http.Error(w, "{}", http.StatusBadGateway)
			return
		}
		next.ServeHTTP(w, r)
	})
	described, named := sent(f.discoverUnread(t, map[string]any{"include_jira": false}))
	assert.Equal(t, []string{"q190"}, named)
	assert.Len(t, described, 1+200-1-len(bad), "the space and every page but the limited one and those that failed")
}

func TestTheKeyOfAParentThatIsLeftOutIsNotShown(t *testing.T) {
	for name, tc := range map[string]struct {
		parent   string
		projects []any
		shown    bool
	}{
		"limited": {"OPS-7", nil, false}, "in a private project": {"HR-1", nil, false}, "open": {"OPS-8", nil, true}, "not read": {"OPS-9", nil, true},
		"in a private project not named": {"HR-1", []any{"ENG"}, false}, "in a private project that is named": {"HR-1", []any{"ENG", "HR"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.answer(func(r *http.Request) bool { return r.URL.Path == "/rest/api/3/project/search" }, map[string]any{"isLast": true, "values": []any{
				map[string]any{"id": "1", "key": "ENG", "name": "Engineering"}, map[string]any{"id": "2", "key": "OPS", "name": "Operations"}, map[string]any{"id": "3", "key": "HR", "name": "People", "isPrivate": true},
			}})
			issues := func(project string, list ...any) {
				f.answer(func(r *http.Request) bool {
					return r.URL.Path == "/rest/api/3/search/jql" && strings.Contains(r.URL.Query().Get("jql"), `"`+project+`"`)
				}, map[string]any{"isLast": true, "issues": list})
			}
			// The parent's project is read after the issue's.
			issues("ENG", map[string]any{"key": "ENG-8", "fields": map[string]any{"summary": "Child", "parent": map[string]any{"key": tc.parent}}})
			issues("OPS", map[string]any{"key": "OPS-7", "fields": map[string]any{"security": map[string]any{"id": "1"}}}, map[string]any{"key": "OPS-8", "fields": map[string]any{"summary": "Open"}})
			issues("HR")
			result := f.discoverUnread(t, map[string]any{"include_confluence": false, "projects": tc.projects})
			seen := false
			for _, a := range result.Assets {
				if a.Metadata["key"] == "ENG-8" {
					seen = true
					assert.Equal(t, tc.shown, a.Metadata["parent"] == tc.parent)
				}
			}
			assert.True(t, seen)
		})
	}
}
