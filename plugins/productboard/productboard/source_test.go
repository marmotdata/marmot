package productboard

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mrnOf(t, id string) string { return "mrn://asset/" + t + "/productboard/" + id }

func byMRN(res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(res *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range res.Lineage {
		out = append(out, e.Source+" "+e.Type+" "+e.Target)
	}
	return out
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	f.limited = 1
	res, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"token": testToken, "jira_site": "acme.atlassian.net", "jira_zone": "prod", "tags": []string{"pb"}})
	require.NoError(t, err)

	assets := byMRN(res)
	var mrns []string
	for _, a := range res.Assets {
		mrns = append(mrns, *a.MRN)
	}
	assert.Equal(t, []string{
		mrnOf("product", idPayments),
		mrnOf("component", idCheckout), mrnOf("component", idFraud),
		mrnOf("feature", idOneClick), mrnOf("feature", idVelocity), mrnOf("feature", idRefunds),
		mrnOf("feature", idApplePay),
		mrnOf("objective", idConversion), mrnOf("key-result", idKeyResult),
		mrnOf("release-group", idQuarterly), mrnOf("release", idQ1),
	}, mrns, "archived entities and everything under an archived product are left out")

	product := assets[mrnOf("product", idPayments)]
	assert.Equal(t, "Product", product.Type)
	assert.Equal(t, map[string]any{
		"entity_id": idPayments, "archived": false, "url": "https://acme.productboard.com/detail/" + idPayments,
		"created_at": "2026-01-02T03:04:05Z", "updated_at": "2026-02-03T04:05:06Z", "teams": []string{"Payments team"}, "text_closed_reason": closedReason,
		"custom_fields": []string{"Business unit (product)", "Effort (feature, subfeature)"},
	}, product.Metadata)
	assert.Equal(t, "Everything about taking money.", *product.Description)
	assert.Equal(t, []string{"pb"}, product.Tags)

	oneClick := assets[mrnOf("feature", idOneClick)]
	assert.Equal(t, "Feature", oneClick.Type)
	assert.Equal(t, "One-click checkout", *oneClick.Name)
	assert.Equal(t, map[string]any{
		"entity_id": idOneClick, "archived": false, "url": "https://acme.productboard.com/detail/" + idOneClick,
		"created_at": "2026-01-02T03:04:05Z", "updated_at": "2026-02-03T04:05:06Z",
		"feature_type": "feature", "status": "In progress", "text_closed_reason": closedReason,
		"timeframe_start": "2027-01-01", "timeframe_end": "2027-03-31", "timeframe_granularity": "quarter",
		"teams": []string{"Payments team"}, "product": "Payments", "product_id": idPayments,
		"component": "Checkout", "component_id": idCheckout, "jira_issues": []string{"PAY-12"},
	}, oneClick.Metadata)

	velocity := assets[mrnOf("feature", idVelocity)].Metadata
	assert.Equal(t, "Fraud rules", velocity["component"], "the nearest component")
	assert.Equal(t, idPayments, velocity["product_id"])
	assert.Equal(t, "Payments", assets[mrnOf("component", idFraud)].Metadata["product"], "a nested component names its product")
	assert.Equal(t, idCheckout, assets[mrnOf("component", idFraud)].Metadata["parent_component_id"])
	refunds := assets[mrnOf("feature", idRefunds)].Metadata
	assert.NotContains(t, refunds, "component", "a feature straight under a product has no component")
	applePay := assets[mrnOf("feature", idApplePay)].Metadata
	assert.Equal(t, "subfeature", applePay["feature_type"])
	assert.Equal(t, idOneClick, applePay["parent_feature_id"])
	assert.Equal(t, "Checkout", applePay["component"])
	assert.Equal(t, map[string]any{
		"entity_id": idKeyResult, "archived": false, "url": "https://acme.productboard.com/detail/" + idKeyResult,
		"created_at": "2026-01-02T03:04:05Z", "updated_at": "2026-02-03T04:05:06Z",
		"objective": "Grow conversion", "objective_id": idConversion,
	}, assets[mrnOf("key-result", idKeyResult)].Metadata)
	release := assets[mrnOf("release", idQ1)].Metadata
	assert.Equal(t, "Quarterly releases", release["release_group"])
	assert.Equal(t, "Upcoming", release["status"])

	jira := func(key string) string {
		return `mrn://asset/issue/jira@prod/"acme.atlassian.net".pay.` + strings.ToLower(key)
	}
	assert.ElementsMatch(t, []string{
		mrnOf("product", idPayments) + " CONTAINS " + mrnOf("component", idCheckout),
		mrnOf("component", idCheckout) + " CONTAINS " + mrnOf("component", idFraud),
		mrnOf("component", idCheckout) + " CONTAINS " + mrnOf("feature", idOneClick),
		mrnOf("component", idFraud) + " CONTAINS " + mrnOf("feature", idVelocity),
		mrnOf("product", idPayments) + " CONTAINS " + mrnOf("feature", idRefunds),
		mrnOf("feature", idOneClick) + " CONTAINS " + mrnOf("feature", idApplePay),
		mrnOf("objective", idConversion) + " CONTAINS " + mrnOf("key-result", idKeyResult),
		mrnOf("release-group", idQuarterly) + " CONTAINS " + mrnOf("release", idQ1),
		mrnOf("feature", idOneClick) + " REFERENCES " + mrnOf("release", idQ1),
		mrnOf("feature", idVelocity) + " REFERENCES " + mrnOf("objective", idConversion),
		mrnOf("feature", idOneClick) + " REFERENCES " + jira("PAY-12"),
		mrnOf("feature", idRefunds) + " REFERENCES " + jira("PAY-40"),
	}, edges(res))

	docs := map[string]string{}
	for _, d := range res.Documentation {
		docs[d.MRN] = d.Content
	}
	assert.Len(t, docs, 2)
	assert.Equal(t, "## Why\n\nReturning buyers drop off at the card form. Ask Ada or write to [email removed].\n\n- Saved cards\n- See [the spec](https://example.com/spec)", docs[mrnOf("feature", idOneClick)])
	assert.Equal(t, "Why Returning buyers drop off at the card form. Ask Ada or write to [email removed]. - Saved cards - See [the spec](https://example.com/spec)", *oneClick.Description)

	raw, err := json.Marshal(res)
	require.NoError(t, err)
	for _, trap := range []string{trapEmail, "trap-desc@private.example", "trap-system", "TRAP-1", "PAY-3"} {
		assert.NotContains(t, string(raw), trap)
	}
	for _, r := range f.requests {
		assert.NotContains(t, r.Query["fields[]"], "owner", "owners are never asked for")
	}
	assert.Equal(t, []string{"name", "description", "status", "archived", "timeframe", "teams"}, queryOf(f, "feature")["fields[]"])
	assert.Equal(t, []string{"name", "description", "archived", "teams"}, queryOf(f, "product")["fields[]"], "only fields the type has")
}

