package ldap

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	goldap "github.com/go-ldap/ldap/v3"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const suffix = "dc=example,dc=org"

// openLDAPEntries is a small OpenLDAP tree: nested units, a groupOfNames with an owner and a nested group, a groupOfUniqueNames, a posixGroup and people whose phone numbers, titles, managers and password hashes must never be read.
func openLDAPEntries() []*goldap.Entry {
	person := func(uid, cn, display, mail string) *goldap.Entry {
		attrs := map[string][]string{
			"objectClass": {"inetOrgPerson"}, "uid": {uid}, "cn": {cn}, "sn": {cn},
			"telephoneNumber": {"+44 20 794600467946 0000"}, "title": {"Secret title"}, "employeeNumber": {"424200424242"},
			"manager": {"uid=boss,ou=People," + suffix}, "userPassword": {"{SSHA}c2VjcmV0"}, "jpegPhoto": {"binary"},
		}
		if display != "" {
			attrs["displayName"] = []string{display}
		}
		if mail != "" {
			attrs["mail"] = []string{mail}
		}
		return entry("uid="+uid+",ou=People,"+suffix, attrs)
	}
	return []*goldap.Entry{
		entry(suffix, map[string][]string{"objectClass": {"dcObject", "organization"}, "dc": {"example"}}),
		entry("ou=People,"+suffix, map[string][]string{"objectClass": {"organizationalUnit"}, "ou": {"People"}, "entryUUID": {uuidPeople}}),
		entry("ou=Groups,"+suffix, map[string][]string{"objectClass": {"organizationalUnit"}, "ou": {"Groups"}, "description": {"All groups"}, "entryUUID": {uuidGroups}}),
		entry("ou=Eng, ou=Groups,"+suffix, map[string][]string{"objectClass": {"organizationalUnit"}, "ou": {"Eng"}, "entryUUID": {uuidEng}}),
		person("ada", "Ada Lovelace", "Ada L.", "ada@example.org"),
		person("grace", "Grace Hopper", "", "grace@example.org"),
		person("linus", "Linus Torvalds", "", ""),
		entry("cn=SRE,ou=Eng,ou=Groups,"+suffix, map[string][]string{
			"objectClass": {"groupOfNames"}, "cn": {"SRE"}, "entryUUID": {uuidSRE}, "member": {"uid=grace,ou=People," + suffix},
		}),
		entry("cn=Platform,ou=Eng,ou=Groups,"+suffix, map[string][]string{
			"objectClass": {"groupOfNames", "extensibleObject"}, "cn": {"Platform", "Platform team"}, "description": {"Builds the platform"},
			"entryUUID": {strings.ToUpper(uuidPlatform)}, "mail": {"platform@example.org"}, "owner": {"uid=grace,ou=People," + suffix},
			"member": {"uid=ada,ou=People," + suffix, "CN=SRE, OU=Eng,ou=Groups," + suffix, "uid=gone,ou=People," + suffix},
		}),
		entry("cn=Data,ou=Groups,"+suffix, map[string][]string{
			"objectClass": {"groupOfUniqueNames"}, "cn": {"Data"}, "entryUUID": {uuidData},
			"uniqueMember": {"uid=ada,ou=People," + suffix + "#'0101'B", "cn=Platform,ou=Eng,ou=Groups," + suffix},
		}),
		entry("cn=devs,ou=Groups,"+suffix, map[string][]string{
			"objectClass": {"posixGroup"}, "cn": {"devs"}, "gidNumber": {"5000"}, "entryUUID": {uuidDevs}, "memberUid": {"linus", "ada", "ghost"},
		}),
	}
}

func baseConfig() pluginsdk.RawConfig {
	return pluginsdk.RawConfig{
		"url": "ldap://127.0.0.1:3890", "start_tls": false, "base_dn": suffix,
		"bind_dn": "cn=admin," + suffix, "bind_password": "secret",
	}
}

func with(c pluginsdk.RawConfig, kv ...any) pluginsdk.RawConfig {
	out := pluginsdk.RawConfig{}
	for k, v := range c {
		out[k] = v
	}
	// A nil value removes the key, to test a default.
	for i := 0; i+1 < len(kv); i += 2 {
		k, v := kv[i].(string), kv[i+1]
		if v == nil {
			delete(out, k)
			continue
		}
		out[k] = v
	}
	return out
}

