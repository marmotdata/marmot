package sharepoint

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

const (
	reports  = "01FOLDER0001"
	readmeID = "01FILE000001"
	summary  = "01FILE000002"
	pageFile = "01PAGEFILE01"
)

// tree lists the Finance library and the site's pages with Graph's marks on what has permissions of its own.
func (f *fake) tree(own ...string) {
	mark := func(id string) string {
		for _, o := range own {
			if o == id {
				return `,"shared":{}`
			}
		}
		return ""
	}
	root := `{"id":"01ROOT","name":"root","root":{},"shared":{}}`
	link := `,"@odata.deltaLink":"{{base}}/drives/x/root/delta?token=d"}`
	f.on("GET /drives/"+testDrive+deltaQuery, 200, strings.TrimSuffix(value(root,
		`{"id":"`+reports+`","name":"Reports","parentReference":{"id":"01ROOT"}`+mark(reports)+`}`,
		`{"id":"`+readmeID+`","name":"README.md","parentReference":{"id":"01ROOT"}`+mark(readmeID)+`}`,
		`{"id":"`+summary+`","name":"q4-summary.docx","parentReference":{"id":"`+reports+`"}`+mark(summary)+`}`), "}")+link)
	f.on("GET /drives/"+pagesDrive+deltaQuery, 200, strings.TrimSuffix(value(root,
		`{"id":"`+pageFile+`","name":"Data-glossary.aspx","parentReference":{"id":"01ROOT"}`+mark(pageFile)+`}`), "}")+link)
}

func (f *fake) grant(drive, item string, grants ...string) {
	f.on("GET /drives/"+drive+"/items/"+item+itemPerms, 200, value(grants...))
}

