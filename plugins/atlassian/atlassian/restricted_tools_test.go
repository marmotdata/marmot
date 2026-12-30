package atlassian

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

var level = map[string]any{"security": map[string]any{"id": "10001", "name": "Managers"}}

// sameRefusal checks that something only some may see is refused in the words for something that is not there.
func sameRefusal(t *testing.T, limited, absent error, limitedID, absentID string) {
	t.Helper()
	sameRefusalAs(t, codes.NotFound, limited, absent, limitedID, absentID)
}

func sameRefusalAs(t *testing.T, want codes.Code, limited, absent error, limitedID, absentID string) {
	t.Helper()
	require.Error(t, limited)
	require.Error(t, absent)
	if want == codes.NotFound {
		assert.ErrorContains(t, limited, "the connection may lack a permission")
		assert.ErrorContains(t, limited, "Marmot also leaves out what only some people may see")
	}
	assert.Equal(t, want, code(limited))
	assert.Equal(t, code(absent), code(limited))
	assert.Equal(t, strings.ReplaceAll(absent.Error(), absentID, "X"), strings.ReplaceAll(limited.Error(), limitedID, "X"))
}

func TestToolsAnswerForALimitedIssueAsForNone(t *testing.T) {
	for name, limit := range map[string]map[string]any{
		"a security level":   level,
		"roles":              {"issuerestriction": map[string]any{"issuerestrictions": map[string]any{"projectrole": []any{map[string]any{"id": "10002"}}}}},
		"a shape not known":  {"issuerestriction": []any{"10002"}},
		"in another project": level,
	} {
		t.Run(name, func(t *testing.T) {
			f := newToolFake(t)
			key := "ENG-2"
			if name == "in another project" {
				key = "SEC-1"
			}
			f.issues[key].Fields = limit
			_, limited := execute(t, f, nil, request(toolGetIssue, map[string]any{"issue_key": key}))
			none, want := "ENG-404", codes.NotFound
			if key == "SEC-1" {
				none, want = "SEC-404", codes.PermissionDenied
			}
			_, absent := execute(t, f, nil, request(toolGetIssue, map[string]any{"issue_key": none}))
			sameRefusalAs(t, want, limited, absent, key, none)
			for tool, params := range map[string]map[string]any{
				toolAddComment:      {"issue_key": key, "text": "x"},
				toolTransitionIssue: {"issue_key": key, "to_status": "In Progress"},
				toolAssignIssue:     {"issue_key": key, "account_id": "acc-linus"},
				toolAddLabel:        {"issue_key": key, "label": "x"},
				toolRemoveLabel:     {"issue_key": key, "label": "x"},
				toolDeleteIssue:     {"issue_key": key},
				toolLinkIssues:      {"from_issue": "ENG-1", "to_issue": key, "link_type": "Blocks"},
				toolCreateIssue:     {"project_key": "ENG", "issue_type": "Bug", "summary": "x", "parent_key": key},
			} {
				_, err := plan(t, f, nil, request(tool, params))
				assert.Equal(t, want, code(err), tool)
			}
		})
	}
}

func TestALinkToALimitedIssueIsNotNamed(t *testing.T) {
	f := newToolFake(t)
	f.links["901"] = &fakeLink{ID: "901", Type: "Blocks", Outward: "ENG-1", Inward: "ENG-2"}
	f.issues["ENG-2"].Fields = level
	_, limited := plan(t, f, nil, request(toolUnlinkIssues, map[string]any{"link_id": "901"}))
	_, absent := plan(t, f, nil, request(toolUnlinkIssues, map[string]any{"link_id": "999"}))
	sameRefusal(t, limited, absent, "901", "999")
}

