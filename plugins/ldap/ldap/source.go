// Package ldap catalogues the groups and organisational units of an LDAP v3 directory, OpenLDAP or Active Directory: groups named by their cn with their DN, description, kind and owner, and, when asked for, their members by display name and email, with organisational units containing what sits under them and nested groups feeding the groups they belong to. People are never catalogued as assets. Its tools list and change the members of groups a runner allows.
package ldap

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	goldap "github.com/go-ldap/ldap/v3"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider  = "LDAP"
	groupType = "Group"
	ouType    = "OrganizationalUnit"

	defaultMaxMembers = 200
	maxMaxMembers     = 2000
)

// Config for the LDAP plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	URL      string `json:"url" label:"Server URL" description:"The directory server, such as ldaps://dc1.corp.example.com or ldap://ldap.example.com." validate:"required"`
	BaseDN   string `json:"base_dn" label:"Base DN" description:"Where to look for groups and organisational units, such as dc=example,dc=com." validate:"required"`
	StartTLS bool   `json:"start_tls" label:"StartTLS" description:"Upgrade an ldap:// connection to TLS before signing in. Without it the password travels unencrypted, which is allowed only to this machine unless insecure is on." default:"true"`

	BindDN       string `json:"bind_dn" group:"Authentication" label:"Bind DN" description:"The DN of the account to sign in as, such as cn=marmot,ou=Services,dc=example,dc=com." validate:"required"`
	BindPassword string `json:"bind_password" group:"Authentication" label:"Bind password" description:"The account's password." sensitive:"true" validate:"required"`

	DirectoryType  string `json:"directory_type,omitempty" group:"Discovery" label:"Directory type" description:"openldap or active_directory, which decides the classes and attributes that make up groups. Empty detects it from the server." validate:"omitempty,oneof=openldap active_directory"`
	GroupBaseDN    string `json:"group_base_dn,omitempty" group:"Discovery" label:"Group base DN" description:"Where to look for groups, when narrower than the base DN."`
	GroupFilter    string `json:"group_filter,omitempty" group:"Discovery" label:"Group filter" description:"An LDAP filter that groups must also match, such as (cn=app-*)."`
	IncludeOUs     bool   `json:"include_ous" group:"Discovery" label:"Organisational units" description:"Catalog organisational units, with lineage to the groups and units inside them." default:"true"`
	OUBaseDN       string `json:"ou_base_dn,omitempty" group:"Discovery" label:"Organisational unit base DN" description:"Where to look for organisational units, when narrower than the base DN."`
	OUFilter       string `json:"ou_filter,omitempty" group:"Discovery" label:"Organisational unit filter" description:"An LDAP filter that organisational units must also match."`
	UserBaseDN     string `json:"user_base_dn,omitempty" group:"Discovery" label:"User base DN" description:"Where to look people up by sign-in name, for POSIX group members and tools, when narrower than the base DN."`
	IncludeMembers bool   `json:"include_members" group:"Discovery" label:"Members" description:"Record each group's members by display name and email. Off by default." default:"false"`
	MaxMembers     int    `json:"max_members,omitempty" group:"Discovery" label:"Most members per group" description:"Most members recorded for one group; a larger group is marked as cut short." default:"200" validate:"omitempty,min=1,max=2000"`

	CACertificate string `json:"ca_certificate,omitempty" group:"Advanced" label:"CA certificate" description:"PEM certificates to trust for the server's TLS certificate, on top of the system's, for a directory with a private CA."`
	Insecure      bool   `json:"insecure" group:"Advanced" label:"Allow unencrypted connections" description:"Allow an ldap:// connection without StartTLS to a server other than this machine, which sends the password unencrypted." default:"false"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Groups tools may read and change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
url: "ldaps://dc1.corp.example.com"
base_dn: "dc=corp,dc=example,dc=com"
bind_dn: "cn=marmot,ou=Services,dc=corp,dc=example,dc=com"
bind_password: "${LDAP_BIND_PASSWORD}"
include_members: false
tags:
  - "ldap"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "ldap",
		MarmotVersion: ">=0.13.0",
		Name:          "LDAP",
		Description:   "Discover groups and organisational units from OpenLDAP and Active Directory, with nested groups and containment as lineage",
		Icon:          "ldap",
		Category:      "identity",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(GroupFields{}, groupType, "LDAP group metadata fields. Members are recorded only when include_members is on, by display name and email"),
			pluginsdk.AssetSchemaOf(OUFields{}, ouType, "LDAP organisational unit metadata fields"),
		},
	}
}

// Source implements the LDAP plugin.
type Source struct {
	// dial replaces the connection. Only tests set it, to reach an in-memory directory.
	dial func(*Config) (directory, error)
}

var _ pluginsdk.Source = (*Source)(nil)

func (s *Source) connect(config *Config) (directory, error) {
	if s.dial != nil {
		return s.dial(config)
	}
	return dial(config)
}

// loadConfig decodes, defaults and checks a raw config without reaching the directory. Discovery and tools share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	for k, field := range map[string]*bool{
		"start_tls":   &config.StartTLS,
		"include_ous": &config.IncludeOUs,
	} {
		if _, ok := rawConfig[k]; !ok {
			*field = true
		}
	}
	if config.MaxMembers == 0 {
		config.MaxMembers = defaultMaxMembers
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	e, err := parseURL(config.URL)
	if err != nil {
		return nil, err
	}
	if !config.encrypted(e) && !config.Insecure && !loopback(e.host) {
		return nil, fmt.Errorf("url %q without StartTLS would send the password unencrypted: use ldaps://, turn on start_tls, or set insecure", config.URL)
	}
	if config.CACertificate != "" {
		if _, err := config.tlsConfig(e); err != nil {
			return nil, err
		}
	}
	for name, dn := range map[string]*string{
		"base_dn": &config.BaseDN, "bind_dn": &config.BindDN, "group_base_dn": &config.GroupBaseDN,
		"ou_base_dn": &config.OUBaseDN, "user_base_dn": &config.UserBaseDN,
	} {
		if *dn == "" {
			continue
		}
		if _, err := canonical(*dn); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	for name, f := range map[string]string{"group_filter": config.GroupFilter, "ou_filter": config.OUFilter} {
		if f == "" {
			continue
		}
		if _, err := goldap.CompileFilter(f); err != nil {
			return nil, fmt.Errorf("%s %q is not an LDAP filter: %w", name, f, err)
		}
	}
	for _, p := range []*string{&config.GroupBaseDN, &config.OUBaseDN, &config.UserBaseDN} {
		if *p == "" {
			*p = config.BaseDN
		}
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

// Validate validates the plugin configuration without reaching the directory.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// session is one connection with the flavour of directory behind it.
type session struct {
	d      directory
	f      flavour
	config *Config
}

func (s *Source) open(config *Config) (*session, error) {
	d, err := s.connect(config)
	if err != nil {
		return nil, err
	}
	var f flavour
	if config.DirectoryType != "" {
		f = flavours[config.DirectoryType]
	} else if f, err = detect(d); err != nil {
		d.close()
		return nil, err
	}
	return &session{d: d, f: f, config: config}, nil
}

// groupAttrs are the only attributes read from a group.
func (ss *session) groupAttrs() []string {
	attrs := []string{"cn", "description", "objectClass", "mail", "gidNumber", ss.f.ownerAttr, ss.f.idAttr}
	attrs = append(attrs, ss.f.memberDNAttrs...)
	if ss.f.memberUIDAttr != "" {
		attrs = append(attrs, ss.f.memberUIDAttr)
	}
	if ss.f.name == flavourAD {
		attrs = append(attrs, "groupType")
	}
	return attrs
}

// personAttrs are the only attributes read from a member or an owner: no phone numbers, titles, managers, employee IDs, photos or passwords.
var personAttrs = []string{"displayName", "cn", "mail", "objectClass"}

func (ss *session) searchGroups() ([]*goldap.Entry, error) {
	entries, err := ss.d.search(goldap.NewSearchRequest(ss.config.GroupBaseDN, goldap.ScopeWholeSubtree, goldap.NeverDerefAliases, 0, 0, false,
		ss.f.groupFilter(ss.config.GroupFilter), ss.groupAttrs(), nil))
	if err != nil {
		return nil, fmt.Errorf("searching for groups under %s: %w", ss.config.GroupBaseDN, err)
	}
	return entries, nil
}

func (ss *session) searchOUs() ([]*goldap.Entry, error) {
	entries, err := ss.d.search(goldap.NewSearchRequest(ss.config.OUBaseDN, goldap.ScopeWholeSubtree, goldap.NeverDerefAliases, 0, 0, false,
		and("(objectClass=organizationalUnit)", ss.config.OUFilter), []string{"ou", "description", ss.f.idAttr}, nil))
	if err != nil {
		return nil, fmt.Errorf("searching for organisational units under %s: %w", ss.config.OUBaseDN, err)
	}
	return entries, nil
}

// readEntry reads one entry's given attributes, or nil if it does not exist.
func (ss *session) readEntry(dn string, attrs []string) (*goldap.Entry, error) {
	entries, err := ss.d.search(goldap.NewSearchRequest(dn, goldap.ScopeBaseObject, goldap.NeverDerefAliases, 0, 0, false,
		"(objectClass=*)", attrs, nil))
	if ldapCode(err) == goldap.LDAPResultNoSuchObject {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", dn, err)
	}
	if len(entries) != 1 {
		return nil, nil
	}
	return entries[0], nil
}

// findLogin looks a person up by sign-in name (uid, or sAMAccountName in Active Directory) under the user base DN. It returns nil when no entry or more than one has the name, since then the name does not say who is meant.
func (ss *session) findLogin(login string, attrs []string) (*goldap.Entry, error) {
	filter := "(" + ss.f.loginAttr + "=" + goldap.EscapeFilter(login) + ")"
	entries, err := ss.d.search(goldap.NewSearchRequest(ss.config.UserBaseDN, goldap.ScopeWholeSubtree, goldap.NeverDerefAliases, 2, 0, false,
		filter, attrs, nil))
	if ldapCode(err) == goldap.LDAPResultSizeLimitExceeded {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("looking up %s=%s under %s: %w", ss.f.loginAttr, login, ss.config.UserBaseDN, err)
	}
	if len(entries) != 1 {
		return nil, nil
	}
	return entries[0], nil
}

// person is a member or owner as recorded: display name and email only.
type person struct {
	DN          string
	DisplayName string
	Mail        string
}

func personOf(e *goldap.Entry) person {
	name := oneLine(e.GetAttributeValue("displayName"))
	if name == "" {
		name = oneLine(e.GetAttributeValue("cn"))
	}
	return person{DN: e.DN, DisplayName: name, Mail: oneLine(e.GetAttributeValue("mail"))}
}

// line is how a member is recorded: "Display Name <email>", or either alone.
func (p person) line() string {
	switch {
	case p.DisplayName == "":
		return p.Mail
	case p.Mail == "":
		return p.DisplayName
	}
	return p.DisplayName + " <" + p.Mail + ">"
}

// people resolves members and owners, each DN or sign-in name read once per run.
type people struct {
	ss      *session
	byDN    map[string]*person
	byLogin map[string]*person
}

func newPeople(ss *session) *people {
	return &people{ss: ss, byDN: map[string]*person{}, byLogin: map[string]*person{}}
}

// dn resolves a DN to a person, or nil when the entry is gone or is itself a group.
func (pp *people) dn(dn string) (*person, error) {
	k, err := key(dn)
	if err != nil {
		return nil, err
	}
	if p, ok := pp.byDN[k]; ok {
		return p, nil
	}
	e, err := pp.ss.readEntry(dn, personAttrs)
	if err != nil {
		return nil, err
	}
	var p *person
	if e != nil && !pp.ss.f.isGroup(e.GetAttributeValues("objectClass")) {
		v := personOf(e)
		p = &v
	}
	pp.byDN[k] = p
	return p, nil
}

// login resolves a sign-in name, as a posixGroup's memberUid holds, to a person, or nil.
func (pp *people) login(name string) (*person, error) {
	if p, ok := pp.byLogin[name]; ok {
		return p, nil
	}
	e, err := pp.ss.findLogin(name, personAttrs)
	if err != nil {
		return nil, err
	}
	var p *person
	if e != nil && !pp.ss.f.isGroup(e.GetAttributeValues("objectClass")) {
		v := personOf(e)
		p = &v
	}
	pp.byLogin[name] = p
	return p, nil
}

// group is a group entry as read, with its member values in full.
type group struct {
	entry     *goldap.Entry
	key       string
	class     string
	memberDNs []string
	// memberDNKeys holds the key of each memberDNs value, in the same order.
	memberDNKeys []string
	memberUIDs   []string
}

// readGroup collects a group's members, reading the rest of a ranged attribute from Active Directory.
func (ss *session) readGroup(e *goldap.Entry) (*group, error) {
	k, err := key(e.DN)
	if err != nil {
		return nil, fmt.Errorf("the directory sent a group with a bad DN: %w", err)
	}
	g := &group{entry: e, key: k, class: ss.f.groupClass(e.GetAttributeValues("objectClass"))}
	for _, attr := range ss.f.memberDNAttrs {
		values, err := allValues(ss.d, e, attr)
		if err != nil {
			return nil, err
		}
		for _, v := range values {
			mk, err := key(memberDN(v))
			if err != nil {
				// A value that is not a DN names no one; skipping it keeps one bad value from failing the run.
				log.Warn().Str("group", oneLine(e.DN)).Str("attribute", attr).Msg("skipping a member value that is not a DN")
				continue
			}
			g.memberDNs = append(g.memberDNs, memberDN(v))
			g.memberDNKeys = append(g.memberDNKeys, mk)
		}
	}
	if ss.f.memberUIDAttr != "" {
		g.memberUIDs = e.GetEqualFoldAttributeValues(ss.f.memberUIDAttr)
	}
	return g, nil
}

// memberDN strips the optional UID suffix a uniqueMember value may carry, as in cn=Ada,dc=example#'0101'B.
func memberDN(v string) string {
	if i := strings.LastIndex(v, "#'"); i > 0 && strings.HasSuffix(v, "'B") {
		return v[:i]
	}
	return v
}

// adGroupType decodes Active Directory's groupType: bit 0x80000000 marks a security group, and 0x2, 0x4 and 0x8 the global, domain local and universal scopes.
func adGroupType(raw string) (kind, scope string) {
	n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || raw == "" {
		return "", ""
	}
	v := uint32(n) // #nosec G115 -- groupType is a signed 32-bit value; its bits are what matter
	kind = "distribution"
	if v&0x80000000 != 0 {
		kind = "security"
	}
	switch {
	case v&0x2 != 0:
		scope = "global"
	case v&0x4 != 0:
		scope = "domain_local"
	case v&0x8 != 0:
		scope = "universal"
	}
	return kind, scope
}

// Discover catalogues the directory. Any read that fails fails the run, so a denied or broken search never sends groups with fields missing or reads as their removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	ss, err := s.open(config)
	if err != nil {
		return nil, err
	}
	defer ss.d.close()
	b := newBuilder(config)

	var kept []*goldap.Entry
	if config.IncludeOUs {
		ous, err := ss.searchOUs()
		if err != nil {
			return nil, err
		}
		for _, e := range ous {
			k, err := key(e.DN)
			if err != nil {
				return nil, fmt.Errorf("the directory sent an organisational unit with a bad DN: %w", err)
			}
			if !b.included(ouName(e)) {
				continue
			}
			kept = append(kept, e)
			b.ouMRN[k] = b.assetMRN(ss, ouType, e)
		}
	}

	entries, err := ss.searchGroups()
	if err != nil {
		return nil, err
	}
	var groups []*group
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !b.included(groupName(e)) {
			continue
		}
		g, err := ss.readGroup(e)
		if err != nil {
			return nil, err
		}
		groups = append(groups, g)
		b.groupMRN[g.key] = b.assetMRN(ss, groupType, e)
	}

	for _, e := range kept {
		b.addOU(e)
	}
	pp := newPeople(ss)
	for _, g := range groups {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := b.addGroup(ss, pp, g); err != nil {
			return nil, err
		}
	}

	if b.namedByDN > 0 {
		log.Warn().Str("directory", ss.f.name).Int("entries", b.namedByDN).
			Msgf("entries without %s are named by their DN, so renaming or moving one replaces its asset", ss.f.idAttr)
	}
	log.Info().
		Str("directory", ss.f.name).
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Msg("LDAP discovery completed")
	return b.result, nil
}

// assetMRN names an entry by its permanent ID, so renaming or moving it in the directory keeps its asset. An entry without one, on a server too old to keep it, is named by its normalised DN instead.
func (b *builder) assetMRN(ss *session, assetType string, e *goldap.Entry) string {
	if id := ss.f.entryID(e); id != "" {
		return b.config.AssetMRN(assetType, provider, id)
	}
	b.namedByDN++
	return b.config.AssetMRN(assetType, provider, mustCanonical(e.DN))
}

// mustCanonical is canonical for a DN already checked with key.
func mustCanonical(dn string) string {
	c, _ := canonical(dn)
	return c
}

// builder turns what was read into assets and edges.
type builder struct {
	config   *Config
	result   *pluginsdk.DiscoveryResult
	ouMRN    map[string]string
	groupMRN map[string]string
	edges    map[string]bool
	// namedByDN counts entries without a permanent ID, warned about once per run.
	namedByDN int
}

func newBuilder(config *Config) *builder {
	return &builder{
		config:   config,
		result:   &pluginsdk.DiscoveryResult{},
		ouMRN:    map[string]string{},
		groupMRN: map[string]string{},
		edges:    map[string]bool{},
	}
}

// containedBy draws the CONTAINS edge from the organisational unit an entry sits directly in, when that unit is catalogued.
func (b *builder) containedBy(dn, mrn string) {
	if parent := b.ouMRN[parentKey(dn)]; parent != "" {
		b.edge(parent, mrn, "CONTAINS")
	}
}

func (b *builder) addOU(e *goldap.Entry) {
	k, _ := key(e.DN)
	mrn := b.ouMRN[k]
	metadata := map[string]any{"dn": oneLine(e.DN)}
	b.add(ouType, ouName(e), mrn, description(e), metadata)
	b.containedBy(e.DN, mrn)
}

func (b *builder) included(name string) bool {
	return b.config.Filter == nil || pluginsdk.ShouldIncludeResource(name, *b.config.Filter)
}

func description(e *goldap.Entry) string {
	return capText(oneLine(strings.Join(e.GetAttributeValues("description"), " ")), 4096)
}

func ouName(e *goldap.Entry) string {
	if n := oneLine(rdnValue(e.DN, "ou")); n != "" {
		return n
	}
	return oneLine(e.GetAttributeValue("ou"))
}

func groupName(e *goldap.Entry) string {
	if n := oneLine(rdnValue(e.DN, "cn")); n != "" {
		return n
	}
	return oneLine(e.GetAttributeValue("cn"))
}

func (b *builder) addGroup(ss *session, pp *people, g *group) error {
	e := g.entry
	name := groupName(e)
	mrn := b.groupMRN[g.key]
	metadata := map[string]any{"dn": oneLine(e.DN)}
	putIf(metadata, "object_class", g.class)
	if ss.f.name == flavourAD {
		kind, scope := adGroupType(e.GetAttributeValue("groupType"))
		putIf(metadata, "group_type", kind)
		putIf(metadata, "group_scope", scope)
	}
	putIf(metadata, "gid_number", oneLine(e.GetAttributeValue("gidNumber")))
	putIf(metadata, "mail", oneLine(e.GetAttributeValue("mail")))

	owners, err := ownerNames(pp, e.GetEqualFoldAttributeValues(ss.f.ownerAttr))
	if err != nil {
		return err
	}
	putIf(metadata, "managed_by", strings.Join(owners, ", "))

	// Nested groups feed the group they belong to; everything else that is a member is a person.
	var personDNs []string
	for i, mk := range g.memberDNKeys {
		if child, ok := b.groupMRN[mk]; ok {
			b.edge(child, mrn, "FEEDS")
			continue
		}
		personDNs = append(personDNs, g.memberDNs[i])
	}
	if b.config.IncludeMembers {
		lines, truncated, err := memberLines(pp, personDNs, g.memberUIDs, b.config.MaxMembers)
		if err != nil {
			return err
		}
		if len(lines) > 0 {
			metadata["members"] = lines
		}
		if truncated {
			metadata["members_truncated"] = true
		}
	}
	b.add(groupType, name, mrn, description(e), metadata)
	b.containedBy(e.DN, mrn)
	return nil
}

// ownerNames resolves owner DNs to display names, sorted. An owner whose entry is gone is left out.
func ownerNames(pp *people, dns []string) ([]string, error) {
	var names []string
	for _, dn := range dns {
		p, err := pp.dn(dn)
		if err != nil {
			return nil, err
		}
		if p != nil && p.DisplayName != "" && !slices.Contains(names, p.DisplayName) {
			names = append(names, p.DisplayName)
		}
	}
	slices.Sort(names)
	return names, nil
}

// memberLines resolves up to max members, taking DNs and sign-in names in sorted order so the same members are kept on every run, and says whether there were more. Members whose entries are gone or that cannot be told apart are left out.
func memberLines(pp *people, dns, uids []string, limit int) ([]string, bool, error) {
	type ref struct {
		dn, uid string
	}
	var refs []ref
	seen := map[string]bool{}
	for _, dn := range dns {
		k, _ := key(dn)
		if !seen[k] {
			seen[k] = true
			refs = append(refs, ref{dn: dn})
		}
	}
	for _, u := range uids {
		if u != "" && !seen["uid:"+u] {
			seen["uid:"+u] = true
			refs = append(refs, ref{uid: u})
		}
	}
	slices.SortFunc(refs, func(a, b ref) int {
		return strings.Compare(strings.ToLower(a.dn)+"\x00"+a.uid, strings.ToLower(b.dn)+"\x00"+b.uid)
	})
	truncated := false
	if len(refs) > limit {
		refs, truncated = refs[:limit], true
	}
	var lines []string
	listed := map[string]bool{}
	for _, r := range refs {
		var p *person
		var err error
		if r.dn != "" {
			p, err = pp.dn(r.dn)
		} else {
			p, err = pp.login(r.uid)
		}
		if err != nil {
			return nil, false, err
		}
		if p == nil {
			continue
		}
		pk, _ := key(p.DN)
		if l := p.line(); l != "" && !listed[pk] {
			listed[pk] = true
			lines = append(lines, l)
		}
	}
	slices.Sort(lines)
	return lines, truncated, nil
}

func (b *builder) edge(source, target, kind string) {
	k := source + " " + kind + " " + target
	if source == "" || target == "" || source == target || b.edges[k] {
		return
	}
	b.edges[k] = true
	b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: kind})
}

func (b *builder) add(assetType, name, mrn, description string, metadata map[string]any) {
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(b.config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
	if description != "" {
		asset.Description = &description
	}
	b.result.Assets = append(b.result.Assets, asset)
}

func putIf(m map[string]any, k, value string) {
	if value != "" {
		m[k] = value
	}
}