func financeConfig(extra map[string]any) pluginsdk.RawConfig {
	c := secretConfig(map[string]any{"sites": []any{testSite}})
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func financeSite(t *testing.T) *fake {
	f := newFake(t)
	f.tenant()
	f.on("GET /sites/"+testSite, 200, `{"id":"`+testSite+`","displayName":"Finance","webUrl":"https://contoso.sharepoint.com/sites/Finance"}`)
	return f
}

func TestWhatOnlySomeMaySeeIsLeftOut(t *testing.T) {
	all := []string{siteMRN, libraryMRN, folderMRN, readmeMRN, docxMRN, listMRN, pageMRN}
	everyone := []string{ownersGrant, membersGrant, visitorsGrant}
	for name, tc := range map[string]struct {
		own  []string
		set  func(f *fake)
		gone []string
		// unmarked is what goes when Graph does not mark what has permissions of its own.
		unmarked []string
	}{
		"nothing": {},
		"a folder and what is in it": {own: []string{reports}, set: func(f *fake) { f.grant(testDrive, reports, ownersGrant, membersGrant) },
			gone: []string{folderMRN, docxMRN}},
		"a file one person sees": {own: []string{readmeID}, set: func(f *fake) { f.grant(testDrive, readmeID, ownersGrant, paulaGrant) },
			gone: []string{readmeMRN}},
		"a file others need a link for": {own: []string{readmeID}, set: func(f *fake) { f.grant(testDrive, readmeID, ownersGrant, membersGrant, orgLink) },
			gone: []string{readmeMRN}},
		"a file with an app's grant alone": {own: []string{readmeID}, set: func(f *fake) { f.grant(testDrive, readmeID, appGrant) }},
		"a file Graph does not tell of": {own: []string{readmeID}, set: func(f *fake) {
			f.on("GET /drives/"+testDrive+"/items/"+readmeID+itemPerms, 403, `{"error":{"code":"accessDenied"}}`)
		}},
		"a library": {set: func(f *fake) { f.grant(testDrive, "root", ownersGrant, membersGrant) },
			gone: []string{libraryMRN, folderMRN, readmeMRN, docxMRN}, unmarked: []string{libraryMRN, folderMRN, readmeMRN, docxMRN}},
		"the pages": {set: func(f *fake) { f.grant(pagesDrive, "root", ownersGrant) }, gone: []string{pageMRN}, unmarked: []string{pageMRN}},
		"a page":    {own: []string{pageFile}, set: func(f *fake) { f.grant(pagesDrive, pageFile, ownersGrant, paulaGrant) }, gone: []string{pageMRN}},
		"a list": {set: func(f *fake) {
			f.on("GET /sites/"+testSite+"/lists/"+testList+itemPerms, 200, value(ownersGrant, paulaGrant))
		}, gone: []string{listMRN}, unmarked: []string{listMRN}},
		"a list Graph tells only the apps of": {set: func(f *fake) {
			f.on("GET /sites/"+testSite+"/lists/"+testList+itemPerms, 200, value(appGrant))
		}},
		"a file shared with one more person": {own: []string{readmeID}, set: func(f *fake) {
			f.grant(testDrive, readmeID, append([]string{paulaGrant, orgLink}, everyone...)...)
		}},
		"a file open below a folder that is not": {own: []string{reports, summary}, set: func(f *fake) {
			f.grant(testDrive, reports, ownersGrant)
			f.grant(testDrive, summary, everyone...)
		}, gone: []string{folderMRN}},
		"a file open in a library that is not": {own: []string{readmeID}, set: func(f *fake) {
			f.grant(testDrive, "root", ownersGrant)
			f.grant(testDrive, readmeID, everyone...)
		}, gone: []string{libraryMRN, folderMRN, docxMRN}, unmarked: []string{libraryMRN, folderMRN, readmeMRN, docxMRN}},
		"a library open to more than the site": {set: func(f *fake) {
			f.grant(testDrive, "root", append([]string{paulaGrant}, everyone...)...)
			f.on("GET /sites/"+testSite+"/drives", 200, value(`{"id":"`+testDrive+`","name":"Documents","driveType":"documentLibrary"}`, `{"id":"b!Other","name":"Other","driveType":"documentLibrary"}`))
			f.on("GET /drives/b!Other/items/root/children?$top=200", 200, value())
		}},
	} {
		for _, marked := range []bool{true, false} {
			t.Run(name+map[bool]string{true: ", marked", false: ", not marked"}[marked], func(t *testing.T) {
				f := financeSite(t)
				f.tree(tc.own...)
				if tc.set != nil {
					tc.set(f)
				}
				if !marked {
					for _, d := range []string{testDrive, pagesDrive} {
						f.on("GET /drives/"+d+deltaQuery, 200, strings.ReplaceAll(f.routes["GET /drives/"+d+deltaQuery].body, `,"shared":{}`, ""))
					}
					tc.gone = tc.unmarked
				}
				result, err := f.source().Discover(t.Context(), financeConfig(nil))
				require.NoError(t, err)
				got := byMRN(result)
				for _, mrn := range all {
					gone := false
					for _, g := range tc.gone {
						gone = gone || g == mrn
					}
					assert.Equal(t, !gone, got[mrn].MRN != nil, mrn)
				}
				for _, e := range result.Lineage {
					assert.Contains(t, got, e.Source)
					assert.Contains(t, got, e.Target)
				}
				for _, d := range result.Documentation {
					assert.Contains(t, got, d.MRN)
				}
				assert.Equal(t, got[pageMRN].MRN != nil, got[pageMRN].Metadata["text_closed_reason"] != nil, "the site's people are not everybody")
				assert.Empty(t, result.Statistics)
				for _, r := range f.requests {
					assert.False(t, !marked && strings.HasSuffix(r, itemPerms) && strings.Contains(r, "/items/01"), "%s: an item is only asked for when it has permissions of its own", r)
				}
				if marked {
					assert.Equal(t, "hierarchicalsharing", f.headers["GET /drives/"+testDrive+deltaQuery].Get("Prefer"))
				}
			})
		}
	}
}

func TestAPageForTheFewWhoSeeMostLibrariesStaysClosed(t *testing.T) {
	everyone, owners := []string{ownersGrant, membersGrant, visitorsGrant}, []string{ownersGrant}
	auditors := append([]string{strings.ReplaceAll(strings.ReplaceAll(membersGrant, "Members", "Auditors"), `"id":"5"`, `"id":"9"`)}, everyone...)
	for name, tc := range map[string]struct {
		page   []string
		others [3][]string
		// open tells for an app that sees only the sites that were shared with it.
		open bool
	}{
		"a page for owners, as most libraries are":           {page: owners, others: [3][]string{owners, owners, owners}},
		"a page for all where most libraries are not":        {page: everyone, others: [3][]string{owners, owners, owners}, open: true},
		"a page for all, and two libraries for a group more": {page: everyone, others: [3][]string{auditors, auditors, everyone}, open: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := financeSite(t)
			f.token = appToken(`{"roles":["Sites.Selected"]}`)
			f.tree(pageFile)
			f.grant(pagesDrive, pageFile, tc.page...)
			drives := []string{`{"id":"` + testDrive + `","name":"Documents","driveType":"documentLibrary"}`}
			for i, id := range []string{"b!One", "b!Two", "b!Three"} {
				drives = append(drives, `{"id":"`+id+`","name":"Other","driveType":"documentLibrary"}`)
				f.grant(id, "root", tc.others[i]...)
				f.on("GET /drives/"+id+"/items/root/children?$top=200", 200, value())
			}
			f.on("GET /sites/"+testSite+"/drives", 200, value(drives...))
			result, err := f.source().Discover(t.Context(), financeConfig(nil))
			require.NoError(t, err)
			page := byMRN(result)[pageMRN]
			require.NotNil(t, page.MRN)
			assert.Equal(t, tc.open, page.Metadata["text_closed_reason"] == nil)
			assert.Equal(t, tc.open, slices.Contains(result.Statistics, pluginsdk.Statistic{AssetMRN: pageMRN, MetricName: "marmot.text.open", Value: 1}))
		})
	}
}

