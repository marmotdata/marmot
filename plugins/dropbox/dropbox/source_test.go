package dropbox

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func assetsByMRN(result *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range result.Lineage {
		out = append(out, e.Source+" "+e.Type+" "+e.Target)
	}
	sort.Strings(out)
	return out
}

var (
	mPolicies = "mrn://asset/folder/dropbox/" + mrnName("id:pol000000000000000001")
	mLegal    = "mrn://asset/folder/dropbox/" + mrnName("id:legal0000000000000001")
	mArchive  = "mrn://asset/folder/dropbox/" + mrnName("id:archive00000000000001")
	mHandbook = "mrn://asset/folder/dropbox/" + mrnName("id:hb00000000000000000001")
	mGuide    = "mrn://asset/file/dropbox/" + mrnName("id:guide00000000000000001")
	mNotes    = "mrn://asset/file/dropbox/" + mrnName("id:notes00000000000000001")
	mTerms    = "mrn://asset/file/dropbox/" + mrnName("id:terms00000000000000001")
	mContract = "mrn://asset/file/dropbox/" + mrnName("id:contract0000000000001")
	mOld      = "mrn://asset/file/dropbox/" + mrnName("id:old0000000000000000001")
	mWelcome  = "mrn://asset/file/dropbox/" + mrnName("id:welcome000000000000001")
)

func TestDiscoverCataloguesFoldersFilesAndText(t *testing.T) {
	f := newFake(t)
	f.account()
	result, err := runDiscover(t, f, tokenConfig(map[string]any{"folders": []any{"/Policies/"}, "tags": []any{"dropbox"}}))
	require.NoError(t, err)

	assets := assetsByMRN(result)
	var mrns []string
	for m := range assets {
		mrns = append(mrns, m)
	}
	assert.ElementsMatch(t, []string{mPolicies, mLegal, mArchive, mHandbook, mGuide, mNotes, mTerms, mContract, mOld, mWelcome}, mrns, "the CSV, the deleted entry and the unmounted shared folder are left out")

	assert.ElementsMatch(t, []string{
		mArchive + " CONTAINS " + mOld,
		mHandbook + " CONTAINS " + mWelcome,
		mLegal + " CONTAINS " + mArchive,
		mLegal + " CONTAINS " + mContract,
		mLegal + " CONTAINS " + mTerms,
		mPolicies + " CONTAINS " + mGuide,
		mPolicies + " CONTAINS " + mLegal,
		mPolicies + " CONTAINS " + mNotes,
	}, edges(result))

	legal := assets[mLegal]
	assert.Equal(t, "Folder", legal.Type)
	assert.Equal(t, "Legal", *legal.Name)
	assert.Equal(t, map[string]any{
		"folder_id": "id:legal0000000000000001", "path": "/Policies/Legal", "shared": true, "shared_folder_id": "84528192421",
		"owners": []string{"Ana Lopez"}, "url": "https://www.dropbox.com/home/Policies/Legal",
	}, legal.Metadata)
	assert.Equal(t, []string{"dropbox"}, legal.Tags)
	assert.Equal(t, []string{"Dropbox"}, legal.Providers)

	hb := assets[mHandbook]
	assert.Equal(t, true, hb.Metadata["team_folder"])
	assert.Equal(t, []string{"Ana Lopez", "Ben Ode"}, hb.Metadata["owners"])

	guide := assets[mGuide]
	assert.Equal(t, "File", guide.Type)
	assert.Equal(t, map[string]any{
		"file_id": "id:guide00000000000000001", "path": "/Policies/guide.md", "extension": "md", "modified": "2026-03-01T09:00:05Z",
		"content_hash": "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", "public_link": publicLink,
		"url": "https://www.dropbox.com/preview/Policies/guide.md", "text_closed_reason": closedText,
	}, guide.Metadata)
	assert.NotContains(t, assets[mNotes].Metadata, "public_link", "a team-only link is not public")
	assert.Equal(t, "paper", assets[mTerms].Metadata["extension"])

	docs := map[string]string{}
	for _, d := range result.Documentation {
		assert.Equal(t, "Dropbox", d.Source)
		docs[d.MRN] = d.Content
	}
	assert.Equal(t, map[string]string{
		mGuide:   "# Expense guide\n\n  Claims over 500 need approval from a manager.",
		mNotes:   "Office notes",
		mTerms:   "# Terms\n\n- Payment within 30 days",
		mWelcome: "Welcome to Acme",
	}, docs, "Markdown keeps its indentation, control characters go, a Paper document is exported, and a PDF or a Word document has no text")

	sizes := map[string]float64{}
	for _, s := range result.Statistics {
		if s.MetricName == openStatistic {
			assert.Contains(t, docs, s.AssetMRN)
			continue
		}
		assert.Equal(t, "asset.size_bytes", s.MetricName)
		sizes[s.AssetMRN] = s.Value
	}
	assert.Len(t, sizes, 6)
	assert.Equal(t, float64(40960), sizes[mContract])
	for _, a := range result.Assets {
		assert.NotContains(t, a.Metadata, "size", "a size drifts, so it is a statistic")
	}

	// Every request but the token-free ones carries the team space root.
	for _, c := range f.calls {
		if c.route == "users/get_current_account" {
			assert.Empty(t, c.headers.Get("Dropbox-API-Path-Root"))
			continue
		}
		assert.Equal(t, `{".tag": "root", "root": "3000"}`, c.headers.Get("Dropbox-API-Path-Root"), c.route)
	}
	// A download asks only for the cap.
	dl := f.callsTo("files/download")
	require.NotEmpty(t, dl)
	assert.Equal(t, "bytes=0-131075", dl[0].headers.Get("Range"))
	assert.Empty(t, dl[0].headers.Get("Content-Type"))

	assertNoTraps(t, result)
	for _, r := range f.routesCalled() {
		assert.NotContains(t, r, "revision")
		assert.NotContains(t, r, "comment")
		assert.NotContains(t, r, "file_requests")
	}
	// Who a folder is shared with is asked to tell whether the whole team may see it, and kept only when asked for.
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	for _, name := range []string{"Legal Team", "Everyone at Acme"} {
		assert.NotContains(t, string(raw), name)
	}
	for _, a := range result.Assets {
		assert.NotContains(t, a.Metadata, "members")
		assert.NotContains(t, a.Metadata, "groups")
	}
}

