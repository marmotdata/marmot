package mixpanel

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

func byMRN(t *testing.T, r *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	t.Helper()
	out := map[string]pluginsdk.Asset{}
	for _, a := range r.Assets {
		require.NotNil(t, a.MRN)
		_, dup := out[*a.MRN]
		require.False(t, dup, "duplicate asset %s", *a.MRN)
		out[*a.MRN] = a
	}
	return out
}

func columnsOf(t *testing.T, a pluginsdk.Asset) []map[string]any {
	t.Helper()
	raw, ok := a.Schema["columns"]
	require.True(t, ok, "no columns")
	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(raw), &cols))
	return cols
}

func TestLoadConfig(t *testing.T) {
	base := pluginsdk.RawConfig{"project_id": "4242", "username": "u", "secret": "s"}
	c, err := loadConfig(base)
	require.NoError(t, err)
	assert.Equal(t, "us", c.Region)
	assert.True(t, c.IncludeEvents)
	assert.True(t, c.IncludeProfileProperties)
	assert.True(t, c.IncludeReports)
	assert.True(t, c.IncludeCohorts)

	off := pluginsdk.RawConfig{"project_id": "4242", "username": "u", "secret": "s", "include_cohorts": false, "region": "EU"}
	c, err = loadConfig(off)
	require.NoError(t, err)
	assert.False(t, c.IncludeCohorts)
	assert.True(t, c.IncludeReports)
	assert.Equal(t, "eu", c.Region)

	for name, bad := range map[string]pluginsdk.RawConfig{
		"no project":         {"username": "u", "secret": "s"},
		"project not number": {"project_id": "web", "username": "u", "secret": "s"},
		"zero project":       {"project_id": "0", "username": "u", "secret": "s"},
		"bad region":         {"project_id": "1", "username": "u", "secret": "s", "region": "ap"},
		"no secret":          {"project_id": "1", "username": "u"},
		"colon in username":  {"project_id": "1", "username": "a:b", "secret": "s"},
		"bad workspace":      {"project_id": "1", "username": "u", "secret": "s", "workspace_id": "x"},
	} {
		_, err := loadConfig(bad)
		assert.Error(t, err, name)
	}
}

func TestRegionHosts(t *testing.T) {
	for region, host := range map[string]string{"us": "https://mixpanel.com", "eu": "https://eu.mixpanel.com", "in": "https://in.mixpanel.com"} {
		c, err := (&Source{}).client(context.Background(), &Config{Region: region})
		require.NoError(t, err)
		assert.Equal(t, host, c.base.String(), region)
	}
}