func TestGetIssueLeavesOutTheParentAndCommentsOfSome(t *testing.T) {
	f := newToolFake(t)
	f.issues["HID-1"] = &fakeIssue{Key: "HID-1", Project: "HID", Summary: "Hidden", Type: "Epic", Status: statusToDo}
	f.comments = []any{
		map[string]any{"id": "c-3", "body": textToADF("For managers", ""), "visibility": map[string]any{"type": "role", "value": "Managers"}},
		map[string]any{"id": "c-2", "body": textToADF("For all", "")},
	}
	read := func() string {
		res, err := execute(t, f, nil, request(toolGetIssue, map[string]any{"issue_key": "ENG-1", "comments": 1}))
		require.NoError(t, err)
		return string(res.Output)
	}
	out := read()
	assert.NotContains(t, out, "For managers")
	assert.Contains(t, out, "For all", "another comment takes its place, so that one is missing cannot be told")

	f.issues["ENG-1"].Fields = map[string]any{"parent": map[string]any{"key": "ENG-2"}}
	assert.Contains(t, read(), `"parent":"ENG-2"`)
	f.issues["ENG-2"].Fields = level
	assert.NotContains(t, read(), "ENG-2")
	f.issues["ENG-1"].Fields = map[string]any{"parent": map[string]any{"key": "HID-1"}}
	assert.NotContains(t, read(), "HID-1", "a private project's issue")
	f.issues["ENG-1"].Fields = map[string]any{"parent": map[string]any{"key": "ENG-404"}}
	assert.NotContains(t, read(), "ENG-404", "one that cannot be read")
}

func TestSearchIssuesFillsUpInPlaceOfLimitedOnes(t *testing.T) {
	f := newToolFake(t)
	hidden := searchHit("ENG-7", "", "To Do")
	hidden["fields"].(map[string]any)["security"] = level["security"]
	f.searchIssues = []map[string]any{hidden, searchHit("ENG-8", "", "To Do"), searchHit("ENG-9", "", "To Do")}
	res, err := execute(t, f, nil, request(toolSearchIssues, map[string]any{"jql": "text ~ x", "limit": 1}))
	require.NoError(t, err)
	assert.NotContains(t, string(res.Output), "ENG-7")
	assert.Contains(t, string(res.Output), "ENG-8")
	assert.NotContains(t, string(res.Output), "ENG-9")
	assert.Len(t, f.queries, 1, "a page of hits holds more than were asked for")
}

func contentHit(kind, id, title string) map[string]any {
	return map[string]any{"title": title, "excerpt": "about " + title, "content": map[string]any{"id": id, "type": kind, "space": map[string]any{"key": "ENG", "id": 1001}, "container": map[string]any{"id": 1001, "key": "ENG"}}}
}

func on(hit map[string]any, kind, id string) map[string]any {
	hit["content"].(map[string]any)["container"] = map[string]any{"id": id, "type": kind}
	return hit
}

func TestSearchPagesLeavesOutWhatOnlySomeMayView(t *testing.T) {
	f := newToolFake(t)
	for _, id := range []string{"7010", "7011", "7012"} {
		f.pages[id] = &fakePage{ID: id, SpaceID: "1001", Title: id, Status: "current"}
	}
	f.parents = map[string][2]string{"7011": {"page", "7010"}, "7012": {"folder", "6000"}}
	f.states = map[string]string{"pages/7010": "VIEW_RESTRICTED", "folders/6000": "VIEW_RESTRICTED", "blogposts/7021": "VIEW_RESTRICTED"}
	f.pageHits = []any{
		contentHit("page", "7010", "Pay"), contentHit("page", "7011", "Below pay"), contentHit("page", "7012", "In a folder"),
		contentHit("page", "7099", "Not listed"), contentHit("blogpost", "7021", "Private post"), contentHit("something", "7030", "Unknown kind"),
		on(contentHit("attachment", "7040", "pay.xlsx"), "page", "7010"), on(contentHit("comment", "7041", "Remark on pay"), "page", "7011"),
		on(contentHit("attachment", "7042", "runbook.pdf"), "page", "7001"), contentHit("blogpost", "7020", "Open post"), contentHit("page", "7001", "Runbook"),
	}
	search := func(limit int) []string {
		res, err := execute(t, f, nil, request(toolSearchPages, map[string]any{"cql": "text ~ x", "limit": limit}))
		require.NoError(t, err)
		var out struct{ Results []struct{ Title string } }
		require.NoError(t, json.Unmarshal(res.Output, &out))
		var titles []string
		for _, r := range out.Results {
			titles = append(titles, r.Title)
		}
		return titles
	}
	assert.Equal(t, []string{"runbook.pdf", "Open post", "Runbook"}, search(25))
	assert.Equal(t, []string{"runbook.pdf", "Open post", "Runbook"}, search(5), "later hits take the place of those left out")

	f.down = true
	_, err := execute(t, f, nil, request(toolSearchPages, map[string]any{"cql": "text ~ x"}))
	require.Error(t, err, "who may view the pages could not be told")
	assert.NotContains(t, err.Error(), "7001")
}