func appToken(claims string) string {
	return "e30." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + ".x"
}

func TestAPageIsOpenOnlyWhereSharePointSaysSo(t *testing.T) {
	members := []string{ownersGrant, membersGrant, visitorsGrant}
	everyone := append([]string{everyoneGrant}, members...)
	refuse := func(f *fake) {
		for _, d := range []string{testDrive, pagesDrive} {
			f.on("GET /drives/"+d+"/items/root/permissions", 403, `{"error":{"code":"accessDenied"}}`)
		}
	}
	for name, tc := range map[string]struct {
		claims string
		set    func(f *fake)
		open   bool
	}{
		"for the site's people":          {},
		"for everyone, with its library": {set: func(f *fake) { f.grant(pagesDrive, "root", everyone...) }, open: true},
		"for everyone, by itself":        {set: func(f *fake) { f.tree(pageFile); f.grant(pagesDrive, pageFile, everyone...) }, open: true},
		"for a group named like everybody": {set: func(f *fake) {
			f.grant(pagesDrive, "root", append(members, strings.ReplaceAll(visitorsGrant, "Finance Visitors", "Everyone"))...)
		}},
		"on a site shared with the app":  {claims: `{"roles":["Sites.Selected","Channel.ReadBasic.All"]}`, open: true},
		"on one Graph does not tell of":  {claims: `{"roles":["Sites.Selected"]}`, set: refuse, open: true},
		"with a right to every site":     {claims: `{"roles":["Sites.Selected","Sites.Read.All"]}`},
		"with a right to every group":    {claims: `{"roles":["Sites.Selected","Group.Read.All"]}`},
		"for a person who signed in":     {claims: `{"roles":["Sites.Selected"],"scp":"Sites.Read.All"}`},
		"with a token that says nothing": {claims: `nothing`, set: refuse},
	} {
		t.Run(name, func(t *testing.T) {
			f := financeSite(t)
			f.tree()
			if tc.claims != "" {
				f.token = appToken(tc.claims)
			}
			if tc.set != nil {
				tc.set(f)
			}
			result, err := f.source().Discover(t.Context(), financeConfig(nil))
			require.NoError(t, err)
			page := byMRN(result)[pageMRN]
			require.NotNil(t, page.MRN)
			assert.Equal(t, tc.open, page.Metadata["text_closed_reason"] == nil)
			assert.Equal(t, tc.open, slices.Contains(result.Statistics, pluginsdk.Statistic{AssetMRN: pageMRN, MetricName: "marmot.text.open", Value: 1}))
		})
	}
}

func TestAnOpenFileDoesNotNameTheFolderItIsIn(t *testing.T) {
	f := financeSite(t)
	f.tree(reports, summary)
	f.grant(testDrive, reports, ownersGrant)
	f.grant(testDrive, summary, ownersGrant, membersGrant, visitorsGrant)
	result, err := f.source().Discover(t.Context(), financeConfig(nil))
	require.NoError(t, err)
	assert.Contains(t, edges(result), libraryMRN+" CONTAINS "+docxMRN)
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "Reports")
}

func TestIncludeLimitedTakesInEverythingAndAsksNothing(t *testing.T) {
	f := financeSite(t)
	f.tree(readmeID)
	f.grant(testDrive, readmeID, ownersGrant)
	result, err := f.source().Discover(t.Context(), financeConfig(map[string]any{"include_limited": true}))
	require.NoError(t, err)
	assert.Contains(t, byMRN(result), readmeMRN)
	for _, r := range f.requests {
		assert.NotContains(t, r, "permissions")
		assert.NotContains(t, r, "delta")
	}
}

