package ldap

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	goldap "github.com/go-ldap/ldap/v3"
)

const (
	// pageSize is the paged results control's page size on every search. It stays under Active Directory's default MaxPageSize of 1000.
	pageSize = 500
	// timeout bounds dialling and each request.
	timeout = 30 * time.Second
	// adCapability is LDAP_CAP_ACTIVE_DIRECTORY_OID, which only Active Directory and AD LDS list in the root DSE's supportedCapabilities.
	adCapability = "1.2.840.113556.1.4.800"
)

// directory is the part of an LDAP connection the plugin uses. The real one is a go-ldap connection; tests use an in-memory directory.
type directory interface {
	// search runs a search with the paged results control and returns every entry, or an error if any page failed.
	search(req *goldap.SearchRequest) ([]*goldap.Entry, error)
	modify(req *goldap.ModifyRequest) error
	close()
}

type conn struct{ c *goldap.Conn }

func (c *conn) search(req *goldap.SearchRequest) ([]*goldap.Entry, error) {
	res, err := c.c.SearchWithPaging(req, pageSize)
	if err != nil {
		return nil, err
	}
	return res.Entries, nil
}

func (c *conn) modify(req *goldap.ModifyRequest) error { return c.c.Modify(req) }

func (c *conn) close() { _ = c.c.Close() }

// endpoint is a parsed server URL.
type endpoint struct {
	scheme string
	host   string
	port   string
}

func (e endpoint) String() string { return e.scheme + "://" + net.JoinHostPort(e.host, e.port) }

