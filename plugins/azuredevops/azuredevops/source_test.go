package azuredevops

import (
	"context"
	"net/http"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func assetsByMRN(r *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range r.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(r *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range r.Lineage {
		out = append(out, e.Source+" "+e.Type+" "+e.Target)
	}
	return out
}

const (
	mProjRetail   = "mrn://asset/project/azure-devops/contoso.retail"
	mProjPlatform = "mrn://asset/project/azure-devops/contoso.platform"
	mOrders       = "mrn://asset/repository/azure-devops/contoso.retail.orders-service"
	mDbt          = "mrn://asset/repository/azure-devops/contoso.retail.dbt-models"
	mTemplates    = "mrn://asset/repository/azure-devops/contoso.platform.pipeline-templates"
	mOrdersCI     = "mrn://asset/pipeline/azure-devops/contoso.retail.7"
	mLegacy       = "mrn://asset/pipeline/azure-devops/contoso.retail.8"
	mDocsSite     = "mrn://asset/pipeline/azure-devops/contoso.retail.9"
	mProd         = "mrn://asset/environment/azure-devops/contoso.retail.production"
	mRelease      = "mrn://asset/release-pipeline/azure-devops/contoso.retail.1"
	mFeedRetail   = "mrn://asset/feed/azure-devops/contoso.retail.retail-packages"
	mFeedShared   = "mrn://asset/feed/azure-devops/contoso.shared-npm"
	mWiki         = `mrn://asset/wiki/azure-devops/contoso.retail."retail.wiki"`
	mPage2        = `mrn://asset/page/azure-devops/contoso.retail."retail.wiki".2`
	mPage3        = `mrn://asset/page/azure-devops/contoso.retail."retail.wiki".3`
	mPage4        = `mrn://asset/page/azure-devops/contoso.retail."retail.wiki".4`
	mPR           = "mrn://asset/pull-request/azure-devops/contoso.retail.orders-service.12"
	mGitHubMarmot = "mrn://asset/repository/github/marmotdata.marmot"
	mGitHubDocs   = "mrn://asset/repository/github/marmotdata.docs"
)

func TestDiscover(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), baseConfig())
	require.NoError(t, err)

	got := assetsByMRN(res)
	var mrns []string
	for m := range got {
		mrns = append(mrns, m)
	}
	assert.ElementsMatch(t, []string{
		mProjRetail, mProjPlatform, mOrders, mDbt, mTemplates, mOrdersCI, mLegacy, mDocsSite, mProd, mRelease,
		mFeedRetail, mFeedShared, mWiki, mPage2, mPage3, mPage4, mPR,
	}, mrns)

	proj := got[mProjRetail]
	assert.Equal(t, "Online shop", *proj.Description)
	assert.Equal(t, map[string]any{
		"organization": "contoso", "project": "Retail", "project_id": retailID, "visibility": "private", "state": "wellFormed",
		"process_template": "Agile", "teams": []string{"Data Team", "Retail Team"}, "default_team": "Retail Team",
		"owners": []string{"Retail Team"}, "url": f.srv.URL + "/contoso/Retail",
	}, proj.Metadata)
	assert.Equal(t, []string{"ado"}, proj.Tags)

	repo := got[mOrders]
	assert.Equal(t, "orders-service", *repo.Name)
	assert.Equal(t, "main", repo.Metadata["default_branch"])
	assert.Equal(t, "contoso/Retail/orders-service", repo.Metadata["full_name"])
	assert.Equal(t, "https://dev.azure.com/contoso/Retail/_git/orders-service", repo.ExternalLinks[0].URL)

	ci := got[mOrdersCI]
	assert.Equal(t, "yaml", ci.Metadata["kind"])
	assert.Equal(t, "azure-pipelines.yml", ci.Metadata["yaml_path"])
	assert.Equal(t, []string{"Platform/pipeline-templates", "marmotdata/marmot", "orders-service"}, ci.Metadata["resource_repositories"])
	assert.Equal(t, "classic", got[mLegacy].Metadata["kind"])

	rel := got[mRelease]
	assert.Equal(t, []string{"QA", "Prod"}, rel.Metadata["stages"])
	assert.Equal(t, []string{"_orders-ci", "_dbt"}, rel.Metadata["artifacts"])

	assert.Equal(t, "Setup", *got[mPage4].Name)
	assert.Equal(t, "/Onboarding/Setup", got[mPage4].Metadata["path"])

	pr := got[mPR]
	assert.Equal(t, "Add refunds", *pr.Name)
	assert.Equal(t, []string{"data"}, pr.Metadata["labels"])
	assert.Equal(t, []string{"ado", "data"}, pr.Tags)
	assert.Equal(t, "feature/refunds", pr.Metadata["source_branch"])
	_, drifting := pr.Metadata["merge_status"]
	assert.False(t, drifting, "merge status changes with every push, so it is not metadata")

	assert.ElementsMatch(t, []string{
		mProjRetail + " CONTAINS " + mOrders,
		mProjRetail + " CONTAINS " + mDbt,
		mProjPlatform + " CONTAINS " + mTemplates,
		mProjRetail + " CONTAINS " + mOrdersCI,
		mProjRetail + " CONTAINS " + mLegacy,
		mProjRetail + " CONTAINS " + mDocsSite,
		mProjRetail + " CONTAINS " + mProd,
		mProjRetail + " CONTAINS " + mRelease,
		mProjRetail + " CONTAINS " + mFeedRetail,
		mProjRetail + " CONTAINS " + mWiki,
		mWiki + " CONTAINS " + mPage2,
		mPage2 + " CONTAINS " + mPage4,
		mWiki + " CONTAINS " + mPage3,
		mOrders + " CONTAINS " + mPR,
		mGitHubDocs + " FEEDS " + mDocsSite,
		mOrdersCI + " PRODUCES " + mProd,
		mOrdersCI + " FEEDS " + mRelease,
		mOrders + " FEEDS " + mOrdersCI,
		mDbt + " FEEDS " + mLegacy,
		mTemplates + " DEPENDS_ON " + mOrdersCI,
		mGitHubMarmot + " DEPENDS_ON " + mOrdersCI,
		mDbt + " FEEDS " + mRelease,
	}, edges(res))

	docs := map[string]string{}
	for _, d := range res.Documentation {
		docs[d.MRN] = d.Content
	}
	assert.Equal(t, map[string]string{mOrders: "# Orders service\n", mPage2: "Start here", mPage4: "Install things", mPR: "Adds a refunds table"}, docs)
	assert.Nil(t, pr.Description, "the project is private, so its text is closed and no description shows its start")

	// The classic pipeline's YAML is never read, and the GitHub pipeline's file lives outside Azure DevOps.
	assert.False(t, f.called("GET /contoso/Retail/_apis/git/repositories/marmotdata"))
}