func queryOf(f *fake, entityType string) map[string][]string {
	for _, r := range f.requests {
		if r.Path == "/entities" && len(r.Query["type[]"]) == 1 && r.Query["type[]"][0] == entityType && r.Query.Get("pageCursor") == "" {
			return r.Query
		}
	}
	return nil
}

func TestDiscoverOptions(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{
		"token": testToken, "include_archived": true, "include_descriptions": false, "include_objectives": false, "include_releases": false,
	})
	require.NoError(t, err)
	assets := byMRN(res)
	assert.Contains(t, assets, mrnOf("product", idArchive))
	assert.Contains(t, assets, mrnOf("feature", idLegacy))
	assert.Contains(t, assets, mrnOf("feature", idOldWallet))
	assert.NotContains(t, assets, mrnOf("objective", idConversion))
	assert.NotContains(t, assets, mrnOf("release", idQ1))
	assert.Empty(t, res.Documentation)
	assert.NotContains(t, assets[mrnOf("feature", idOneClick)].Metadata, "jira_issues", "no Jira site, no Jira reads")
	for _, p := range f.paths() {
		assert.NotContains(t, p, "jira")
	}
	assert.NotContains(t, queryOf(f, "feature")["fields[]"], "description")
	for _, e := range edges(res) {
		assert.NotContains(t, e, "REFERENCES", "links only to catalogued entities")
	}
}

func TestWhatIsMissingWasReadUnlessNamed(t *testing.T) {
	assert.Contains(t, Meta().Features, "Unread Parts")
	f := newFake(t)
	cfg := pluginsdk.RawConfig{"token": testToken}
	// The only feature of a component is deleted: the component is sent empty, and nothing counts as unread.
	f.order = slices.DeleteFunc(f.order, func(id string) bool { return id == idVelocity })
	delete(f.entities, idVelocity)
	res, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	assert.Contains(t, byMRN(res), mrnOf("component", idFraud))
	assert.NotContains(t, byMRN(res), mrnOf("feature", idVelocity))
	assert.Empty(t, res.NotRead)

	for name, c := range map[string]struct{ notOffered, unread []string }{
		"objectives":  {[]string{"objective", "keyResult"}, []string{objectiveType, keyResultType}},
		"feature":     {[]string{"feature"}, []string{featureType}},
		"subfeatures": {[]string{"subfeature"}, nil},
		"features":    {[]string{"feature", "subfeature"}, []string{featureType}},
	} {
		res, err := newFakeWithout(t, c.notOffered...).source().Discover(context.Background(), cfg)
		require.NoError(t, err, name)
		var unread []string
		for _, p := range res.NotRead {
			unread = append(unread, p.Type)
		}
		assert.Equal(t, c.unread, unread, name)
	}
	res, err = newFakeWithout(t, "objective").source().Discover(context.Background(), pluginsdk.RawConfig{"token": testToken, "include_objectives": false})
	require.NoError(t, err)
	assert.Empty(t, res.NotRead, "what the pipeline doesn't ask for is not unread")
}

