package ldap

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	ber "github.com/go-asn1-ber/asn1-ber"
	goldap "github.com/go-ldap/ldap/v3"
)

// fakeDir is an in-memory directory: entries keyed by DN, searched by base, scope and filter (and, or, not, equality and presence, case-insensitively) and changed by modify, the way OpenLDAP and Active Directory answer the requests the plugin makes. It records every search, so tests can check that only the attributes the plugin may read are asked for.
type fakeDir struct {
	t        *testing.T
	entries  []*goldap.Entry
	rootDSE  *goldap.Entry
	searches []*goldap.SearchRequest
	modifies []*goldap.ModifyRequest
	// failOn makes a search whose filter contains the text fail with the given LDAP result code.
	failOn   string
	failCode uint16
	// ranges serves the named attribute of an entry in Active Directory's ranged form, rangeSize values at a time.
	ranges    map[string]string
	rangeSize int
	closed    bool
}

func newFakeDir(t *testing.T, entries ...*goldap.Entry) *fakeDir {
	return &fakeDir{t: t, entries: entries, rootDSE: entry("", map[string][]string{"supportedLDAPVersion": {"3"}})}
}

func entry(dn string, attrs map[string][]string) *goldap.Entry {
	names := make([]string, 0, len(attrs))
	for k := range attrs {
		names = append(names, k)
	}
	slices.Sort(names)
	e := &goldap.Entry{DN: dn}
	for _, n := range names {
		a := &goldap.EntryAttribute{Name: n, Values: attrs[n]}
		for _, v := range attrs[n] {
			a.ByteValues = append(a.ByteValues, []byte(v))
		}
		e.Attributes = append(e.Attributes, a)
	}
	return e
}

func (f *fakeDir) find(dn string) *goldap.Entry {
	k, err := key(dn)
	if err != nil {
		return nil
	}
	for _, e := range f.entries {
		if ek, _ := key(e.DN); ek == k {
			return e
		}
	}
	return nil
}

func (f *fakeDir) search(req *goldap.SearchRequest) ([]*goldap.Entry, error) {
	f.searches = append(f.searches, req)
	if f.failOn != "" && strings.Contains(req.Filter, f.failOn) {
		return nil, goldap.NewError(f.failCode, fmt.Errorf("refused"))
	}
	packet, err := goldap.CompileFilter(req.Filter)
	if err != nil {
		f.t.Fatalf("the plugin sent a bad filter %q: %v", req.Filter, err)
	}
	if req.BaseDN == "" && req.Scope == goldap.ScopeBaseObject {
		return []*goldap.Entry{project(f.rootDSE, req.Attributes)}, nil
	}
	base, err := goldap.ParseDN(req.BaseDN)
	if err != nil {
		f.t.Fatalf("the plugin searched a bad base %q: %v", req.BaseDN, err)
	}
	if f.find(req.BaseDN) == nil {
		return nil, goldap.NewError(goldap.LDAPResultNoSuchObject, fmt.Errorf("no such object"))
	}
	var out []*goldap.Entry
	for _, e := range f.entries {
		dn, _ := goldap.ParseDN(e.DN)
		in := false
		switch req.Scope {
		case goldap.ScopeBaseObject:
			in = base.EqualFold(dn)
		case goldap.ScopeSingleLevel:
			in = len(dn.RDNs) == len(base.RDNs)+1 && base.AncestorOfFold(dn)
		case goldap.ScopeWholeSubtree:
			in = base.EqualFold(dn) || base.AncestorOfFold(dn)
		}
		if in && matches(f.t, packet, e) {
			out = append(out, f.ranged(project(e, req.Attributes), req.Attributes))
		}
	}
	if req.SizeLimit > 0 && len(out) > req.SizeLimit {
		return out[:req.SizeLimit], goldap.NewError(goldap.LDAPResultSizeLimitExceeded, fmt.Errorf("size limit"))
	}
	return out, nil
}

// project keeps only the attributes asked for; "1.1" asks for none.
func project(e *goldap.Entry, attrs []string) *goldap.Entry {
	out := &goldap.Entry{DN: e.DN}
	for _, a := range e.Attributes {
		for _, want := range attrs {
			base, _, _ := strings.Cut(want, ";")
			if strings.EqualFold(a.Name, base) {
				out.Attributes = append(out.Attributes, &goldap.EntryAttribute{Name: a.Name, Values: slices.Clone(a.Values), ByteValues: slices.Clone(a.ByteValues)})
				break
			}
		}
	}
	return out
}

