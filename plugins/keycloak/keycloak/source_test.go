package keycloak

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func byName(t *testing.T, res *pluginsdk.DiscoveryResult, assetType, name string) pluginsdk.Asset {
	t.Helper()
	for _, a := range res.Assets {
		if a.Type == assetType && *a.Name == name {
			return a
		}
	}
	t.Fatalf("no %s named %q", assetType, name)
	return pluginsdk.Asset{}
}

func edgeSet(res *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range res.Lineage {
		out = append(out, e.Source+" "+e.Type+" "+e.Target)
	}
	slices.Sort(out)
	return out
}

func mrnOf(t, id string) string { return "mrn://asset/" + t + "/keycloak/" + id }

func TestDiscover(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), f.config())
	require.NoError(t, err)

	var names []string
	for _, a := range res.Assets {
		names = append(names, a.Type+" "+*a.Name)
	}
	assert.ElementsMatch(t, []string{
		"Realm acme",
		"Group /engineering", "Group /finance", "Group /locked", "Group /engineering/data", "Group /engineering/data/oncall",
		"Client orders-api", "Client orders-web",
		"Role data-reader", "Role data-writer", "Role orders-api/orders-reader", "Role orders-api/orders-admin",
	}, names, "built-in clients and roles are left out")

	realm := byName(t, res, realmType, "acme")
	assert.Equal(t, mrnOf("realm", realmID), *realm.MRN)
	assert.Equal(t, map[string]any{
		"realm_id": realmID, "realm": "acme", "display_name": "Acme", "enabled": true,
		"sso_session_idle_timeout": 1800, "sso_session_max_lifespan": 36000, "admin_events_enabled": true,
		"identity_providers": []string{"corp", "github"},
		"url":                f.srv.URL + "/admin/acme/console/#/acme/realm-settings",
	}, realm.Metadata)

	eng := byName(t, res, groupType, "/engineering")
	assert.Equal(t, mrnOf("group", gEng), *eng.MRN)
	assert.Nil(t, eng.Description)
	assert.Equal(t, map[string]any{
		"group_id": gEng, "path": "/engineering", "group_name": "engineering", "realm": "acme",
		"sub_groups":     []string{"/engineering/data"},
		"realm_roles":    []string{"data-reader", "offline_access"},
		"attribute_keys": []string{"cost_centre", "pager"},
		"url":            f.srv.URL + "/admin/acme/console/#/acme/groups/" + gEng,
	}, eng.Metadata, "members are off by default and attribute values are never read")

	oncall := byName(t, res, groupType, "/engineering/data/oncall")
	assert.Equal(t, f.srv.URL+"/admin/acme/console/#/acme/groups/"+gEng+"/"+gData+"/"+gOncall, oncall.Metadata["url"])

	finance := byName(t, res, groupType, "/finance")
	assert.Equal(t, []string{"account/view-profile", "orders-api/orders-reader"}, finance.Metadata["client_roles"])

	orders := byName(t, res, clientType, "orders-api")
	assert.Equal(t, "Orders service", *orders.Description)
	assert.Equal(t, map[string]any{
		"client_id": "orders-api", "id": cOrders, "display_name": "Orders API", "realm": "acme", "protocol": "openid-connect",
		"access_type": "confidential", "enabled": true, "service_account": false, "root_url": "https://orders.example.com",
		"redirect_uris": []string{"https://orders.example.com/a", "https://orders.example.com/b"},
		"url":           f.srv.URL + "/admin/acme/console/#/acme/clients/" + cOrders + "/settings",
	}, orders.Metadata)
	web := byName(t, res, clientType, "orders-web")
	assert.Equal(t, "public", web.Metadata["access_type"])
	assert.NotContains(t, web.Metadata, "display_name", "a ${...} message key is not a name")

	writer := byName(t, res, roleType, "data-writer")
	assert.Equal(t, map[string]any{
		"role_id": rWriter, "role_name": "data-writer", "role_type": "realm", "realm": "acme", "composite": true,
		"composites": []string{"data-reader", "offline_access", "orders-api/orders-reader"},
		"url":        f.srv.URL + "/admin/acme/console/#/acme/roles/" + rWriter + "/details",
	}, writer.Metadata)
	admin := byName(t, res, roleType, "orders-api/orders-admin")
	assert.Equal(t, "client", admin.Metadata["role_type"])
	assert.Equal(t, "orders-api", admin.Metadata["client_id"])
	assert.Equal(t, f.srv.URL+"/admin/acme/console/#/acme/clients/"+cOrders+"/roles/"+rOrdersAd+"/details", admin.Metadata["url"])

	R := mrnOf("realm", realmID)
	G := func(id string) string { return mrnOf("group", id) }
	C := func(id string) string { return mrnOf("client", id) }
	O := func(id string) string { return mrnOf("role", id) }
	want := []string{
		R + " CONTAINS " + G(gEng), R + " CONTAINS " + G(gFinance), R + " CONTAINS " + G(gLocked),
		G(gEng) + " CONTAINS " + G(gData), G(gData) + " CONTAINS " + G(gOncall),
		G(gEng) + " DEPENDS_ON " + O(rReader), G(gData) + " DEPENDS_ON " + O(rWriter), G(gData) + " DEPENDS_ON " + O(rOrdersAd),
		G(gFinance) + " DEPENDS_ON " + O(rOrdersRd),
		R + " CONTAINS " + C(cOrders), R + " CONTAINS " + C(cWeb),
		R + " CONTAINS " + O(rReader), R + " CONTAINS " + O(rWriter),
		C(cOrders) + " CONTAINS " + O(rOrdersRd), C(cOrders) + " CONTAINS " + O(rOrdersAd),
		O(rWriter) + " FEEDS " + O(rReader), O(rWriter) + " FEEDS " + O(rOrdersRd), O(rOrdersAd) + " FEEDS " + O(rOrdersRd),
	}
	slices.Sort(want)
	assert.Equal(t, want, edgeSet(res))

	raw, err := json.Marshal(res)
	require.NoError(t, err)
	for _, never := range []string{"secret-number", "770000770077", "**********", "phoneNumber"} {
		assert.NotContains(t, string(raw), never)
	}
	assert.Equal(t, []string{"openid " + adminAPIScope}, f.tokenScopes)
	assert.Zero(t, f.requested("GET /admin/realms/acme/groups/"+gLocked+"/children"), "a group with no sub-groups is not asked for any")
	assert.Zero(t, f.requested("GET /admin/realms/acme/roles-by-id/"+rDefault), "a built-in composite is not read")
}