func TestDraftToolsDoNotTellOfPagesOnlySomeMayView(t *testing.T) {
	f := newToolFake(t)
	f.states = map[string]string{"pages/7001": "VIEW_RESTRICTED"}
	update := func(id string) error {
		_, err := plan(t, f, nil, request(toolUpdateDraft, map[string]any{"page_id": id, "title": "x", "body": "y"}))
		return err
	}
	sameRefusal(t, update("7001"), update("404"), "7001", "404")
	sameRefusal(t, update("7002"), update("404"), "7002", "404")

	under := func(id string) error {
		_, err := plan(t, f, nil, request(toolCreateDraft, map[string]any{"space_key": "ENG", "title": "x", "body": "y", "parent_id": id}))
		return err
	}
	sameRefusal(t, under("7001"), under("404"), "7001", "404")
	_, err := plan(t, f, nil, request(toolCreateDraft, map[string]any{"space_key": "ENG", "title": "Runbook", "body": "y"}))
	assert.NoError(t, err, "a refusal would tell that a page has the title")
}

func TestTriggersLeaveOutLimitedIssues(t *testing.T) {
	f := newToolFake(t)
	hidden := searchHit("ENG-5", "2026-12-01T10:05:00.000+0000", "To Do", statusChange("501", "2026-12-01T10:07:00.000+0000", "To Do", "Done"))
	hidden["fields"].(map[string]any)["security"] = level["security"]
	f.searchIssues = []map[string]any{hidden, searchHit("ENG-6", "2026-12-01T10:06:00.000+0000", "To Do", statusChange("502", "2026-12-01T10:07:00.000+0000", "To Do", "Done"))}
	for _, trigger := range []string{triggerIssueCreated, triggerIssueTransitioned} {
		got, _ := watch(t, f, trigger, map[string]any{"projects": []any{"ENG"}})
		require.Len(t, got, 1, trigger)
		assert.Equal(t, "ENG-6", got[0].Target.Name)
	}
}

func limitedHit(key string) map[string]any {
	h := searchHit(key, "", "To Do")
	h["fields"].(map[string]any)["security"] = level["security"]
	return h
}

// With pages as long as the limit, four hidden hits leave room for the open one behind them and five do not.
func TestASearchDoesNotTellHowManyHiddenHitsThereAre(t *testing.T) {
	issues := func(hidden int) string {
		f := newToolFake(t)
		for i := range hidden {
			f.searchIssues = append(f.searchIssues, limitedHit(fmt.Sprintf("ENG-%d", 20+i)))
		}
		f.searchIssues = append(f.searchIssues, searchHit("ENG-7", "", "To Do"))
		res, err := execute(t, f, nil, request(toolSearchIssues, map[string]any{"jql": "text ~ x", "limit": 1}))
		require.NoError(t, err)
		return strings.ReplaceAll(string(res.Output), f.srv.URL, "")
	}
	assert.Contains(t, issues(4), "ENG-7")
	assert.Equal(t, issues(4), issues(5))

	pages := func(hidden int) string {
		f := newToolFake(t)
		f.states = map[string]string{}
		for i := range hidden {
			id := fmt.Sprint(7010 + i)
			f.pages[id] = &fakePage{ID: id, SpaceID: "1001", Title: id, Status: "current"}
			f.states["pages/"+id] = "VIEW_RESTRICTED"
			f.pageHits = append(f.pageHits, contentHit("page", id, "Pay"))
		}
		f.pageHits = append(f.pageHits, contentHit("page", "7001", "Runbook"))
		res, err := execute(t, f, nil, request(toolSearchPages, map[string]any{"cql": "text ~ x", "limit": 1}))
		require.NoError(t, err)
		return strings.ReplaceAll(string(res.Output), f.srv.URL, "")
	}
	assert.Contains(t, pages(4), "Runbook")
	assert.Equal(t, pages(4), pages(5))
}