func byMRN(res *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	out := map[string]pluginsdk.Asset{}
	for _, a := range res.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(res *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, l := range res.Lineage {
		out = append(out, l.Source+" "+l.Type+" "+l.Target)
	}
	slices.Sort(out)
	return out
}

// Each entry's entryUUID, which OpenLDAP keeps across renames and moves.
const (
	uuidGroups   = "0a5b7c1e-1f2d-4e3a-9b8c-000000000001"
	uuidPeople   = "0a5b7c1e-1f2d-4e3a-9b8c-000000000002"
	uuidEng      = "0a5b7c1e-1f2d-4e3a-9b8c-000000000003"
	uuidSRE      = "0a5b7c1e-1f2d-4e3a-9b8c-000000000004"
	uuidPlatform = "0a5b7c1e-1f2d-4e3a-9b8c-00000000000a"
	uuidData     = "0a5b7c1e-1f2d-4e3a-9b8c-000000000006"
	uuidDevs     = "0a5b7c1e-1f2d-4e3a-9b8c-000000000007"
)

const (
	mrnGroups   = "mrn://asset/organizationalunit/ldap/" + uuidGroups
	mrnPeople   = "mrn://asset/organizationalunit/ldap/" + uuidPeople
	mrnEng      = "mrn://asset/organizationalunit/ldap/" + uuidEng
	mrnSRE      = "mrn://asset/group/ldap/" + uuidSRE
	mrnPlatform = "mrn://asset/group/ldap/" + uuidPlatform
	mrnData     = "mrn://asset/group/ldap/" + uuidData
	mrnDevs     = "mrn://asset/group/ldap/" + uuidDevs
)

func TestDiscoverOpenLDAP(t *testing.T) {
	f := newFakeDir(t, openLDAPEntries()...)
	res, err := sourceFor(f).Discover(context.Background(), with(baseConfig(), "include_members", true, "tags", []string{"dir"}))
	require.NoError(t, err)
	assert.True(t, f.closed)

	assets := byMRN(res)
	require.Len(t, assets, 7)
	for _, m := range []string{mrnGroups, mrnPeople, mrnEng} {
		assert.Equal(t, ouType, assets[m].Type, m)
	}
	assert.Equal(t, "Eng", *assets[mrnEng].Name)
	assert.Equal(t, map[string]any{"dn": "ou=Eng, ou=Groups,dc=example,dc=org"}, assets[mrnEng].Metadata)
	assert.Equal(t, "All groups", *assets[mrnGroups].Description)
	assert.Nil(t, assets[mrnPeople].Description)

	platform := assets[mrnPlatform]
	assert.Equal(t, groupType, platform.Type)
	assert.Equal(t, "Platform", *platform.Name, "named by the cn in the DN, which is what a groups claim carries")
	assert.Equal(t, "Builds the platform", *platform.Description)
	assert.Equal(t, []string{"LDAP"}, platform.Providers)
	assert.Equal(t, []string{"dir"}, platform.Tags)
	assert.Equal(t, map[string]any{
		"dn":           "cn=Platform,ou=Eng,ou=Groups,dc=example,dc=org",
		"object_class": "groupOfNames",
		"mail":         "platform@example.org",
		"managed_by":   "Grace Hopper",
		"members":      []string{"Ada L. <ada@example.org>"},
	}, platform.Metadata)

	assert.Equal(t, map[string]any{
		"dn": "cn=Data,ou=Groups,dc=example,dc=org", "object_class": "groupOfUniqueNames",
		"members": []string{"Ada L. <ada@example.org>"},
	}, assets[mrnData].Metadata)
	assert.Equal(t, map[string]any{
		"dn": "cn=devs,ou=Groups,dc=example,dc=org", "object_class": "posixGroup", "gid_number": "5000",
		"members": []string{"Ada L. <ada@example.org>", "Linus Torvalds"},
	}, assets[mrnDevs].Metadata)
	assert.Equal(t, []string{"Grace Hopper <grace@example.org>"}, assets[mrnSRE].Metadata["members"])

	assert.Equal(t, []string{
		mrnSRE + " FEEDS " + mrnPlatform,
		mrnPlatform + " FEEDS " + mrnData,
		mrnGroups + " CONTAINS " + mrnData,
		mrnGroups + " CONTAINS " + mrnDevs,
		mrnGroups + " CONTAINS " + mrnEng,
		mrnEng + " CONTAINS " + mrnSRE,
		mrnEng + " CONTAINS " + mrnPlatform,
	}, edges(res))

	// Every search asks for named attributes, and only these.
	for _, s := range f.searches {
		assert.NotEmpty(t, s.Attributes, "search %s %s", s.BaseDN, s.Filter)
	}
	assert.Equal(t, []string{"cn", "description", "displayname", "entryuuid", "gidnumber", "mail", "member", "memberuid", "objectclass", "ou", "owner", "supportedcapabilities", "uniquemember"}, f.requestedAttrs())
	raw, err := json.Marshal(res)
	require.NoError(t, err)
	for _, trap := range []string{"794600467946", "Secret title", "424200424242", "boss", "SSHA", "binary"} {
		assert.NotContains(t, string(raw), trap)
	}
}

func TestDiscoverIsIdempotent(t *testing.T) {
	strip := func(res *pluginsdk.DiscoveryResult) string {
		for i := range res.Assets {
			res.Assets[i].Sources = nil
		}
		raw, _ := json.Marshal(res)
		return string(raw)
	}
	cfg := with(baseConfig(), "include_members", true)
	a, err := sourceFor(newFakeDir(t, openLDAPEntries()...)).Discover(context.Background(), cfg)
	require.NoError(t, err)
	entries := openLDAPEntries()
	slices.Reverse(entries)
	b, err := sourceFor(newFakeDir(t, entries...)).Discover(context.Background(), cfg)
	require.NoError(t, err)
	byName := func(res *pluginsdk.DiscoveryResult) {
		slices.SortFunc(res.Assets, func(x, y pluginsdk.Asset) int { return strings.Compare(*x.MRN, *y.MRN) })
		slices.SortFunc(res.Lineage, func(x, y pluginsdk.LineageEdge) int {
			return strings.Compare(x.Source+x.Target, y.Source+y.Target)
		})
	}
	byName(a)
	byName(b)
	assert.Equal(t, strip(a), strip(b), "the same directory read in another order gives the same catalog")
}

func TestMembersAreOptInAndCapped(t *testing.T) {
	f := newFakeDir(t, openLDAPEntries()...)
	res, err := sourceFor(f).Discover(context.Background(), baseConfig())
	require.NoError(t, err)
	for _, a := range res.Assets {
		assert.NotContains(t, a.Metadata, "members", *a.Name)
	}
	// With members off, the only person read is the owner, for a display name.
	for _, s := range f.searches {
		if strings.HasPrefix(strings.ToLower(s.BaseDN), "uid=") {
			assert.Equal(t, "uid=grace,ou=People,"+suffix, s.BaseDN)
		}
		assert.NotContains(t, s.Filter, "(uid=")
	}

	res, err = sourceFor(newFakeDir(t, openLDAPEntries()...)).Discover(context.Background(), with(baseConfig(), "include_members", true, "max_members", 1))
	require.NoError(t, err)
	devs := byMRN(res)[mrnDevs]
	assert.Equal(t, []string{"Ada L. <ada@example.org>"}, devs.Metadata["members"], "the first sign-in name in order is ada")
	assert.Equal(t, true, devs.Metadata["members_truncated"])
	assert.NotContains(t, byMRN(res)[mrnSRE].Metadata, "members_truncated")
}

func TestDiscoverNarrowing(t *testing.T) {
	res, err := sourceFor(newFakeDir(t, openLDAPEntries()...)).Discover(context.Background(), with(baseConfig(),
		"include_ous", false, "group_filter", "(!(cn=devs))", "group_base_dn", "ou=Eng,ou=Groups,"+suffix))
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{mrnSRE, mrnPlatform}, slices.Collect(func(yield func(string) bool) {
		for m := range byMRN(res) {
			if !yield(m) {
				return
			}
		}
	}))
	assert.Equal(t, []string{mrnSRE + " FEEDS " + mrnPlatform}, edges(res))

	// A nested group the name filter leaves out draws no edge and is not listed as a person.
	res, err = sourceFor(newFakeDir(t, openLDAPEntries()...)).Discover(context.Background(), with(baseConfig(),
		"include_members", true, "filter", map[string]any{"exclude": []any{"^SRE$"}}))
	require.NoError(t, err)
	assert.NotContains(t, byMRN(res), mrnSRE)
	assert.NotContains(t, edges(res), mrnSRE+" FEEDS "+mrnPlatform)
	assert.Equal(t, []string{"Ada L. <ada@example.org>"}, byMRN(res)[mrnPlatform].Metadata["members"])
}