func TestDiscoverMembersAndNames(t *testing.T) {
	f := newFake(t)
	cfg := f.config()
	cfg["include_members"] = true
	cfg["max_members"] = 1
	cfg["group_name"] = "name"
	cfg["include_built_in"] = true
	cfg["include_identity_providers"] = false
	res, err := f.source().Discover(context.Background(), cfg)
	require.NoError(t, err)

	eng := byName(t, res, groupType, "engineering")
	// Grace and Linus are enabled, Bob is not; with max_members 1 the list is cut short.
	assert.Equal(t, []string{"Grace Hopper <grace@example.com>"}, eng.Metadata["members"])
	assert.Equal(t, true, eng.Metadata["members_truncated"])
	data := byName(t, res, groupType, "data")
	assert.Equal(t, []string{"Ada Lovelace <ada@example.com>"}, data.Metadata["members"])
	assert.NotContains(t, data.Metadata, "members_truncated")

	byName(t, res, clientType, "account")
	byName(t, res, roleType, "offline_access")
	byName(t, res, roleType, "account/view-profile")
	assert.Contains(t, edgeSet(res), mrnOf("group", gEng)+" DEPENDS_ON "+mrnOf("role", rOffline))
	assert.NotContains(t, byName(t, res, realmType, "acme").Metadata, "identity_providers")
	assert.Zero(t, f.requested("GET /admin/realms/acme/identity-provider"))

	raw, _ := json.Marshal(res)
	assert.NotContains(t, string(raw), "770000770077")
}

func TestMemberLine(t *testing.T) {
	assert.Equal(t, "linus", memberLine(&person{Username: "linus"}))
	assert.Equal(t, "a@example.com", memberLine(&person{Email: "a@example.com"}))
	assert.Equal(t, "Ada L <a@example.com>", memberLine(&person{FirstName: "Ada\n", LastName: "L", Email: "a@example.com"}))
}