func TestOnlyWhatHasPermissionsOfItsOwnIsAskedFor(t *testing.T) {
	f := financeSite(t)
	f.tree(reports)
	_, err := f.source().Discover(t.Context(), financeConfig(nil))
	require.NoError(t, err)
	var asked []string
	for _, r := range f.requests {
		if strings.HasSuffix(r, itemPerms) && strings.Contains(r, "/items/") {
			asked = append(asked, r)
		}
	}
	assert.ElementsMatch(t, []string{"GET /drives/" + testDrive + "/items/root/permissions", "GET /drives/" + pagesDrive + "/items/root/permissions", "GET /drives/" + testDrive + "/items/" + reports + "/permissions"}, asked)
}

func TestWhereGraphDoesNotTellARunGoesOnWithTextsClosed(t *testing.T) {
	for name, set := range map[string]func(f *fake, path string){
		"refused":  func(f *fake, path string) { f.on(path, 403, `{"error":{"code":"accessDenied"}}`) },
		"no owner": func(f *fake, path string) { f.on(path, 200, value(membersGrant)) },
		"apps":     func(f *fake, path string) { f.on(path, 200, value(appGrant)) },
	} {
		t.Run(name, func(t *testing.T) {
			f := financeSite(t)
			for _, d := range []string{testDrive, pagesDrive} {
				set(f, "GET /drives/"+d+"/items/root/permissions")
			}
			result, err := f.source().Discover(t.Context(), financeConfig(nil))
			require.NoError(t, err)
			got := byMRN(result)
			for _, mrn := range []string{siteMRN, libraryMRN, folderMRN, readmeMRN, docxMRN, listMRN, pageMRN} {
				assert.Contains(t, got, mrn)
			}
			assert.Contains(t, got[pageMRN].Metadata["text_closed_reason"], "include_limited")
			assert.Empty(t, result.Statistics)
			assert.Len(t, result.Documentation, 1)
			_, err = f.source().ExecuteTool(t.Context(), namedConfig(), toolReq(toolReadPage, map[string]any{"site_id": testSite, "page_id": testPage}))
			require.NoError(t, err, "a login that can't tell goes on reading as it did")

			// One that sees only what everyone may says so.
			result, err = f.source().Discover(t.Context(), financeConfig(map[string]any{"include_limited": true}))
			require.NoError(t, err)
			assert.Len(t, result.Statistics, 1)
			assert.NotContains(t, byMRN(result)[pageMRN].Metadata, "text_closed_reason")
		})
	}
}

func TestAnOutageIsNotALimit(t *testing.T) {
	for _, path := range []string{
		"/drives/" + testDrive + "/items/root/permissions", "/drives/" + testDrive + "/items/" + readmeID + "/permissions", "/drives/" + testDrive + deltaQuery,
		"/sites/" + testSite + "/lists/" + testList + "/permissions", "/sites/" + testSite + "/lists/" + testPagesList + "/drive",
	} {
		t.Run(path, func(t *testing.T) {
			f := financeSite(t)
			f.tree(readmeID)
			f.on("GET "+path, 500, `{"error":{"code":"generalException"}}`)
			_, err := f.source().Discover(t.Context(), financeConfig(nil))
			assert.ErrorContains(t, err, "500")
		})
	}
}

func TestAOneDriveIsItsOwnersAlone(t *testing.T) {
	const oneDrive = "b!AnaOneDrive"
	f := newFake(t)
	f.on("GET /drives/"+oneDrive, 200, `{"id":"`+oneDrive+`","name":"OneDrive","driveType":"business"}`)
	f.on("GET /drives/"+oneDrive+driveQuery, 200, `{"id":"`+oneDrive+`","driveType":"business"}`)
	f.on("GET /drives/"+oneDrive+"/items/root/children?$top=200", 200, value(`{"id":"01NOTES","name":"notes.md","file":{"mimeType":"text/markdown"}}`))
	f.on("GET /drives/"+oneDrive+"/items/01NOTES", 200, `{"id":"01NOTES","name":"notes.md","file":{"mimeType":"text/markdown"}}`)
	f.on("GET /drives/"+oneDrive+"/items/01NOTES/content", 200, "raw:notes")
	for include, want := range map[bool]int{false: 0, true: 2} {
		config := secretConfig(map[string]any{"drives": []any{oneDrive}, "include_limited": include})
		result, err := f.source().Discover(t.Context(), config)
		require.NoError(t, err)
		assert.Len(t, result.Assets, want)
		_, err = f.source().ExecuteTool(t.Context(), config, toolReq(toolReadFile, map[string]any{"drive_id": oneDrive, "item_id": "01NOTES"}))
		assert.Equal(t, include, err == nil)
	}
}