func assertNoTraps(t *testing.T, result *pluginsdk.DiscoveryResult) {
	t.Helper()
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	for _, trap := range []string{trapEmail, trapAccountID, trapInvitee, trapModifier, trapTeamLink, "ben.ode@example.com", "dbmid:", "dbtid:", "trappreview", "Cara Unmounted"} {
		assert.NotContains(t, string(raw), trap)
	}
}

func TestDiscoverRecordsMemberNamesOnly(t *testing.T) {
	f := newFake(t)
	f.account()
	result, err := runDiscover(t, f, tokenConfig(map[string]any{"folders": []any{"/Policies"}, "include_members": true}))
	require.NoError(t, err)
	assets := assetsByMRN(result)
	assert.Equal(t, []string{"Ana Lopez", "Ben Ode"}, assets[mLegal].Metadata["members"])
	assert.Equal(t, []string{"Legal Team"}, assets[mLegal].Metadata["groups"])
	assert.Equal(t, []string{"Everyone at Acme"}, assets[mHandbook].Metadata["groups"])
	assert.NotContains(t, assets[mHandbook].Metadata, "members")
	assert.NotContains(t, assets[mPolicies].Metadata, "members", "a folder that is not shared has no members")
	assertNoTraps(t, result)
}

func TestDiscoverWithoutTeamSpaceOrSharedFolders(t *testing.T) {
	f := newFake(t)
	f.account()
	result, err := runDiscover(t, f, tokenConfig(map[string]any{"folders": []any{"/Policies"}, "team_space": false, "include_shared_folders": false, "include_text": false, "extensions": []any{".PDF"}}))
	require.NoError(t, err)
	assets := assetsByMRN(result)
	assert.Contains(t, assets, mContract)
	assert.NotContains(t, assets, mGuide)
	assert.NotContains(t, assets, mHandbook, "shared folders outside the named folders are left out")
	assert.Empty(t, result.Documentation)
	assert.Empty(t, f.callsTo("users/get_current_account"))
	for _, c := range f.calls {
		assert.Empty(t, c.headers.Get("Dropbox-API-Path-Root"))
	}
}

func TestDiscoverStopsAtMaxItems(t *testing.T) {
	f := newFake(t)
	f.account()
	result, err := runDiscover(t, f, tokenConfig(map[string]any{"folders": []any{"/Policies"}, "include_shared_folders": false, "max_items": 3}))
	require.NoError(t, err)
	assert.Len(t, result.Assets, 3)
	for _, e := range result.Lineage {
		assert.Contains(t, assetsByMRN(result), e.Target)
	}
}