func TestARefusalGoesByTheKeyTheCallerGave(t *testing.T) {
	f := newToolFake(t)
	moved := &fakeIssue{Key: "HID-1", Project: "HID", Summary: "Hidden", Type: "Task", Status: statusToDo}
	f.issues["ENG-3"], f.issues["HID-1"] = moved, moved
	f.links["901"] = &fakeLink{ID: "901", Type: "Blocks", Outward: "ENG-1", Inward: "HID-1"}
	get := func(key string) error {
		_, err := execute(t, f, nil, request(toolGetIssue, map[string]any{"issue_key": key}))
		return err
	}
	sameRefusal(t, get("ENG-3"), get("ENG-404"), "ENG-3", "ENG-404")
	sameRefusalAs(t, codes.PermissionDenied, get("HID-1"), get("HID-404"), "HID-1", "HID-404")
	unlink := func(id string) error {
		_, err := plan(t, f, nil, request(toolUnlinkIssues, map[string]any{"link_id": id}))
		return err
	}
	sameRefusal(t, unlink("901"), unlink("999"), "901", "999")
}

func TestDraftToolsTellNothingOfAPageInAnotherSpace(t *testing.T) {
	f := newToolFake(t)
	f.pages["8001"] = &fakePage{ID: "8001", SpaceID: "1002", Title: "Elsewhere", Status: "current"}
	update := func(id string) error {
		_, err := plan(t, f, nil, request(toolUpdateDraft, map[string]any{"page_id": id, "title": "x", "body": "y"}))
		return err
	}
	assert.Equal(t, codes.PermissionDenied, code(update("8001")), "what state the page is in is not said")
	assert.NotContains(t, update("8001").Error(), "SEC")
	f.states = map[string]string{"pages/8001": "VIEW_RESTRICTED"}
	sameRefusal(t, update("8001"), update("404"), "8001", "404")
}

func TestOnlyTheRunThatCreatedALimitedIssueMayTakeItBack(t *testing.T) {
	f := newToolFake(t)
	undo := run(t, f, request(toolCreateIssue, map[string]any{"project_key": "ENG", "issue_type": "Bug", "summary": "Late orders"})).Undo
	key := undo.Params["issue_key"].(string)
	f.issues[key].Fields = level
	other := request(toolDeleteIssue, undo.Params)
	other.Origin = "task_run:ffffffff-5d2b-4d8e-9a43-0c7f1d2b3a10"
	_, err := plan(t, f, nil, other)
	assert.Equal(t, codes.NotFound, code(err))
	_, err = plan(t, f, nil, request(toolAddLabel, map[string]any{"issue_key": key, "label": "x"}))
	assert.Equal(t, codes.NotFound, code(err), "only what finishes or takes back the run's own issue")
	for tool, params := range map[string]map[string]any{toolAddComment: {"text": "x"}, toolTransitionIssue: {"to_status": "In Progress"}} {
		params["issue_key"] = key
		theirs := request(tool, params)
		theirs.Origin = other.Origin
		_, err = plan(t, f, nil, theirs)
		assert.Equal(t, codes.NotFound, code(err), tool)
		_, err = plan(t, f, nil, request(tool, params))
		assert.NoError(t, err, tool)
	}
	_, err = execute(t, f, nil, request(toolGetIssue, map[string]any{"issue_key": key}))
	assert.Equal(t, codes.NotFound, code(err))
	run(t, f, request(undo.Tool, undo.Params))
	assert.NotContains(t, f.issues, key)
}

func TestARefusedDeleteDoesNotCountComments(t *testing.T) {
	refusal := func(comments, changes int) string {
		f := newToolFake(t)
		key := run(t, f, request(toolCreateIssue, map[string]any{"project_key": "ENG", "issue_type": "Bug", "summary": "x"})).Undo.Params["issue_key"].(string)
		f.issues[key].Comments, f.issues[key].Histories = comments, changes
		_, err := plan(t, f, nil, request(toolDeleteIssue, map[string]any{"issue_key": key}))
		require.Error(t, err)
		return err.Error()
	}
	assert.Equal(t, refusal(0, 1), refusal(3, 1))
}

// treeOfHits makes a search find n pages, each at the bottom of a tree of its own.
func treeOfHits(f *toolFake, n, above int) {
	f.pages["7000"] = &fakePage{ID: "7000", SpaceID: "1001", Title: "Home", Status: "current"}
	for i := range n {
		parent := "7000"
		for d := range above + 1 {
			id := fmt.Sprint(20000 + 10*i + d)
			f.pages[id] = &fakePage{ID: id, SpaceID: "1001", Title: id, Status: "current", ParentID: parent}
			parent = id
		}
		f.pageHits = append(f.pageHits, contentHit("page", parent, "Hit "+parent))
	}
}

type found struct {
	Results []struct{ ID string }
}