func TestDiscoverIsIdempotent(t *testing.T) {
	f := newFake(t)
	a, err := f.source().Discover(context.Background(), baseConfig())
	require.NoError(t, err)
	b, err := f.source().Discover(context.Background(), baseConfig())
	require.NoError(t, err)
	strip := func(r *pluginsdk.DiscoveryResult) {
		for i := range r.Assets {
			r.Assets[i].Sources = nil
		}
	}
	strip(a)
	strip(b)
	assert.Equal(t, a, b)
}

func TestDiscoverDefaultsLeaveOutReleasesAndFeeds(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"organization": testOrg, "token": testPAT, "projects": []any{"retail"}})
	require.NoError(t, err)
	got := assetsByMRN(res)
	assert.NotContains(t, got, mRelease)
	assert.NotContains(t, got, mFeedRetail)
	assert.NotContains(t, got, mProjPlatform)
	assert.Contains(t, got, mWiki)
	assert.False(t, f.called("GET /contoso/Retail/_apis/release"))
	// The templates repository is in a project outside the run, so the resource edge to it is dropped rather than left dangling.
	assert.NotContains(t, edges(res), mTemplates+" DEPENDS_ON "+mOrdersCI)
}

func TestDiscoverSwitchesOff(t *testing.T) {
	f := newFake(t)
	cfg := pluginsdk.RawConfig{"organization": testOrg, "token": testPAT, "include_readme": false, "include_pipelines": false, "include_environments": false, "include_wikis": false, "include_pull_requests": false}
	res, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	assert.Len(t, res.Assets, 5)
	assert.Empty(t, res.Documentation)
}