func TestAdminScopeFallback(t *testing.T) {
	f := newFake(t)
	f.refuseAdminScope = true
	_, err := f.source().Discover(context.Background(), f.config())
	require.NoError(t, err)
	assert.Equal(t, []string{"openid " + adminAPIScope, ""}, f.tokenScopes)
}

func TestPasswordSignIn(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), map[string]any{"url": f.srv.URL, "realm": "acme", "username": "admin", "password": "pw"})
	require.NoError(t, err)

	_, err = f.source().Discover(context.Background(), map[string]any{"url": f.srv.URL, "realm": "acme", "username": "admin", "password": "wrong"})
	require.Error(t, err)
	assert.Equal(t, http.StatusUnauthorized, statusOf(err))
	assert.NotContains(t, err.Error(), "wrong")
}

func TestDiscoverFailsOnPartialRead(t *testing.T) {
	for _, path := range []string{
		"GET /admin/realms/acme/identity-provider/instances",
		"GET /admin/realms/acme/groups/" + gData + "/children",
		"GET /admin/realms/acme/clients/" + cOrders + "/roles",
		"GET /admin/realms/acme/roles-by-id/" + rWriter + "/composites",
	} {
		t.Run(path, func(t *testing.T) {
			f := newFake(t)
			f.fail[path] = http.StatusForbidden
			_, err := f.source().Discover(context.Background(), f.config())
			require.Error(t, err)
			assert.Equal(t, http.StatusForbidden, statusOf(err))
			assert.Contains(t, err.Error(), "realm-management role")
		})
	}
	t.Run("members", func(t *testing.T) {
		f := newFake(t)
		f.fail["GET /admin/realms/acme/groups/"+gEng+"/members"] = http.StatusForbidden
		cfg := f.config()
		cfg["include_members"] = true
		_, err := f.source().Discover(context.Background(), cfg)
		require.Error(t, err)
	})
}

func TestLoadConfig(t *testing.T) {
	ok := map[string]any{"url": "https://sso.example.com/auth/", "realm": "acme", "client_id": "marmot", "client_secret": "x"}
	c, err := loadConfig(ok)
	require.NoError(t, err)
	assert.Equal(t, "https://sso.example.com/auth", c.URL)
	assert.Equal(t, []string{"acme"}, c.Realms)
	assert.Equal(t, groupNamePath, c.GroupName)
	assert.True(t, c.IncludeIdentityProviders)
	assert.False(t, c.IncludeMembers)
	assert.Equal(t, defaultMaxMembers, c.MaxMembers)

	with := func(k string, v any) map[string]any {
		m := map[string]any{}
		for kk, vv := range ok {
			m[kk] = vv
		}
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
		return m
	}
	for name, cfg := range map[string]map[string]any{
		"ftp url":         with("url", "ftp://sso.example.com"),
		"realm url":       with("url", "https://sso.example.com/realms/acme"),
		"admin url":       with("url", "https://sso.example.com/admin/master/console"),
		"query":           with("url", "https://sso.example.com/?a=b"),
		"bad realm":       with("realm", "a/b"),
		"bad realms":      with("realms", []string{"ok", "no/pe"}),
		"no secret":       with("client_secret", nil),
		"both methods":    with("username", "admin"),
		"bad group name":  with("group_name", "id"),
		"too many":        with("max_members", 5000),
		"bad tools group": with("tools", map[string]any{"write_groups": []string{"../x"}}),
	} {
		_, err := loadConfig(cfg)
		assert.Error(t, err, name)
	}
	_, err = loadConfig(map[string]any{"url": "http://kc:8080", "realm": "master", "username": "admin"})
	assert.Error(t, err, "a username without a password")
	c, err = loadConfig(with("include_identity_providers", false))
	require.NoError(t, err)
	assert.False(t, c.IncludeIdentityProviders)
}

func TestMeta(t *testing.T) {
	m := Meta()
	assert.Equal(t, "keycloak", m.ID)
	assert.Equal(t, "identity", m.Category)
	assert.Len(t, m.AssetSchemas, 4)
}