func TestDiscover(t *testing.T) {
	f := newFake(t)
	r, err := f.source().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	assets := byMRN(t, r)
	require.Len(t, assets, 8)

	project := assets["mrn://asset/project/mixpanel/4242"]
	assert.Equal(t, "Web app", *project.Name)
	assert.Equal(t, map[string]any{"project_id": int64(4242), "region": "us"}, project.Metadata)
	assert.Equal(t, []string{"analytics"}, project.Tags)

	cart := assets["mrn://asset/event-type/mixpanel/4242.added-to-cart"]
	require.NotNil(t, cart.Name)
	assert.Equal(t, "Event Type", cart.Type)
	assert.Equal(t, "Added To Cart", *cart.Name)
	assert.Equal(t, "A shopper added an item to their cart.", *cart.Description)
	assert.Equal(t, []string{"analytics", "commerce", "core"}, cart.Tags)
	assert.Equal(t, map[string]any{"project_id": int64(4242), "event_name": "Added To Cart", "display_name": "Add to cart", "hidden": false, "dropped": false, "owners": []string{"Checkout", "Growth"}}, cart.Metadata)
	assert.Equal(t, []map[string]any{
		{"column_name": "currency", "data_type": "string", "is_nullable": true, "display_name": "Currency code", "allowed_values": []any{"EUR", "GBP", "USD"}},
		{"column_name": "item_id", "data_type": "integer", "is_nullable": false, "description": "Internal ID of the item"},
		{"column_name": "item_price", "data_type": "number", "is_nullable": true, "description": "Price when added"},
	}, columnsOf(t, cart))

	ping := assets["mrn://asset/event-type/mixpanel/4242.legacy-ping"]
	assert.Nil(t, ping.Description)
	assert.Equal(t, map[string]any{"project_id": int64(4242), "event_name": "Legacy Ping", "hidden": true, "dropped": true}, ping.Metadata)
	assert.Equal(t, []map[string]any{{"column_name": "debug", "data_type": "boolean", "is_nullable": true, "hidden": true, "dropped": true}}, columnsOf(t, ping))

	profile := assets["mrn://asset/profile-properties/mixpanel/4242"]
	assert.Equal(t, "Profile properties", *profile.Name)
	assert.Equal(t, "Everyone who signed up.", *profile.Description)
	assert.Equal(t, []map[string]any{
		{"column_name": "$country", "data_type": "string", "is_nullable": true},
		{"column_name": "plan", "data_type": "string", "is_nullable": true, "description": "Subscription plan"},
	}, columnsOf(t, profile))

	funnel := assets["mrn://asset/report/mixpanel/4242.7509"]
	assert.Equal(t, "Signup funnel", *funnel.Name)
	assert.Equal(t, map[string]any{"report_id": int64(7509), "project_id": int64(4242), "report_type": "funnel"}, funnel.Metadata)
	assert.Contains(t, assets, "mrn://asset/report/mixpanel/4242.9070")

	power := assets["mrn://asset/cohort/mixpanel/4242.1000"]
	assert.Equal(t, "Power users", *power.Name)
	assert.Equal(t, "Bought three times in a month", *power.Description)
	assert.Equal(t, map[string]any{"cohort_id": int64(1000), "project_id": int64(4242), "visible": true, "created_at": "2024-03-19 23:49:51"}, power.Metadata)
	churn := assets["mrn://asset/cohort/mixpanel/4242.2000"]
	assert.Nil(t, churn.Description)
	assert.Equal(t, false, churn.Metadata["visible"])

	require.Len(t, r.Lineage, 7)
	for _, e := range r.Lineage {
		assert.Equal(t, "mrn://asset/project/mixpanel/4242", e.Source)
		assert.Equal(t, "CONTAINS", e.Type)
		assert.Contains(t, assets, e.Target)
	}
	assert.Equal(t, r.Assets[1:], func() []pluginsdk.Asset {
		again, err := f.source().Discover(context.Background(), f.config(nil))
		require.NoError(t, err)
		return again.Assets[1:]
	}(), "a second run must give the same assets in the same order")
}

// Nothing from a contact's email, a property's examples or a cohort's size may leave the plugin, and it never asks for profiles, events or exports.
func TestPrivacy(t *testing.T) {
	f := newFake(t)
	r, err := f.source().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	raw, err := json.Marshal(r)
	require.NoError(t, err)
	for _, trap := range []string{trapEmail, trapExample, "contacts", "examples", `"count"`, "150"} {
		assert.NotContains(t, string(raw), trap)
	}
	for _, req := range f.seen() {
		for _, banned := range []string{"/engage", "/export", "/jql", "/events", "/stream"} {
			assert.NotContains(t, req, banned)
		}
	}
	assert.Len(t, f.seen(), 3)
}

