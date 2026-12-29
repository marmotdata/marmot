package atlassian

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

var level = map[string]any{"security": map[string]any{"id": "10001", "name": "Managers"}}

// sameRefusal checks that something only some may see is refused in the words for something that is not there.
func sameRefusal(t *testing.T, limited, absent error, limitedID, absentID string) {
	t.Helper()
	require.Error(t, limited)
	require.Error(t, absent)
	assert.Equal(t, codes.NotFound, code(limited))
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
			_, absent := execute(t, f, nil, request(toolGetIssue, map[string]any{"issue_key": "ENG-404"}))
			sameRefusal(t, limited, absent, key, "ENG-404")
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
				assert.Equal(t, codes.NotFound, code(err), tool)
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
	assert.Len(t, f.queries, 2)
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