// ranged serves a large attribute as Active Directory does: member;range=0-(n-1) on the first read, and the range asked for after that.
func (f *fakeDir) ranged(e *goldap.Entry, attrs []string) *goldap.Entry {
	attr, ok := f.ranges[strings.ToLower(e.DN)]
	if !ok {
		return e
	}
	start := 0
	for _, want := range attrs {
		if m := rangedAttr.FindStringSubmatch(want); m != nil && strings.EqualFold(m[1], attr) {
			start, _ = strconv.Atoi(m[2])
		}
	}
	for _, a := range e.Attributes {
		if !strings.EqualFold(a.Name, attr) {
			continue
		}
		end := min(start+f.rangeSize, len(a.Values))
		last := fmt.Sprint(end - 1)
		if end == len(a.Values) {
			last = "*"
		}
		a.Name = fmt.Sprintf("%s;range=%d-%s", attr, start, last)
		a.Values = a.Values[start:end]
	}
	return e
}

func matches(t *testing.T, p *ber.Packet, e *goldap.Entry) bool {
	switch p.Tag {
	case goldap.FilterAnd:
		for _, c := range p.Children {
			if !matches(t, c, e) {
				return false
			}
		}
		return true
	case goldap.FilterOr:
		for _, c := range p.Children {
			if matches(t, c, e) {
				return true
			}
		}
		return false
	case goldap.FilterNot:
		return !matches(t, p.Children[0], e)
	case goldap.FilterPresent:
		attr := p.Data.String()
		return strings.EqualFold(attr, "objectClass") || len(e.GetEqualFoldAttributeValues(attr)) > 0
	case goldap.FilterEqualityMatch:
		attr, want := p.Children[0].Value.(string), p.Children[1].Value.(string)
		for _, v := range e.GetEqualFoldAttributeValues(attr) {
			if strings.EqualFold(v, want) {
				return true
			}
			if vk, err := key(v); err == nil {
				if wk, err := key(want); err == nil && vk == wk {
					return true
				}
			}
		}
		return false
	}
	t.Fatalf("the fake does not evaluate filter tag %d", p.Tag)
	return false
}

func (f *fakeDir) modify(req *goldap.ModifyRequest) error {
	f.modifies = append(f.modifies, req)
	e := f.find(req.DN)
	if e == nil {
		return goldap.NewError(goldap.LDAPResultNoSuchObject, fmt.Errorf("no such object"))
	}
	for _, c := range req.Changes {
		attr := c.Modification.Type
		var a *goldap.EntryAttribute
		for _, x := range e.Attributes {
			if strings.EqualFold(x.Name, attr) {
				a = x
			}
		}
		switch c.Operation {
		case goldap.AddAttribute:
			if a == nil {
				a = &goldap.EntryAttribute{Name: attr}
				e.Attributes = append(e.Attributes, a)
			}
			for _, v := range c.Modification.Vals {
				if slices.ContainsFunc(a.Values, func(x string) bool { return strings.EqualFold(x, v) }) {
					return goldap.NewError(goldap.LDAPResultAttributeOrValueExists, fmt.Errorf("value exists"))
				}
				a.Values = append(a.Values, v)
			}
		case goldap.DeleteAttribute:
			for _, v := range c.Modification.Vals {
				i := -1
				if a != nil {
					i = slices.IndexFunc(a.Values, func(x string) bool { return strings.EqualFold(x, v) })
				}
				if i < 0 {
					return goldap.NewError(goldap.LDAPResultNoSuchAttribute, fmt.Errorf("no such value"))
				}
				a.Values = slices.Delete(a.Values, i, i+1)
			}
		default:
			f.t.Fatalf("the plugin sent modify operation %d", c.Operation)
		}
	}
	return nil
}

func (f *fakeDir) close() { f.closed = true }

// requestedAttrs is every attribute any search asked for, lower-cased.
func (f *fakeDir) requestedAttrs() []string {
	var out []string
	for _, s := range f.searches {
		for _, a := range s.Attributes {
			base, _, _ := strings.Cut(strings.ToLower(a), ";")
			if !slices.Contains(out, base) {
				out = append(out, base)
			}
		}
	}
	slices.Sort(out)
	return out
}

func sourceFor(f *fakeDir) *Source {
	return &Source{dial: func(*Config) (directory, error) { return f, nil }}
}
