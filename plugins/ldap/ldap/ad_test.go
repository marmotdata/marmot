package ldap

// Active Directory cannot run in CI, so its parsing is covered here against entries shaped as AD returns them: the root DSE's supportedCapabilities, groupType as a signed 32-bit integer, managedBy, member values in upper-case RDN form, and a large member attribute served in ranges (member;range=0-1499). The end-to-end test covers OpenLDAP against a real server.

import (
	"context"
	"fmt"
	"testing"

	goldap "github.com/go-ldap/ldap/v3"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const adSuffix = "DC=corp,DC=example,DC=com"

func adRootDSE() *goldap.Entry {
	return entry("", map[string][]string{
		"supportedCapabilities": {"1.2.840.113556.1.4.800", "1.2.840.113556.1.4.1670", "1.2.840.113556.1.4.1791"},
		"defaultNamingContext":  {adSuffix},
	})
}

func adEntries(bigMembers int) []*goldap.Entry {
	user := func(sam, display, mail string) *goldap.Entry {
		attrs := map[string][]string{
			"objectClass":     {"top", "person", "organizationalPerson", "user"},
			"cn":              {display},
			"sAMAccountName":  {sam},
			"telephoneNumber": {"+1 555 0100"}, "title": {"VP of secrets"}, "employeeID": {"E-777"},
			"manager": {"CN=Boss,OU=Staff," + adSuffix}, "thumbnailPhoto": {"\x89PNG"},
			"whenChanged": {"20261201120000.0Z"}, "uSNChanged": {"123456"},
		}
		if display != "" {
			attrs["displayName"] = []string{display}
		}
		if mail != "" {
			attrs["mail"] = []string{mail}
		}
		return entry("CN="+display+",OU=Staff,"+adSuffix, attrs)
	}
	var big []string
	for i := range bigMembers {
		big = append(big, fmt.Sprintf("CN=User %04d,OU=Staff,%s", i, adSuffix))
	}
	big = append(big, "CN=Ada Lovelace,OU=Staff,"+adSuffix)
	return []*goldap.Entry{
		entry(adSuffix, map[string][]string{"objectClass": {"top", "domain", "domainDNS"}}),
		entry("OU=Staff,"+adSuffix, map[string][]string{"objectClass": {"top", "organizationalUnit"}, "ou": {"Staff"}, "objectGUID": {guidStaff}}),
		entry("OU=Groups,"+adSuffix, map[string][]string{"objectClass": {"top", "organizationalUnit"}, "ou": {"Groups"}, "description": {"Security and mail groups"}, "objectGUID": {guidGroupsOU}}),
		entry("CN=Users,"+adSuffix, map[string][]string{"objectClass": {"top", "container"}, "cn": {"Users"}}),
		user("ada", "Ada Lovelace", "ada@corp.example.com"),
		user("grace", "Grace Hopper", "grace@corp.example.com"),
		entry("CN=Domain Admins,CN=Users,"+adSuffix, map[string][]string{
			"objectClass": {"top", "group"}, "cn": {"Domain Admins"}, "groupType": {"-2147483646"}, "objectGUID": {guidAdmins},
			"description": {"Designated administrators of the domain"},
			"member":      {"CN=Grace Hopper,OU=Staff," + adSuffix},
			"whenChanged": {"20261201120000.0Z"}, "uSNChanged": {"99"},
		}),
		entry("CN=Data Engineers,OU=Groups,"+adSuffix, map[string][]string{
			"objectClass": {"top", "group"}, "cn": {"Data Engineers"}, "groupType": {"-2147483640"}, "objectGUID": {guidDataEng},
			"managedBy": {"CN=Grace Hopper,OU=Staff," + adSuffix}, "mail": {"data-eng@corp.example.com"},
			"member": {"CN=Ada Lovelace,OU=Staff," + adSuffix, "CN=Domain Admins,CN=Users," + adSuffix},
		}),
		entry("CN=All Staff,OU=Groups,"+adSuffix, map[string][]string{
			"objectClass": {"top", "group"}, "cn": {"All Staff"}, "groupType": {"8"}, "mail": {"all@corp.example.com"}, "objectGUID": {guidAll},
			"member": append(big, "CN=Data Engineers,OU=Groups,"+adSuffix),
		}),
	}
}

func adConfig() pluginsdk.RawConfig {
	return pluginsdk.RawConfig{
		"url": "ldaps://dc1.corp.example.com", "base_dn": adSuffix,
		"bind_dn": "CN=svc-marmot,OU=Services," + adSuffix, "bind_password": "secret",
	}
}

// objectGUID values as Active Directory sends them: 16 bytes, the first three fields little-endian.
const (
	guidGroupsOU = "\x41\x8a\x0c\x5e\x2d\x7b\x19\x4c\x8f\x3e\x6a\x1d\x2b\x3c\x4d\x01"
	guidAdmins   = "\x41\x8a\x0c\x5e\x2d\x7b\x19\x4c\x8f\x3e\x6a\x1d\x2b\x3c\x4d\x02"
	guidAll      = "\x41\x8a\x0c\x5e\x2d\x7b\x19\x4c\x8f\x3e\x6a\x1d\x2b\x3c\x4d\x03"
	guidStaff    = "\x41\x8a\x0c\x5e\x2d\x7b\x19\x4c\x8f\x3e\x6a\x1d\x2b\x3c\x4d\x04"
	guidDataEng  = "\x00\x11\x22\x33\x44\x55\x66\x77\x88\x99\xaa\xbb\xcc\xdd\xee\xff"
)

const (
	mrnAdmins  = "mrn://asset/group/ldap/5e0c8a41-7b2d-4c19-8f3e-6a1d2b3c4d02"
	mrnDataEng = "mrn://asset/group/ldap/33221100-5544-7766-8899-aabbccddeeff"
	mrnAll     = "mrn://asset/group/ldap/5e0c8a41-7b2d-4c19-8f3e-6a1d2b3c4d03"
	mrnADOU    = "mrn://asset/organizationalunit/ldap/5e0c8a41-7b2d-4c19-8f3e-6a1d2b3c4d01"
)

func TestDiscoverActiveDirectory(t *testing.T) {
	f := newFakeDir(t, adEntries(3200)...)
	f.rootDSE = adRootDSE()
	f.ranges = map[string]string{"cn=all staff,ou=groups," + "dc=corp,dc=example,dc=com": "member"}
	f.rangeSize = 1500

	res, err := sourceFor(f).Discover(context.Background(), with(adConfig(), "include_members", true, "max_members", 2000))
	require.NoError(t, err)
	assets := byMRN(res)
	require.Len(t, assets, 5, "two units and three groups; CN=Users is a container, not a unit")

	assert.Equal(t, map[string]any{
		"dn": "CN=Domain Admins,CN=Users," + adSuffix, "object_class": "group",
		"group_type": "security", "group_scope": "global",
		"members": []string{"Grace Hopper <grace@corp.example.com>"},
	}, assets[mrnAdmins].Metadata)
	assert.Equal(t, "Designated administrators of the domain", *assets[mrnAdmins].Description)

	assert.Equal(t, map[string]any{
		"dn": "CN=Data Engineers,OU=Groups," + adSuffix, "object_class": "group",
		"group_type": "security", "group_scope": "universal", "mail": "data-eng@corp.example.com",
		"managed_by": "Grace Hopper",
		"members":    []string{"Ada Lovelace <ada@corp.example.com>"},
	}, assets[mrnDataEng].Metadata)

	all := assets[mrnAll]
	assert.Equal(t, "distribution", all.Metadata["group_type"])
	assert.Equal(t, "universal", all.Metadata["group_scope"])
	assert.Equal(t, true, all.Metadata["members_truncated"], "3,201 people, more than max_members")
	assert.Equal(t, []string{"Ada Lovelace <ada@corp.example.com>"}, all.Metadata["members"], "only people who exist are listed; Ada sorts first")

	// The nested group sits past the first two ranges, so seeing its edge proves every range was read.
	assert.Equal(t, []string{
		mrnDataEng + " FEEDS " + mrnAll,
		mrnAdmins + " FEEDS " + mrnDataEng,
		mrnADOU + " CONTAINS " + mrnDataEng,
		mrnADOU + " CONTAINS " + mrnAll,
	}, edges(res))

	ranged := 0
	for _, s := range f.searches {
		for _, a := range s.Attributes {
			if rangedAttr.MatchString(a) {
				ranged++
			}
		}
	}
	assert.Equal(t, 2, ranged, "values 1500-2999 and 3000-*")
	assert.Equal(t, []string{"cn", "description", "displayname", "gidnumber", "grouptype", "mail", "managedby", "member", "objectclass", "objectguid", "ou", "supportedcapabilities"}, f.requestedAttrs())
	for _, a := range res.Assets {
		for k := range a.Metadata {
			assert.NotContains(t, []string{"whenChanged", "uSNChanged", "when_changed"}, k)
		}
	}
}

func TestDetect(t *testing.T) {
	f := newFakeDir(t)
	got, err := detect(f)
	require.NoError(t, err)
	assert.Equal(t, flavourOpenLDAP, got.name)
	f.rootDSE = adRootDSE()
	got, err = detect(f)
	require.NoError(t, err)
	assert.Equal(t, flavourAD, got.name)

	// A set directory type skips detection.
	f = newFakeDir(t, adEntries(0)...)
	res, err := sourceFor(f).Discover(context.Background(), with(adConfig(), "directory_type", "active_directory"))
	require.NoError(t, err)
	assert.Len(t, res.Assets, 5)
	for _, s := range f.searches {
		assert.NotEqual(t, "", s.BaseDN, "the root DSE is not read")
	}
}

func TestADGroupType(t *testing.T) {
	for raw, want := range map[string][2]string{
		"-2147483646": {"security", "global"},
		"-2147483644": {"security", "domain_local"},
		"-2147483643": {"security", "domain_local"}, // builtin, such as Administrators
		"-2147483640": {"security", "universal"},
		"2":           {"distribution", "global"},
		"4":           {"distribution", "domain_local"},
		"8":           {"distribution", "universal"},
		"":            {"", ""},
		"nonsense":    {"", ""},
	} {
		kind, scope := adGroupType(raw)
		assert.Equal(t, want, [2]string{kind, scope}, raw)
	}
}

func TestAllValuesRejectsABrokenRange(t *testing.T) {
	f := newFakeDir(t, entry("CN=G,"+adSuffix, map[string][]string{"objectClass": {"group"}}))
	e := entry("CN=G,"+adSuffix, map[string][]string{"member;range=0-1": {"CN=A", "CN=B"}})
	_, err := allValues(f, e, "member")
	assert.Error(t, err, "the server sent no further range")

	e = entry("CN=G,"+adSuffix, map[string][]string{"member;range=0-*": {"CN=A", "CN=B"}})
	values, err := allValues(f, e, "member")
	require.NoError(t, err)
	assert.Equal(t, []string{"CN=A", "CN=B"}, values)
}

func TestGUIDString(t *testing.T) {
	assert.Equal(t, "33221100-5544-7766-8899-aabbccddeeff", guidString([]byte(guidDataEng)))
	assert.Equal(t, "5e0c8a41-7b2d-4c19-8f3e-6a1d2b3c4d01", guidString([]byte(guidGroupsOU)))
	assert.Equal(t, "", guidString([]byte("\x00\x11\x22")), "not 16 bytes")
	assert.Equal(t, "", guidString(nil))

	// The ID is read from the raw value, not a string form some servers return for display.
	e := entry("CN=G,"+adSuffix, map[string][]string{"objectGUID": {guidDataEng}})
	assert.Equal(t, "33221100-5544-7766-8899-aabbccddeeff", flavours[flavourAD].entryID(e))
	assert.Equal(t, "", flavours[flavourOpenLDAP].entryID(e), "OpenLDAP names by entryUUID only")
}