func TestTogglesSkipRequests(t *testing.T) {
	f := newFake(t)
	r, err := f.source().Discover(context.Background(), f.config(map[string]any{"include_events": false, "include_profile_properties": false, "include_reports": false, "include_cohorts": false}))
	require.NoError(t, err)
	assert.Len(t, r.Assets, 1)
	assert.Empty(t, r.Lineage)
	assert.Empty(t, f.seen())

	f = newFake(t)
	r, err = f.source().Discover(context.Background(), f.config(map[string]any{"include_events": false, "workspace_id": "77", "project_name": ""}))
	require.NoError(t, err)
	assets := byMRN(t, r)
	assert.Len(t, assets, 6)
	assert.Equal(t, "Mixpanel project 4242", *assets["mrn://asset/project/mixpanel/4242"].Name)
	assert.Equal(t, int64(77), assets["mrn://asset/project/mixpanel/4242"].Metadata["workspace_id"])
	for _, req := range f.seen() {
		if strings.Contains(req, "/api/query/") {
			assert.Contains(t, req, "workspace_id=77")
		}
	}
}

func TestRetriesRateLimit(t *testing.T) {
	f := newFake(t)
	f.fail["GET /api/app/projects/"+testProject+"/schemas"] = []int{http.StatusTooManyRequests, http.StatusServiceUnavailable}
	r, err := f.source().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)
	assert.Len(t, r.Assets, 8)
	assert.Len(t, f.seen(), 5)
}

// A read that keeps failing fails the run, so a partial read never withdraws what the catalog holds.
func TestFailedReadFailsRun(t *testing.T) {
	for _, key := range []string{"GET /api/app/projects/" + testProject + "/schemas", "GET /api/query/funnels/list", "POST /api/query/cohorts/list"} {
		f := newFake(t)
		f.fail[key] = []int{http.StatusForbidden}
		_, err := f.source().Discover(context.Background(), f.config(nil))
		require.Error(t, err, key)
		assert.Contains(t, err.Error(), "403 Rate limit exceeded")
		assert.NotContains(t, err.Error(), testSecret)
	}
	f := newFake(t)
	f.fail["POST /api/query/cohorts/list"] = []int{429, 429, 429, 429, 429}
	_, err := f.source().Discover(context.Background(), f.config(nil))
	assert.ErrorContains(t, err, "429")

	f = newFake(t)
	_, err = f.source().Discover(context.Background(), f.config(map[string]any{"secret": "wrong"}))
	assert.ErrorContains(t, err, "401 Unauthorized")
}

func TestEventNameCollision(t *testing.T) {
	f := newFake(t)
	f.routes["GET /api/app/projects/"+testProject+"/schemas"] = map[string]any{"status": "ok", "results": []any{
		map[string]any{"entityType": "event", "name": "sign up", "schemaJson": map[string]any{"description": "lower"}},
		map[string]any{"entityType": "event", "name": "Sign Up", "schemaJson": map[string]any{"description": "upper"}},
	}}
	r, err := f.source().Discover(context.Background(), f.config(map[string]any{"include_reports": false, "include_cohorts": false, "include_profile_properties": false}))
	require.NoError(t, err)
	require.Len(t, r.Assets, 2)
	assert.Equal(t, "Sign Up", *r.Assets[1].Name)
}

func TestPropertyType(t *testing.T) {
	for raw, want := range map[string]struct {
		t    string
		null bool
	}{
		`"string"`:                   {"string", false},
		`["integer","null"]`:         {"integer", true},
		`["string","number"]`:        {"string|number", false},
		`"null"`:                     {"null", true},
		`null`:                       {"unknown", false},
		`{"weird":true}`:             {"unknown", false},
		`["null"]`:                   {"null", true},
		`["string","string","null"]`: {"string", true},
	} {
		got, null := propertyType(json.RawMessage(raw))
		assert.Equal(t, want.t, got, raw)
		assert.Equal(t, want.null, null, raw)
	}
}

func TestAllowedValuesCapped(t *testing.T) {
	var enum []json.RawMessage
	for i := 0; i < 30; i++ {
		enum = append(enum, json.RawMessage(`1`))
	}
	enum[0] = json.RawMessage(`"` + strings.Repeat("x", 300) + `"`)
	got := allowedValues(enum)
	assert.Len(t, got, maxAllowedValues)
	assert.Equal(t, strings.Repeat("x", maxValueLength)+"…", got[0])
	assert.Equal(t, "1", got[1])
}