func TestDiscoverFailsOnAnyFailedRead(t *testing.T) {
	for _, failOn := range []string{"organizationalUnit", "groupOfNames", "objectClass=*", "(uid="} {
		f := newFakeDir(t, openLDAPEntries()...)
		f.failOn, f.failCode = failOn, goldap.LDAPResultInsufficientAccessRights
		_, err := sourceFor(f).Discover(context.Background(), with(baseConfig(), "include_members", true))
		assert.Error(t, err, failOn)
	}
	// A missing base DN is an error, not an empty catalog.
	_, err := sourceFor(newFakeDir(t, openLDAPEntries()...)).Discover(context.Background(), with(baseConfig(), "base_dn", "dc=nowhere"))
	assert.Error(t, err)
}

func TestLoadConfig(t *testing.T) {
	ok := []pluginsdk.RawConfig{
		baseConfig(),
		with(baseConfig(), "url", "ldap://localhost"),
		with(baseConfig(), "url", "ldap://[::1]:389"),
		with(baseConfig(), "url", "ldaps://dc1.corp.example.com"),
		with(baseConfig(), "url", "ldap://ldap.example.com", "start_tls", true),
		with(baseConfig(), "url", "ldap://ldap.example.com", "start_tls", nil),
		with(baseConfig(), "url", "ldap://ldap.example.com", "insecure", true),
		with(baseConfig(), "directory_type", "active_directory", "group_filter", "(cn=app-*)"),
		with(baseConfig(), "tools", map[string]any{"write_groups": []any{"cn=SRE,ou=Eng,ou=Groups," + suffix}}),
	}
	for _, c := range ok {
		_, err := loadConfig(c)
		assert.NoError(t, err, "%v", c)
	}
	bad := map[string]pluginsdk.RawConfig{
		"plain ldap to another host":                      with(baseConfig(), "url", "ldap://ldap.example.com"),
		"a hostname resolving to loopback is not trusted": with(baseConfig(), "url", "ldap://localhost.example.com"),
		"http":             with(baseConfig(), "url", "https://ldap.example.com"),
		"path":             with(baseConfig(), "url", "ldaps://ldap.example.com/dc=example"),
		"no bind DN":       with(baseConfig(), "bind_dn", ""),
		"no password":      with(baseConfig(), "bind_password", ""),
		"bad base DN":      with(baseConfig(), "base_dn", "example.org"),
		"bad filter":       with(baseConfig(), "group_filter", "cn=x"),
		"unknown flavour":  with(baseConfig(), "directory_type", "novell"),
		"bad tools DN":     with(baseConfig(), "tools", map[string]any{"read_groups": []any{"SRE"}}),
		"bad CA":           with(baseConfig(), "ca_certificate", "not a certificate"),
		"too many members": with(baseConfig(), "max_members", 5000),
	}
	for name, c := range bad {
		_, err := loadConfig(c)
		assert.Error(t, err, name)
	}

	c, err := loadConfig(with(baseConfig(), "start_tls", nil))
	require.NoError(t, err)
	assert.True(t, c.StartTLS, "StartTLS defaults on")
	assert.True(t, c.IncludeOUs, "organisational units default on")
	assert.False(t, c.IncludeMembers)
	assert.Equal(t, defaultMaxMembers, c.MaxMembers)
	assert.Equal(t, suffix, c.GroupBaseDN)
	assert.Equal(t, suffix, c.UserBaseDN)
}