func searchFor(t *testing.T, f *toolFake, limit int) (found, []string) {
	t.Helper()
	res, err := execute(t, f, nil, request(toolSearchPages, map[string]any{"cql": "text ~ x", "limit": limit}))
	require.NoError(t, err)
	var out found
	require.NoError(t, json.Unmarshal(res.Output, &out))
	return out, res.Warnings
}

func TestAPageSearchMakesFewRequestsAFewAtATime(t *testing.T) {
	f := newToolFake(t)
	treeOfHits(f, 100, 2)
	var mu sync.Mutex
	calls, now, most := 0, 0, 0
	next := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		now++
		most = max(most, now)
		mu.Unlock()
		time.Sleep(2 * time.Millisecond)
		next.ServeHTTP(w, r)
		mu.Lock()
		now--
		mu.Unlock()
	})
	out, warnings := searchFor(t, f, 10)
	assert.Len(t, out.Results, 10)
	assert.Empty(t, warnings)
	// The search, a list of pages for each of the four levels, and one request for each of the 31 pages in them.
	assert.LessOrEqual(t, calls, 1+4+31)
	assert.LessOrEqual(t, most, 4)
}

func TestAPageSearchStopsAtItsBoundAndSaysSo(t *testing.T) {
	f := newToolFake(t)
	treeOfHits(f, 200, 0)
	f.states = map[string]string{}
	for id := range f.pages {
		if strings.HasPrefix(id, "2") {
			f.states["pages/"+id] = "VIEW_RESTRICTED"
		}
	}
	out, warnings := searchFor(t, f, 5)
	assert.Empty(t, out.Results)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "stopped early")

	f = newToolFake(t)
	for i := range 700 {
		is := limitedHit(fmt.Sprintf("ENG-%d", 20+i))
		f.searchIssues = append(f.searchIssues, is)
	}
	res, err := execute(t, f, nil, request(toolSearchIssues, map[string]any{"jql": "text ~ x"}))
	require.NoError(t, err)
	require.Len(t, res.Warnings, 1)
	assert.Contains(t, res.Warnings[0], "stopped early")
}

func TestALookupThatFailsLeavesOutItsHitOnly(t *testing.T) {
	f := newToolFake(t)
	treeOfHits(f, 5, 0)
	next := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/wiki/api/v2/pages/20020/restriction-state" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		next.ServeHTTP(w, r)
	})
	out, warnings := searchFor(t, f, 10)
	assert.Len(t, out.Results, 4)
	assert.Empty(t, warnings, "the answer does not tell of the match that is left out")
}

func TestASearchThatIsRefusedEverythingSaysSoSoon(t *testing.T) {
	f := newToolFake(t)
	treeOfHits(f, 100, 0)
	calls := 0
	var mu sync.Mutex
	next := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/wiki/api/v2/") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
	out, warnings := searchFor(t, f, 10)
	assert.Empty(t, out.Results)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "it needs read:database:confluence, read:folder:confluence, read:page:confluence, read:space:confluence and read:whiteboard:confluence.")
	assert.Less(t, calls, 25)
}

func TestASearchDoesNotTellOfAPageInAFolderItMayNotRead(t *testing.T) {
	f := newToolFake(t)
	f.pages["7010"] = &fakePage{ID: "7010", SpaceID: "1001", Title: "In a folder", Status: "current"}
	f.parents = map[string][2]string{"7010": {"folder", "6000"}}
	f.pageHits = []any{contentHit("page", "7010", "In a folder"), contentHit("page", "7001", "Runbook")}
	next := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/wiki/api/v2/folders/"):
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/wiki/api/v2/spaces" && r.URL.Query().Get("limit") == "1":
			_, _ = w.Write([]byte(`{"results":[]}`))
		default:
			next.ServeHTTP(w, r)
		}
	})
	out, warnings := searchFor(t, f, 10)
	assert.Len(t, out.Results, 1)
	assert.Empty(t, warnings)

	f.pageHits = f.pageHits[:1]
	out, warnings = searchFor(t, f, 10)
	assert.Empty(t, out.Results)
	f.pageHits = []any{}
	none, told := searchFor(t, f, 10)
	assert.Equal(t, none, out)
	assert.Equal(t, told, warnings, "a search that matches only that page is answered as one that matches nothing")
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "it needs read:folder:confluence.")
}