func TestDiscoverFailsOnAPartialRead(t *testing.T) {
	f := newFake(t)
	f.account()
	f.on(`files/list_folder/continue {"cursor":"lf2"}`, 409, `{"error_summary":"reset/..","error":{".tag":"reset"}}`)
	s := f.source()
	_, err := s.Discover(context.Background(), tokenConfig(map[string]any{"folders": []any{"/Policies"}}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "listing folder /Policies")
}

func TestDiscoverFailsWhenTextCannotBeRead(t *testing.T) {
	f := newFake(t)
	f.account()
	f.on(`files/export {"path":"id:terms00000000000000001","export_format":"markdown"}`, 409, `{"error_summary":"path/not_found/..","error":{".tag":"path"}}`)
	_, err := runDiscover(t, f, tokenConfig(map[string]any{"folders": []any{"/Policies"}}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exporting the text of file id:terms00000000000000001")
}

func TestRefreshTokenSignIn(t *testing.T) {
	f := newFake(t)
	f.account()
	_, err := runDiscover(t, f, refreshConfig(map[string]any{"folders": []any{"/Policies"}}))
	require.NoError(t, err)
	assert.Equal(t, 1, f.tokens, "the access token is reused for the run")

	bad := newFake(t)
	_, err = runDiscover(t, bad, refreshConfig(map[string]any{"refresh_token": "wrong", "folders": []any{"/Policies"}}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid_grant")
	assert.NotContains(t, err.Error(), "wrong", "the error description, which echoes the request, is left out")
}

func TestConnectionWithoutTokenIsRefused(t *testing.T) {
	f := newFake(t)
	_, err := runDiscover(t, f, pluginsdk.RawConfig{"connection": "conn-1", "folders": []any{"/Policies"}})
	require.ErrorIs(t, err, errConnectionNotExchanged)
	assert.Empty(t, f.routesCalled())
}

func TestRetriesHonourRetryAfterAndTooManyRequests(t *testing.T) {
	f := newFake(t)
	f.account()
	var waits []time.Duration
	n := 0
	f.handle = func(w http.ResponseWriter, route, _ string, _ http.Header) bool {
		if route != "sharing/list_folders" || n >= 2 {
			return false
		}
		n++
		if n == 1 {
			w.Header().Set("Retry-After", "7")
			writeJSON(w, 429, `{"error_summary":"too_many_requests/..","error":{"reason":{".tag":"too_many_requests"},"retry_after":300}}`)
			return true
		}
		writeJSON(w, 429, `{"error_summary":"too_many_requests/..","error":{"reason":{".tag":"too_many_requests"},"retry_after":3}}`)
		return true
	}
	config, err := parseConfig(tokenConfig(map[string]any{"folders": []any{"/Policies"}}))
	require.NoError(t, err)
	c, err := newClient(context.Background(), config, f.source(), "test")
	require.NoError(t, err)
	c.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	_, err = listSharedFolders(context.Background(), c)
	require.NoError(t, err)
	assert.Equal(t, []time.Duration{7 * time.Second, 3 * time.Second}, waits)
}

func TestRetryAfterIsCapped(t *testing.T) {
	assert.Equal(t, maxRetryWait, retryAfter("", []byte(`{"error":{"retry_after":3000}}`), 0))
	assert.Equal(t, maxRetryWait, retryAfter("9999", nil, 0))
	assert.Equal(t, 2*time.Second, retryAfter("", []byte("not json"), 1))
}

func TestValidate(t *testing.T) {
	s := &Source{}
	for name, tc := range map[string]struct {
		config pluginsdk.RawConfig
		field  string
	}{
		"no credentials":      {pluginsdk.RawConfig{"folders": []any{"/A"}}, "refresh_token"},
		"refresh without key": {pluginsdk.RawConfig{"refresh_token": "r", "folders": []any{"/A"}}, "refresh_token"},
		"relative folder":     {tokenConfig(map[string]any{"folders": []any{"Finance"}}), "folders"},
		"empty segment":       {tokenConfig(map[string]any{"folders": []any{"/a//b"}}), "folders"},
		"bad extension":       {tokenConfig(map[string]any{"extensions": []any{"p d f"}}), "extensions"},
		"bad tools folder":    {tokenConfig(map[string]any{"tools": map[string]any{"folders": []any{"x"}}}), "tools.folders"},
		"max items too high":  {tokenConfig(map[string]any{"max_items": 500000}), ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.Validate(tc.config)
			require.Error(t, err)
			if tc.field != "" {
				var v pluginsdk.ValidationErrors
				require.ErrorAs(t, err, &v)
				assert.Equal(t, tc.field, v.Errors[0].Field)
			}
		})
	}
	_, err := s.Validate(tokenConfig(map[string]any{"folders": []any{"/", "/Finance/Q1 Reports"}}))
	require.NoError(t, err)
	_, err = s.Validate(refreshConfig(map[string]any{"app_secret": ""}))
	require.NoError(t, err, "a PKCE refresh token needs no secret")

	_, err = s.Discover(context.Background(), tokenConfig(map[string]any{"include_shared_folders": false}))
	require.Error(t, err, "a run needs something to catalog")
}

func TestDefaults(t *testing.T) {
	c, err := parseConfig(tokenConfig(nil))
	require.NoError(t, err)
	assert.True(t, c.IncludeSharedFolders)
	assert.True(t, c.TeamSpace)
	assert.True(t, c.IncludeFiles)
	assert.True(t, c.IncludeText)
	assert.False(t, c.IncludeMembers)
	assert.Equal(t, []string{"md", "txt", "docx", "pdf", "paper"}, c.Extensions)
	assert.Equal(t, defaultMaxItems, c.MaxItems)

	c, err = parseConfig(tokenConfig(map[string]any{"include_files": false, "team_space": false}))
	require.NoError(t, err)
	assert.False(t, c.IncludeFiles)
	assert.False(t, c.TeamSpace)
}

func TestWholeAccountRoot(t *testing.T) {
	f := newFake(t)
	f.on(`users/get_current_account null`, 200, `{"root_info":{".tag":"user","root_namespace_id":"3001","home_namespace_id":"3001"}}`)
	f.on(`sharing/list_folders {"limit":1000}`, 200, `{"entries":[]}`)
	f.on(`sharing/list_shared_links {}`, 200, `{"links":[],"has_more":false}`)
	f.on(`files/list_folder {"path":""`+listArg, 200, `{"entries":[
		{".tag":"folder","name":"Docs","path_lower":"/docs","path_display":"/Docs","id":"id:docs"},
		{".tag":"file","name":"top.pdf","path_lower":"/top.pdf","path_display":"/top.pdf","id":"id:top","server_modified":"2026-01-01T00:00:00Z","rev":"1","size":5},
		{".tag":"file","name":"inner.pdf","path_lower":"/docs/inner.pdf","path_display":"/Docs/inner.pdf","id":"id:inner","server_modified":"2026-01-01T00:00:00Z","rev":"1","size":5}],"cursor":"x","has_more":false}`)
	result, err := runDiscover(t, f, tokenConfig(map[string]any{"folders": []any{"/"}}))
	require.NoError(t, err)
	assert.Len(t, result.Assets, 3)
	assert.Equal(t, []string{"mrn://asset/folder/dropbox/" + mrnName("id:docs") + " CONTAINS mrn://asset/file/dropbox/" + mrnName("id:inner")}, edges(result))
	for _, c := range f.calls {
		assert.Empty(t, c.headers.Get("Dropbox-API-Path-Root"), "an account without a team space reads its own root")
	}
}

func TestAPIArgEscapesNonASCII(t *testing.T) {
	got, err := apiArg(map[string]any{"path": "/Über/😀"})
	require.NoError(t, err)
	assert.Equal(t, `{"path":"/\u00dcber/\ud83d\ude00"}`, got)
	var back map[string]string
	require.NoError(t, json.Unmarshal([]byte(got), &back))
	assert.Equal(t, "/Über/😀", back["path"])
}

func TestCleanText(t *testing.T) {
	assert.Equal(t, "a\n  b\tc", cleanText("\ufeffa\r\n  b\tc\x00\x1b"))
	assert.Equal(t, "é", capText("éa", 2))
	assert.Equal(t, "", capText("é", 1))
	assert.True(t, strings.HasPrefix(webURL("folder", "/A B/c#d"), "https://www.dropbox.com/home/A%20B/c%23d"))
}

func TestPublicLinks(t *testing.T) {
	pub := sharedLink{Tag: "file", URL: "https://www.dropbox.com/s/x"}
	pub.LinkPermissions.ResolvedVisibility = &tagged{Tag: "public"}
	assert.True(t, pub.public())
	aud := sharedLink{}
	aud.LinkPermissions.EffectiveAudience = &tagged{Tag: "public"}
	assert.True(t, aud.public())
	pw := sharedLink{}
	pw.LinkPermissions.ResolvedVisibility = &tagged{Tag: "password"}
	pw.LinkPermissions.EffectiveAudience = &tagged{Tag: "public"}
	assert.False(t, pw.public(), "the resolved visibility wins")
	assert.False(t, (&sharedLink{}).public())
	assert.True(t, dropboxHost("www.dropbox.com"))
	assert.False(t, dropboxHost("dropbox.com.evil.example"))
}

func TestMRNNameKeepsCase(t *testing.T) {
	assert.Equal(t, "6b86b273ff34fce1000000000000005f", mrnName("id:a4ayc_80_OEAAAAAAAAAXw"))
	assert.NotEqual(t, mrnName("id:a4ayc_80_OEAAAAAAAAAXw"), mrnName("id:a4ayc_80_OEAAAAAAAAAxw"), "IDs that differ only in case name different assets")
	assert.Equal(t, "x"+"612e62", mrnName("id:a.b"))
}
