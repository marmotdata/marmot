package gitbook

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func discover(t *testing.T, f *fake, extra map[string]any) *pluginsdk.DiscoveryResult {
	t.Helper()
	result, err := f.source().Discover(context.Background(), f.config(extra))
	require.NoError(t, err)
	return result
}

func byMRN(result *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range result.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(result *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range result.Lineage {
		out = append(out, e.Source+" -"+e.Type+"-> "+e.Target)
	}
	return out
}

func docsByMRN(result *pluginsdk.DiscoveryResult) map[string]string {
	out := map[string]string{}
	for _, d := range result.Documentation {
		out[d.MRN] = d.Content
	}
	return out
}

const (
	mOrg   = "mrn://asset/organization/gitbook@prod/org1"
	mCol1  = "mrn://asset/collection/gitbook@prod/col1"
	mCol2  = "mrn://asset/collection/gitbook@prod/col2"
	mSp1   = "mrn://asset/space/gitbook@prod/sp1"
	mSp2   = "mrn://asset/space/gitbook@prod/sp2"
	mP1    = "mrn://asset/page/gitbook@prod/sp1.p1"
	mP2    = "mrn://asset/page/gitbook@prod/sp1.p2"
	mG1    = "mrn://asset/page/gitbook@prod/sp1.g1"
	mP3    = "mrn://asset/page/gitbook@prod/sp1.p3"
	mP4    = "mrn://asset/page/gitbook@prod/sp2.p4"
	mSite1 = "mrn://asset/site/gitbook@prod/site1"
	mSite2 = "mrn://asset/site/gitbook@prod/site2"
	mRepo  = "mrn://asset/repository/github/acme.handbook"
)

func TestDiscoverCataloguesTheHierarchy(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, nil)
	assets := byMRN(result)
	var got []string
	for m := range assets {
		got = append(got, m)
	}
	assert.ElementsMatch(t, []string{mOrg, mCol1, mCol2, mSp1, mSp2, mP1, mP2, mG1, mP3, mP4, mSite1, mSite2}, got, "the deleted space and the link page are left out")

	assert.ElementsMatch(t, []string{
		mOrg + " -CONTAINS-> " + mCol1,
		mCol1 + " -CONTAINS-> " + mCol2,
		mCol1 + " -CONTAINS-> " + mSp1,
		mCol2 + " -CONTAINS-> " + mSp2,
		mSp1 + " -REFERENCES-> " + mRepo,
		mSp1 + " -CONTAINS-> " + mP1,
		mP1 + " -CONTAINS-> " + mP2,
		mSp1 + " -CONTAINS-> " + mG1,
		mG1 + " -CONTAINS-> " + mP3,
		mSp2 + " -CONTAINS-> " + mP4,
		mP1 + " -REFERENCES-> " + mP3,
		mP4 + " -REFERENCES-> " + mP2,
		mOrg + " -CONTAINS-> " + mSite1,
		mOrg + " -CONTAINS-> " + mSite2,
		mSite1 + " -REFERENCES-> " + mSp1,
		mSite2 + " -REFERENCES-> " + mSp2,
	}, edges(result))

	sp1 := assets[mSp1]
	assert.Equal(t, "Handbook", *sp1.Name)
	assert.Equal(t, map[string]any{
		"space_id": "sp1", "organization_id": "org1", "collection_id": "col1", "visibility": "public", "language": "en",
		"created_at": "2025-05-01T08:00:00.000Z", "url": "https://app.gitbook.com/o/org1/s/sp1/",
		"published_url": "https://acme.gitbook.io/handbook", "git_provider": "github", "git_repository": "acme/handbook",
		"git_url": "https://github.com/acme/handbook/tree/main/docs", "git_branch": "main",
	}, sp1.Metadata)
	assert.NotContains(t, assets[mSp2].Metadata, "published_url", "a share-link address is meant for a chosen audience")

	p1 := assets[mP1]
	assert.Equal(t, "Start here", *p1.Description)
	assert.Equal(t, map[string]any{
		"page_id": "p1", "space_id": "sp1", "space": "Handbook", "page_type": "document", "hidden": false, "path": "welcome",
		"created_at": "2026-01-02T10:00:00.000Z", "updated_at": "2026-11-20T09:00:00.000Z", "url": "https://app.gitbook.com/o/org1/s/sp1/welcome",
	}, p1.Metadata, "the tree leaves the link out, so it comes from the page")
	assert.Equal(t, "p1", assets[mP2].Metadata["parent_page_id"])
	assert.Equal(t, "group", assets[mG1].Metadata["page_type"])

	site1 := assets[mSite1]
	assert.Equal(t, "https://docs.acme.example/", site1.Metadata["published_url"])
	assert.NotContains(t, assets[mSite2].Metadata, "published_url")
	assert.NotContains(t, assets[mOrg].Metadata, "members", "member names are off by default")
	assert.Empty(t, f.callsTo("/orgs/org1/members"))

	docs := docsByMRN(result)
	assert.Len(t, docs, 4, "every document page has text; the group has none")
	assert.Equal(t, "# Welcome\n\nRead the **setup guide** first, then [deploy](https://app.gitbook.com/o/org1/s/sp1/guides/deploy).\n\nAsk  for access.\n\n- Laptop\n- Badge\n\n```bash\nmake setup\n```\n", docs[mP1])
	assert.Equal(t, "| Step | Owner | Done |\n| --- | --- | --- |\n| Build \\| test |  | yes |\n| Ship |  | no |\n", docs[mP3])
	assert.Contains(t, docs[mP4], "[setup](https://app.gitbook.com/o/org1/s/sp1/welcome/setup)")
	for _, d := range result.Documentation {
		assert.Equal(t, "GitBook", d.Source)
	}
}