func TestASearchSaysThatTheTokenMayNotReadRestrictions(t *testing.T) {
	f := newToolFake(t)
	next := f.srv.Config.Handler
	refuse := true
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case refuse && strings.HasSuffix(r.URL.Path, "/restriction-state"):
			w.WriteHeader(http.StatusForbidden)
		case r.URL.Path == "/wiki/api/v2/spaces" && r.URL.Query().Get("limit") == "1":
			_, _ = w.Write([]byte(`{"results":[]}`))
		default:
			next.ServeHTTP(w, r)
		}
	})
	search := func() []string {
		res, err := execute(t, f, nil, request(toolSearchPages, map[string]any{"cql": "text ~ x"}))
		require.NoError(t, err)
		return res.Warnings
	}
	require.Len(t, search(), 1)
	assert.Contains(t, search()[0], "read:page:confluence")
	matched := search()
	f.pageHits = []any{}
	assert.Equal(t, matched, search(), "a missing permission is told whether something matched or not")
	f.pageHits = []any{contentHit("page", "7001", "Runbook")}
	refuse = false
	f.states = map[string]string{"pages/7001": "VIEW_RESTRICTED"}
	assert.Empty(t, search(), "a search that finds only hidden pages says nothing of them")
}

// The same query with limit 1 and 10 agrees, with more hidden hits first than the smaller limit takes.
func TestSearchLimitsAgreeWithHiddenHitsFirst(t *testing.T) {
	f := newToolFake(t)
	f.states, f.pageHits = map[string]string{}, nil
	for i := range 5 {
		f.searchIssues = append(f.searchIssues, limitedHit(fmt.Sprintf("ENG-%d", 20+i)))
		id := fmt.Sprint(7010 + i)
		f.pages[id] = &fakePage{ID: id, SpaceID: "1001", Title: id, Status: "current"}
		f.states["pages/"+id] = "VIEW_RESTRICTED"
		f.pageHits = append(f.pageHits, contentHit("page", id, "Pay"))
	}
	f.searchIssues = append(f.searchIssues, searchHit("ENG-7", "", "To Do"))
	f.pageHits = append(f.pageHits, contentHit("page", "7001", "Runbook"))
	for tool, query := range map[string]string{toolSearchIssues: "jql", toolSearchPages: "cql"} {
		search := func(limit int) string {
			res, err := execute(t, f, nil, request(tool, map[string]any{query: "text ~ x", "limit": limit}))
			require.NoError(t, err)
			assert.Empty(t, res.Warnings)
			return string(res.Output)
		}
		assert.Equal(t, search(10), search(1), tool)
		assert.Contains(t, search(1), map[string]string{toolSearchIssues: "ENG-7", toolSearchPages: "Runbook"}[tool])
	}
}

// refuseContent makes Confluence refuse the paths that lack a scope, while the login itself stays good.
func refuseContent(f *toolFake, kinds ...string) {
	next := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, kind := range kinds {
			if strings.HasPrefix(r.URL.Path, "/wiki/api/v2/"+kind+"/") {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		if r.URL.Path == "/wiki/api/v2/spaces" && r.URL.Query().Get("limit") == "1" {
			_, _ = w.Write([]byte(`{"results":[]}`))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func TestADraftUnderAPageInAFolderNamesTheScopeForFolders(t *testing.T) {
	f := newToolFake(t)
	f.pages["7010"] = &fakePage{ID: "7010", SpaceID: "1001", Title: "In a folder", Status: "current"}
	f.parents = map[string][2]string{"7010": {"folder", "6000"}}
	f.states = map[string]string{"pages/7001": "VIEW_RESTRICTED"}
	under := func(id string) error {
		_, err := plan(t, f, nil, request(toolCreateDraft, map[string]any{"space_key": "ENG", "title": "x", "body": "y", "parent_id": id}))
		return err
	}
	require.NoError(t, under("7010"))
	assert.ErrorContains(t, under("404"), "it needs read:page:confluence.")

	refuseContent(f, "folders")
	assert.ErrorContains(t, under("7010"), "it needs read:folder:confluence.")
	sameRefusal(t, under("7010"), under("404"), "7010", "404")
	sameRefusal(t, under("7001"), under("404"), "7001", "404")
}

func TestASearchListsTheScopesItLacks(t *testing.T) {
	f := newToolFake(t)
	f.pageHits = []any{}
	refuseContent(f, "folders", "whiteboards", "databases")
	_, warnings := searchFor(t, f, 10)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0], "it needs read:database:confluence, read:folder:confluence and read:whiteboard:confluence.")
}