func TestCanonicalDNs(t *testing.T) {
	a, err := key("CN=Data Platform, OU=Groups,DC=Example,DC=Org")
	require.NoError(t, err)
	b, err := key("cn=data platform,ou=groups,dc=example,dc=org")
	require.NoError(t, err)
	assert.Equal(t, a, b)
	assert.Equal(t, "ou=groups,dc=example,dc=org", parentKey("cn=X, OU=Groups,dc=example,dc=org"))
	assert.Equal(t, "", parentKey("dc=org"))
	assert.Equal(t, "Data Platform", rdnValue("CN=Data Platform,ou=Groups,dc=example,dc=org", "cn"))
	assert.Equal(t, "uid=ada,dc=example", memberDN("uid=ada,dc=example#'0101'B"))
	_, err = key("")
	assert.Error(t, err)
}

func TestRenameAndMoveKeepTheMRN(t *testing.T) {
	cfg := with(baseConfig(), "include_members", true)
	before, err := sourceFor(newFakeDir(t, openLDAPEntries()...)).Discover(context.Background(), cfg)
	require.NoError(t, err)
	require.Contains(t, byMRN(before), mrnSRE)

	// SRE is renamed to Reliability and moved from Eng to Groups; its entryUUID stays.
	entries := openLDAPEntries()
	for i, e := range entries {
		switch {
		case strings.HasPrefix(e.DN, "cn=SRE,"):
			e.DN = "cn=Reliability,ou=Groups," + suffix
			entries[i] = e
		case strings.HasPrefix(e.DN, "cn=Platform,"):
			for _, a := range e.Attributes {
				if a.Name == "member" {
					a.Values[1] = "cn=Reliability,ou=Groups," + suffix
				}
			}
		}
	}
	after, err := sourceFor(newFakeDir(t, entries...)).Discover(context.Background(), cfg)
	require.NoError(t, err)
	assets := byMRN(after)
	require.Len(t, assets, 7)
	sre := assets[mrnSRE]
	assert.Equal(t, "Reliability", *sre.Name)
	assert.Equal(t, "cn=Reliability,ou=Groups,dc=example,dc=org", sre.Metadata["dn"])
	assert.Contains(t, edges(after), mrnGroups+" CONTAINS "+mrnSRE)
	assert.NotContains(t, edges(after), mrnEng+" CONTAINS "+mrnSRE)
	assert.Contains(t, edges(after), mrnSRE+" FEEDS "+mrnPlatform)
}