func TestDiscoverFailsOnAnyFailedRead(t *testing.T) {
	for _, key := range []string{
		"GET /contoso/_apis/projects",
		"GET /contoso/Retail/_apis/git/repositories",
		"GET /contoso/Retail/_apis/build/definitions",
		"GET /contoso/Retail/_apis/distributedtask/environments/3/environmentdeploymentrecords",
		"GET /contoso/Retail/_apis/wiki/wikis/w1/pages?path=/Onboarding/Setup",
		"GET /contoso/Retail/_apis/git/repositories/" + ordersID + "/items?path=/README.md",
		"GET /contoso/Retail/_apis/release/definitions",
		"GET /contoso/_apis/packaging/feeds",
	} {
		t.Run(key, func(t *testing.T) {
			f := newFake(t)
			f.status[key] = http.StatusForbidden
			_, err := f.source().Discover(context.Background(), baseConfig())
			require.Error(t, err)
			assert.Contains(t, err.Error(), "403")
		})
	}
}

func TestDiscoverUnknownProject(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"organization": testOrg, "token": testPAT, "projects": []any{"Nope"}})
	require.ErrorContains(t, err, `project "Nope"`)
}

func TestRejectedCredentialIsAnError(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"organization": testOrg, "token": "wrong"})
	require.ErrorContains(t, err, "sign-in page")
}

func TestPaginationFollowsContinuationToken(t *testing.T) {
	f := newFake(t)
	f.headers["GET /contoso/_apis/projects"] = map[string]string{continuationHeader: "page-2"}
	_, err := f.source().Discover(context.Background(), baseConfig())
	// The fake hands out the same token on every page, which the client refuses rather than paging forever.
	require.ErrorContains(t, err, "continuation token")
}

func TestServicePrincipal(t *testing.T) {
	f := newFake(t)
	f.auth = "Bearer entra-token"
	cfg := pluginsdk.RawConfig{"organization": testOrg, "tenant_id": retailID, "client_id": platformID, "client_secret": "s3cret", "projects": []any{"Platform"}}
	src := f.source()
	_, err := src.Validate(cfg)
	require.NoError(t, err)
	_, err = src.Discover(context.Background(), cfg)
	require.NoError(t, err)
	assert.Contains(t, f.bodies["POST /"+retailID+"/oauth2/v2.0/token"], "client_secret=s3cret")
	assert.Contains(t, f.bodies["POST /"+retailID+"/oauth2/v2.0/token"], "scope=499b84ac-1321-427f-aa17-267ca6975798%2F.default")
}

func TestConnection(t *testing.T) {
	f := newFake(t)
	f.auth = "Bearer exchanged"
	_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"organization": testOrg, "connection": "conn-1", "token": "exchanged", "projects": []any{"Platform"}})
	require.NoError(t, err)

	_, err = f.source().Discover(context.Background(), pluginsdk.RawConfig{"organization": testOrg, "connection": "conn-1"})
	require.ErrorIs(t, err, errConnectionNotExchanged)
}

func TestPATFromEnvironment(t *testing.T) {
	f := newFake(t)
	src := f.source()
	src.env = map[string]string{patEnv: testPAT}
	_, err := src.Discover(context.Background(), pluginsdk.RawConfig{"organization": testOrg, "projects": []any{"Platform"}})
	require.NoError(t, err)
}