// What only may be there is left to the server, which keeps a type that is missing whole when it had several.
func TestAnEmptyListCountsAsUnreadWhereOthersShowThatThereIsMore(t *testing.T) {
	for name, c := range map[string]struct{ gone, unread []string }{
		"no feature":              {[]string{"feature"}, []string{featureType}},
		"no feature or below":     {[]string{"feature", "subfeature"}, nil},
		"no subfeature":           {[]string{"subfeature"}, nil},
		"no product":              {[]string{"product"}, []string{productType}},
		"no component of several": {[]string{"component"}, []string{componentType}},
		"nothing below a product": {[]string{"component", "feature", "subfeature"}, nil},
	} {
		f := newFake(t)
		f.order = slices.DeleteFunc(f.order, func(id string) bool { return slices.Contains(c.gone, f.entities[id]["type"].(string)) })
		res, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"token": testToken})
		require.NoError(t, err, name)
		assert.Contains(t, byMRN(res), mrnOf("objective", idConversion), name)
		var unread []string
		for _, p := range res.NotRead {
			unread = append(unread, p.Type)
		}
		assert.Equal(t, c.unread, unread, name)
	}
}

func newFakeWithout(t *testing.T, types ...string) *fake {
	f := newFake(t)
	f.notOffered = types
	return f
}

func TestDiscoverProductFilter(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"token": testToken, "products": []string{strings.ToUpper(idArchive)}, "include_archived": true})
	require.NoError(t, err)
	assets := byMRN(res)
	assert.Contains(t, assets, mrnOf("feature", idLegacy))
	assert.NotContains(t, assets, mrnOf("product", idPayments))
	assert.NotContains(t, assets, mrnOf("feature", idOneClick))
	assert.Contains(t, assets, mrnOf("objective", idConversion), "objectives are not under a product")

	_, err = f.source().Discover(context.Background(), pluginsdk.RawConfig{"token": testToken, "products": []string{"12345678-1234-4234-8234-123456789012"}})
	assert.ErrorContains(t, err, "not one the Productboard token can see")
}

func TestDiscoverFailsOnAnyFailedRead(t *testing.T) {
	for _, path := range []string{"/entities/configurations", "/entities", "/jira-integrations", "/jira-integrations/" + idJira + "/connections"} {
		f := newFake(t)
		f.fail[path] = 500
		_, err := f.source().Discover(context.Background(), pluginsdk.RawConfig{"token": testToken, "jira_site": "acme.atlassian.net"})
		assert.Error(t, err, path)
	}
}

func TestDiscoverIsIdempotent(t *testing.T) {
	f := newFake(t)
	cfg := pluginsdk.RawConfig{"token": testToken, "jira_site": "acme.atlassian.net"}
	a, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	b, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)
	for i := range a.Assets {
		a.Assets[i].Sources, b.Assets[i].Sources = nil, nil
	}
	assert.Equal(t, a, b)
}

func TestValidate(t *testing.T) {
	s := &Source{}
	for name, cfg := range map[string]pluginsdk.RawConfig{
		"bad product":       {"token": "t", "products": []string{"p1"}},
		"bad jira site":     {"token": "t", "jira_site": "not a host"},
		"zone without site": {"token": "t", "jira_zone": "prod"},
		"bad tools":         {"token": "t", "tools": map[string]any{"components": []string{"x"}}},
	} {
		_, err := s.Validate(cfg)
		assert.Error(t, err, name)
	}
	_, err := s.Validate(pluginsdk.RawConfig{"token": "t", "jira_site": "https://Acme.atlassian.net/"})
	assert.NoError(t, err)
	c, err := loadConfig(pluginsdk.RawConfig{"token": "t", "jira_site": "https://Acme.atlassian.net/"})
	require.NoError(t, err)
	assert.Equal(t, "acme.atlassian.net", c.JiraSite)
	assert.True(t, c.IncludeDescriptions && c.IncludeObjectives && c.IncludeReleases)
	assert.False(t, c.IncludeArchived)

	_, err = (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"connection": "abc"})
	assert.ErrorIs(t, err, errConnectionNotExchanged)
	_, err = (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{})
	assert.ErrorContains(t, err, "no Productboard token")
}