func TestToolsAnswerForWhatOnlySomeMaySeeAsForNone(t *testing.T) {
	f := newFake(t)
	f.tenant()
	f.readRoutes(testSite, testDrive, testTeam, testChannel)
	markdownFile(f, "e1")
	f.on("GET /drives/"+testDrive+"/items/"+readmeID, 200, `{"id":"`+readmeID+`","name":"README.md","eTag":"e1","file":{}}`)
	config := secretConfig(map[string]any{"sites": []any{testSite}, "tools": map[string]any{"libraries": []any{testDrive}}})
	file := func(id string) error {
		_, err := f.source().ExecuteTool(t.Context(), config, toolReq(toolReadFile, map[string]any{"drive_id": testDrive, "item_id": id}))
		return err
	}
	page := func(id string) error {
		_, err := f.source().ExecuteTool(t.Context(), config, toolReq(toolReadPage, map[string]any{"site_id": testSite, "page_id": id}))
		return err
	}
	plan := func(tool string, params map[string]any) error {
		params["drive_id"] = testDrive
		_, err := f.source().PlanTool(t.Context(), config, toolReq(tool, params))
		return err
	}
	update := func(path string) error {
		return plan(toolUpdateMarkdown, map[string]any{"path": path, "content": "x"})
	}
	restore := func(id string) error {
		return plan(toolRestoreVersion, map[string]any{"item_id": id, "version_id": "2.0"})
	}
	require.NoError(t, file("01FILE000009"))
	require.NoError(t, page(testPage))
	require.NoError(t, update("README.md"))
	require.NoError(t, restore(readmeID))

	f.grant(testDrive, "01FILE000009", ownersGrant, membersGrant)
	f.grant(testDrive, readmeID, ownersGrant, membersGrant)
	f.grant(pagesDrive, pageFile, ownersGrant, paulaGrant)
	missingPage := strings.Replace(testPage, "2222", "3333", 1)
	sameRefusal(t, file("01FILE000009"), file(missingFile), "01FILE000009", missingFile)
	sameRefusal(t, page(testPage), page(missingPage), testPage, missingPage)
	sameRefusal(t, restore(readmeID), restore(missingFile), readmeID, missingFile)
	assert.Equal(t, strings.ReplaceAll(update("missing.md").Error(), "missing.md", "README.md"), update("README.md").Error())

	f.on("GET /drives/"+testDrive+"/items/01FILE000009/permissions", 500, `{"error":{"code":"generalException"}}`)
	assert.NotEqual(t, codes.NotFound, code(file("01FILE000009")), "an outage is not told as absent")
	config["include_limited"] = true
	assert.NoError(t, file("01FILE000009"))
	assert.NoError(t, page(testPage))
	assert.NoError(t, update("README.md"))
}

func TestNewFileLeavesOutWhatOnlySomeMaySee(t *testing.T) {
	f := newFake(t)
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	asked := 0
	f.handle = func(w http.ResponseWriter, r *http.Request, _ string) bool {
		if strings.HasSuffix(r.URL.Path, "/items/01OPEN/permissions") {
			// A failure that passes: the file is reported once it is known.
			if asked++; asked == 1 {
				writeJSON(w, 500, `{"error":{"code":"generalException"}}`)
				return true
			}
			return false
		}
		if r.URL.Path != "/v1.0/drives/"+testDrive+"/root/delta" {
			return false
		}
		file := func(id string) string {
			return `{"id":"` + id + `","name":"` + id + `.md","file":{},"createdDateTime":"` + future + `"}`
		}
		body := value(file("01HIDDEN"), file("01OPEN"))
		if r.URL.Query().Get("token") == "latest" {
			body = value()
		}
		writeJSON(w, 200, strings.TrimSuffix(body, "}")+`,"@odata.deltaLink":"`+f.srv.URL+`/v1.0/drives/`+testDrive+`/root/delta?token=t1"}`)
		return true
	}
	f.grant(testDrive, "01HIDDEN", ownersGrant)
	events := watchUntil(t, f.source(), triggerNewFile, map[string]any{"libraries": []string{testDrive}}, 2)
	require.Len(t, events, 1)
	assert.Equal(t, "01OPEN", events[0].Target.Name)
}