func TestDiscoverKeepsPrivateDataOut(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, map[string]any{"include_members": true})
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	for _, trap := range []string{trapEmail, trapToken, trapComment, trapUserID, "grace@private.example", "photos.example", "CI bot"} {
		assert.NotContains(t, string(raw), trap)
	}
	assert.Equal(t, []string{"Ada Lovelace", "Grace Hopper"}, byMRN(result)[mOrg].Metadata["members"], "display names only, without service accounts")
	for _, p := range f.paths() {
		assert.NotContains(t, p, "comments")
		assert.NotContains(t, p, "change-requests")
		assert.NotContains(t, p, "permissions")
		assert.NotContains(t, p, "git/installations", "a GitLab installation carries an access token")
	}
}

func TestDiscoverIsIdempotent(t *testing.T) {
	f := newFake(t)
	first := discover(t, f, nil)
	second := discover(t, f, nil)
	strip := func(r *pluginsdk.DiscoveryResult) string {
		for i := range r.Assets {
			r.Assets[i].Sources = nil
		}
		raw, _ := json.Marshal(r)
		return string(raw)
	}
	assert.Equal(t, strip(first), strip(second))
}

func TestDiscoverWithASpaceFilter(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, map[string]any{"spaces": []any{"sp2"}, "include_sites": false})
	var got []string
	for m := range byMRN(result) {
		got = append(got, m)
	}
	assert.ElementsMatch(t, []string{mOrg, mCol1, mCol2, mSp2, mP4}, got, "only the collections above sp2 stay")
	assert.Empty(t, f.callsTo("/spaces/sp1/content"))
	assert.Empty(t, f.callsTo("/orgs/org1/sites"))
	assert.NotContains(t, edges(result), mP4+" -REFERENCES-> "+mP2, "a link to a page outside the run draws no edge")
	assert.Contains(t, docsByMRN(result)[mP4], "follow setup.", "an unknown page keeps its link text")
}