func TestEntriesWithoutAnIDAreNamedByDN(t *testing.T) {
	var buf bytes.Buffer
	saved := log.Logger
	log.Logger = zerolog.New(&buf)
	t.Cleanup(func() { log.Logger = saved })

	// Data has no entryUUID and devs has a value that is not a UUID, as a server too old to keep one might give.
	entries := openLDAPEntries()
	for _, e := range entries {
		for _, a := range e.Attributes {
			if a.Name != "entryUUID" {
				continue
			}
			switch {
			case strings.HasPrefix(e.DN, "cn=Data,"):
				a.Name = "notEntryUUID"
			case strings.HasPrefix(e.DN, "cn=devs,"):
				a.Values, a.ByteValues = []string{"not-a-uuid"}, [][]byte{[]byte("not-a-uuid")}
			}
		}
	}
	res, err := sourceFor(newFakeDir(t, entries...)).Discover(context.Background(), baseConfig())
	require.NoError(t, err)
	assets := byMRN(res)
	require.Len(t, assets, 7)
	byDN := map[string]string{
		"mrn://asset/group/ldap/cn=data,ou=groups,dc=example,dc=org": "Data",
		"mrn://asset/group/ldap/cn=devs,ou=groups,dc=example,dc=org": "devs",
	}
	for m, name := range byDN {
		require.Contains(t, assets, m)
		assert.Equal(t, name, *assets[m].Name)
	}
	assert.Contains(t, assets, mrnPlatform, "the others keep their entryUUID, upper case or not")
	assert.Contains(t, edges(res), mrnPlatform+" FEEDS mrn://asset/group/ldap/cn=data,ou=groups,dc=example,dc=org")

	var warnings []string
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if strings.Contains(line, `"level":"warn"`) {
			warnings = append(warnings, line)
		}
	}
	require.Len(t, warnings, 1, "one warning for the run, not one per entry")
	assert.Contains(t, warnings[0], `"entries":2`)
	assert.Contains(t, warnings[0], "entryUUID")
}