// parseURL accepts ldap://host[:port] or ldaps://host[:port] with nothing after the address.
func parseURL(raw string) (endpoint, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return endpoint{}, fmt.Errorf("url %q is not an LDAP URL such as ldaps://ldap.example.com", raw)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "ldap" && scheme != "ldaps" {
		return endpoint{}, fmt.Errorf("url %q must start with ldap:// or ldaps://", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return endpoint{}, fmt.Errorf("url %q must be the server's address alone; set the base DN in base_dn", raw)
	}
	port := u.Port()
	if port == "" {
		port = "389"
		if scheme == "ldaps" {
			port = "636"
		}
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return endpoint{}, fmt.Errorf("url %q has an invalid port", raw)
	}
	return endpoint{scheme: scheme, host: strings.ToLower(u.Hostname()), port: port}, nil
}

// loopback says whether a host is this machine, where a password sent without TLS never crosses a network.
func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// encrypted says whether the config protects the bind password with TLS.
func (c *Config) encrypted(e endpoint) bool {
	return e.scheme == "ldaps" || c.StartTLS
}

func (c *Config) tlsConfig(e endpoint) (*tls.Config, error) {
	tc := &tls.Config{ServerName: e.host, MinVersion: tls.VersionTLS12}
	if c.CACertificate != "" {
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM([]byte(c.CACertificate)) {
			return nil, errors.New("ca_certificate holds no PEM certificate")
		}
		tc.RootCAs = pool
	}
	return tc, nil
}

// dial connects, upgrades to TLS where the config asks for it and binds.
func dial(c *Config) (directory, error) {
	e, err := parseURL(c.URL)
	if err != nil {
		return nil, err
	}
	tc, err := c.tlsConfig(e)
	if err != nil {
		return nil, err
	}
	lc, err := goldap.DialURL(e.String(), goldap.DialWithDialer(&net.Dialer{Timeout: timeout}), goldap.DialWithTLSConfig(tc))
	if err != nil {
		return nil, fmt.Errorf("connecting to %s: %w", e, err)
	}
	lc.SetTimeout(timeout)
	if e.scheme == "ldap" && c.StartTLS {
		if err := lc.StartTLS(tc); err != nil {
			_ = lc.Close()
			return nil, fmt.Errorf("starting TLS with %s: %w", e, err)
		}
	}
	if err := lc.Bind(c.BindDN, c.BindPassword); err != nil {
		_ = lc.Close()
		return nil, fmt.Errorf("binding to %s as %s: %w", e, c.BindDN, err)
	}
	return &conn{c: lc}, nil
}

// flavour is what differs between directory servers: the classes that make an entry a group, the attributes that list members, the attribute naming a group's owner and the attribute a person's sign-in name is in.
type flavour struct {
	name         string
	groupClasses []string
	// memberDNAttrs list members by DN; memberUIDAttr, when set, lists them by sign-in name.
	memberDNAttrs []string
	memberUIDAttr string
	ownerAttr     string
	loginAttr     string
	// idAttr is the operational attribute holding an entry's permanent ID, which survives renames and moves.
	idAttr string
}

const (
	flavourOpenLDAP = "openldap"
	flavourAD       = "active_directory"
)

var flavours = map[string]flavour{
	flavourOpenLDAP: {
		name:          flavourOpenLDAP,
		groupClasses:  []string{"groupOfNames", "groupOfUniqueNames", "posixGroup"},
		memberDNAttrs: []string{"member", "uniqueMember"},
		memberUIDAttr: "memberUid",
		ownerAttr:     "owner",
		loginAttr:     "uid",
		idAttr:        "entryUUID",
	},
	flavourAD: {
		name:          flavourAD,
		groupClasses:  []string{"group"},
		memberDNAttrs: []string{"member"},
		ownerAttr:     "managedBy",
		loginAttr:     "sAMAccountName",
		idAttr:        "objectGUID",
	},
}

// uuidForm matches a UUID in its canonical string form, as OpenLDAP writes entryUUID.
var uuidForm = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// entryID is an entry's permanent ID in canonical lower-case UUID form: entryUUID in OpenLDAP, and objectGUID in Active Directory decoded from its binary form. It is "" when the entry has none or the value is malformed.
func (f flavour) entryID(e *goldap.Entry) string {
	switch f.idAttr {
	case "objectGUID":
		return guidString(e.GetEqualFoldRawAttributeValue(f.idAttr))
	case "entryUUID":
		if v := strings.TrimSpace(e.GetEqualFoldAttributeValue(f.idAttr)); uuidForm.MatchString(v) {
			return strings.ToLower(v)
		}
	}
	return ""
}

// guidString decodes Active Directory's 16-byte objectGUID to its canonical string. The first three fields are stored little-endian and the last eight bytes in order, so bytes 00 11 22 33 44 55 66 77 88 99 aa bb cc dd ee ff read as 33221100-5544-7766-8899-aabbccddeeff.
func guidString(b []byte) string {
	if len(b) != 16 {
		return ""
	}
	return fmt.Sprintf("%08x-%04x-%04x-%x-%x",
		binary.LittleEndian.Uint32(b[0:4]), binary.LittleEndian.Uint16(b[4:6]), binary.LittleEndian.Uint16(b[6:8]), b[8:10], b[10:16])
}

// groupFilter matches the flavour's groups, narrowed by an extra filter from the config.
func (f flavour) groupFilter(extra string) string {
	var b strings.Builder
	b.WriteString("(|")
	for _, c := range f.groupClasses {
		b.WriteString("(objectClass=" + c + ")")
	}
	b.WriteString(")")
	return and(b.String(), extra)
}

// isGroup says whether an entry's object classes make it a group of this flavour.
func (f flavour) isGroup(classes []string) bool {
	return f.groupClass(classes) != ""
}

// groupClass is the first of the flavour's group classes the entry has, in the flavour's order, so a groupOfNames that is also a posixGroup is changed through member.
func (f flavour) groupClass(classes []string) string {
	for _, want := range f.groupClasses {
		for _, c := range classes {
			if strings.EqualFold(c, want) {
				return want
			}
		}
	}
	return ""
}

// memberAttr is the attribute that lists a group's members for a group class, and whether it holds DNs.
func memberAttr(class string) (string, bool) {
	switch class {
	case "groupOfUniqueNames":
		return "uniqueMember", true
	case "posixGroup":
		return "memberUid", false
	}
	return "member", true
}

func and(filter, extra string) string {
	if extra == "" {
		return filter
	}
	return "(&" + filter + extra + ")"
}

// detect reads the root DSE and says whether the server is Active Directory.
func detect(d directory) (flavour, error) {
	entries, err := d.search(goldap.NewSearchRequest("", goldap.ScopeBaseObject, goldap.NeverDerefAliases, 0, 0, false,
		"(objectClass=*)", []string{"supportedCapabilities"}, nil))
	if err != nil {
		return flavour{}, fmt.Errorf("reading the root DSE: %w", err)
	}
	if len(entries) == 1 && slices.Contains(entries[0].GetAttributeValues("supportedCapabilities"), adCapability) {
		return flavours[flavourAD], nil
	}
	return flavours[flavourOpenLDAP], nil
}

// canonical is a DN in the normal form go-ldap gives it: attribute types lower-cased, values escaped, no spaces between RDNs. Two spellings of one DN compare equal once each is lower-cased too.
func canonical(dn string) (string, error) {
	parsed, err := goldap.ParseDN(dn)
	if err != nil {
		return "", fmt.Errorf("%q is not a DN: %w", dn, err)
	}
	if len(parsed.RDNs) == 0 {
		return "", fmt.Errorf("%q is not a DN", dn)
	}
	return parsed.String(), nil
}

// key is the form DNs are compared in.
func key(dn string) (string, error) {
	c, err := canonical(dn)
	return strings.ToLower(c), err
}

// parentKey is the key of a DN's parent, or "" for a DN with one RDN.
func parentKey(dn string) string {
	parsed, err := goldap.ParseDN(dn)
	if err != nil || len(parsed.RDNs) < 2 {
		return ""
	}
	return strings.ToLower((&goldap.DN{RDNs: parsed.RDNs[1:]}).String())
}

// rdnValue is the value of a DN's first RDN when it is of the given type, such as Finance for cn=Finance,ou=Groups.
func rdnValue(dn, attr string) string {
	parsed, err := goldap.ParseDN(dn)
	if err != nil || len(parsed.RDNs) == 0 {
		return ""
	}
	for _, a := range parsed.RDNs[0].Attributes {
		if strings.EqualFold(a.Type, attr) {
			return a.Value
		}
	}
	return ""
}

// rangedAttr matches an attribute Active Directory returned in part, such as member;range=0-1499, because it has more values than MaxValRange.
var rangedAttr = regexp.MustCompile(`(?i)^([a-z0-9-]+);range=(\d+)-(\d+|\*)$`)

// maxRangeReads bounds the follow-up reads of one ranged attribute: at AD's default of 1,500 values a read, this covers a group of three million members.
const maxRangeReads = 2000

// allValues returns every value of attr on an entry. Active Directory returns at most MaxValRange values of a multi-valued attribute (1,500 by default) and names the attribute member;range=0-1499; the rest are read by asking for the next range until the server answers with a range ending in *.
func allValues(d directory, entry *goldap.Entry, attr string) ([]string, error) {
	values := entry.GetEqualFoldAttributeValues(attr)
	var next int
	ranged := false
	for _, a := range entry.Attributes {
		m := rangedAttr.FindStringSubmatch(a.Name)
		if m == nil || !strings.EqualFold(m[1], attr) {
			continue
		}
		values = append(values, a.Values...)
		if m[3] == "*" {
			return values, nil
		}
		end, _ := strconv.Atoi(m[3])
		next, ranged = end+1, true
	}
	if !ranged {
		return values, nil
	}
	for range maxRangeReads {
		want := fmt.Sprintf("%s;range=%d-*", attr, next)
		entries, err := d.search(goldap.NewSearchRequest(entry.DN, goldap.ScopeBaseObject, goldap.NeverDerefAliases, 0, 0, false,
			"(objectClass=*)", []string{want}, nil))
		if err != nil {
			return nil, fmt.Errorf("reading %s of %s: %w", attr, entry.DN, err)
		}
		if len(entries) != 1 {
			return nil, fmt.Errorf("reading %s of %s: the entry is gone", attr, entry.DN)
		}
		done, got := true, false
		for _, a := range entries[0].Attributes {
			m := rangedAttr.FindStringSubmatch(a.Name)
			if m == nil || !strings.EqualFold(m[1], attr) {
				continue
			}
			got = true
			values = append(values, a.Values...)
			if m[3] != "*" {
				end, _ := strconv.Atoi(m[3])
				if end < next {
					return nil, fmt.Errorf("reading %s of %s: the server went back to value %d", attr, entry.DN, end)
				}
				next, done = end+1, false
			}
		}
		if !got {
			return nil, fmt.Errorf("reading %s of %s: the server stopped sending values at %d", attr, entry.DN, next)
		}
		if done {
			return values, nil
		}
	}
	return nil, fmt.Errorf("reading %s of %s: more than %d ranges", attr, entry.DN, maxRangeReads)
}

// ldapCode is the LDAP result code of an error, or 0.
func ldapCode(err error) uint16 {
	var e *goldap.Error
	if errors.As(err, &e) {
		return e.ResultCode
	}
	return 0
}

// oneLine drops control characters and folds whitespace, so text from the directory cannot forge log lines or break a list.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