func TestValidate(t *testing.T) {
	tenant, client := retailID, platformID
	for name, tc := range map[string]struct {
		cfg     pluginsdk.RawConfig
		wantErr string
	}{
		"pat":                {cfg: pluginsdk.RawConfig{"organization": "contoso", "token": "x"}},
		"no organization":    {cfg: pluginsdk.RawConfig{"token": "x"}, wantErr: "organization is required"},
		"bad organization":   {cfg: pluginsdk.RawConfig{"organization": "con/toso", "token": "x"}, wantErr: "organization"},
		"pat and sp":         {cfg: pluginsdk.RawConfig{"organization": "contoso", "token": "x", "tenant_id": tenant, "client_id": client}, wantErr: "token"},
		"secret without ids": {cfg: pluginsdk.RawConfig{"organization": "contoso", "client_secret": "x"}, wantErr: "client_secret"},
		"federated":          {cfg: pluginsdk.RawConfig{"organization": "contoso", "tenant_id": tenant, "client_id": client}},
		"federated half":     {cfg: pluginsdk.RawConfig{"organization": "contoso", "tenant_id": tenant}, wantErr: "client_id"},
		"bad project":        {cfg: pluginsdk.RawConfig{"organization": "contoso", "token": "x", "projects": []any{"a/b"}}, wantErr: "projects"},
		"bad wiki pages":     {cfg: pluginsdk.RawConfig{"organization": "contoso", "token": "x", "max_wiki_pages": 5000}, wantErr: "max_wiki_pages"},
		"bad tools repo":     {cfg: pluginsdk.RawConfig{"organization": "contoso", "token": "x", "tools": map[string]any{"repos": []any{"norepo"}}}, wantErr: "tools.repos"},
		"bad tools pipeline": {cfg: pluginsdk.RawConfig{"organization": "contoso", "token": "x", "tools": map[string]any{"pipelines": []any{"Retail/x"}}}, wantErr: "tools.pipelines"},
		"connection with sp": {cfg: pluginsdk.RawConfig{"organization": "contoso", "connection": "c", "tenant_id": tenant}, wantErr: "connection"},
		"bad branch prefix":  {cfg: pluginsdk.RawConfig{"organization": "contoso", "token": "x", "tools": map[string]any{"branch_prefix": "Marmot"}}, wantErr: "branch_prefix"},
		"pat with audience":  {cfg: pluginsdk.RawConfig{"organization": "contoso", "token": "x", "audience": "api://AzureADTokenExchange"}, wantErr: "audience"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := (&Source{}).Validate(tc.cfg)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestFederatedValidateSetsEntraAudience(t *testing.T) {
	raw := pluginsdk.RawConfig{"organization": "contoso", "tenant_id": retailID, "client_id": platformID}
	_, err := (&Source{}).Validate(raw)
	require.NoError(t, err)
	assert.Equal(t, "api://AzureADTokenExchange", pluginsdk.Audience(raw))
}

func TestBoolDefaults(t *testing.T) {
	c, err := loadConfig(pluginsdk.RawConfig{"organization": "contoso"})
	require.NoError(t, err)
	assert.True(t, c.IncludeReadme && c.IncludePipelines && c.IncludePipelineResources && c.IncludeEnvironments && c.IncludeWikis && c.IncludePullRequests)
	assert.False(t, c.IncludeReleases || c.IncludeFeeds)
	assert.Equal(t, defaultMaxWikiPages, c.MaxWikiPages)
	c, err = loadConfig(pluginsdk.RawConfig{"organization": "contoso", "include_wikis": false})
	require.NoError(t, err)
	assert.False(t, c.IncludeWikis)
}

func TestSignInMethods(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateSignIn(signInMethods(), Meta().ConfigSpec))
}

func TestWikiPageCap(t *testing.T) {
	f := newFake(t)
	cfg := baseConfig()
	cfg["max_wiki_pages"] = 2
	res, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	got := assetsByMRN(res)
	// Depth first in the wiki's order: Onboarding, then its Setup page; Runbooks is past the cap.
	assert.Contains(t, got, mPage2)
	assert.Contains(t, got, mPage4)
	assert.NotContains(t, got, mPage3)
}