func TestDiscoverWithoutContentReadsNoDocuments(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, map[string]any{"include_content": false, "include_links": false})
	assert.Empty(t, result.Documentation)
	assert.Empty(t, f.callsTo("/spaces/sp1/content/page/p1"))
	for _, e := range edges(result) {
		assert.False(t, strings.Contains(e, "REFERENCES") && strings.Contains(e, "/page/") && strings.HasPrefix(e, "mrn://asset/page/"), e)
	}
}

func TestDiscoverFailsOnAPartialRead(t *testing.T) {
	for _, path := range []string{"/orgs", "/orgs/org1/spaces", "/spaces/sp2/content", "/spaces/sp1/content/page/p3", "/orgs/org1/sites"} {
		f := newFake(t)
		f.fail[path] = []int{http.StatusForbidden}
		_, err := f.source().Discover(context.Background(), f.config(nil))
		require.Error(t, err, path)
		assert.Contains(t, err.Error(), "403", path)
	}
}

func TestDiscoverRetriesARateLimit(t *testing.T) {
	f := newFake(t)
	f.fail["/orgs"] = []int{http.StatusTooManyRequests, http.StatusTooManyRequests}
	result := discover(t, f, nil)
	assert.NotEmpty(t, result.Assets)
	assert.Len(t, f.callsTo("/orgs"), 3)
}

func TestDiscoverRefusesAnUnknownConfiguredOrganization(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), f.config(map[string]any{"organizations": []any{"nope"}}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not one the token belongs to")

	_, err = f.source().Discover(context.Background(), f.config(map[string]any{"spaces": []any{"sp3"}}))
	require.Error(t, err, "a deleted space is not readable")
}

func TestValidate(t *testing.T) {
	s := &Source{}
	_, err := s.Validate(pluginsdk.RawConfig{"token": "x", "spaces": []any{"sp1"}, "tools": map[string]any{"propose_spaces": []any{"sp1"}}})
	require.NoError(t, err)
	for _, bad := range []pluginsdk.RawConfig{
		{"token": "x", "spaces": []any{"../orgs"}},
		{"token": "x", "tools": map[string]any{"spaces": []any{"a b"}}},
		{"token": "x", "repository_hosts": map[string]any{"git.example": "bitbucket"}},
		{"token": "x", "max_pages": 0.5},
	} {
		_, err := s.Validate(bad)
		assert.Error(t, err, bad)
	}

	cfg, err := loadConfig(pluginsdk.RawConfig{"token": "x"})
	require.NoError(t, err)
	assert.True(t, cfg.IncludeContent)
	assert.True(t, cfg.IncludeLinks)
	assert.True(t, cfg.IncludeSites)
	assert.False(t, cfg.IncludeMembers)
	assert.Equal(t, defaultMaxPages, cfg.MaxPages)
	cfg, err = loadConfig(pluginsdk.RawConfig{"token": "x", "include_sites": false})
	require.NoError(t, err)
	assert.False(t, cfg.IncludeSites)
}

func TestConnectionWithoutTokenIsRefused(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"connection": "conn-123"})
	require.ErrorIs(t, err, errConnectionNotExchanged)
	assert.Empty(t, f.paths(), "the connection is never sent to GitBook")

	_, err = f.source().Discover(context.Background(), pluginsdk.RawConfig{"connection": "conn-123", "token": testToken})
	require.NoError(t, err, "connected, Marmot sets the token")
}

func TestMaxPagesBoundsARun(t *testing.T) {
	f := newFake(t)
	result := discover(t, f, map[string]any{"max_pages": 2})
	pages := 0
	for _, a := range result.Assets {
		if a.Type == pageType {
			pages++
		}
	}
	assert.Equal(t, 2, pages)
	reason := "The run stopped at 2 pages, the pipeline's max_pages. Raise it to read the rest."
	assert.Equal(t, []pluginsdk.NotRead{{Under: mSp1, Type: pageType, Reason: reason}, {Under: mSp2, Type: pageType, Reason: reason}}, result.NotRead, "the space cut short and the one not begun")
}
