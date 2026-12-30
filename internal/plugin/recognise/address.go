package recognise

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/plugin/community"
)

const (
	// Account stands in a form for the name of whoever has an account, one part of the host or of the path.
	Account = "{account}"
	// maxAddresses is how many forms a plugin may declare.
	maxAddresses = 10
	// maxParts is how much of a path Marmot keeps to compare a form with.
	maxParts = 2
)

// Address is a form of web addresses, those that lie under a path of a host.
type Address struct {
	// Host is the whole host, or what follows the account's name and a dot.
	Host string
	// AnyHost says that the host starts with the name of an account.
	AnyHost bool
	// Parts are the first one or two of the path, one of which may be Account.
	Parts []string
}

var (
	hostForm = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])$`)
	partForm = regexp.MustCompile(`^[A-Za-z0-9_~-][A-Za-z0-9._~-]{0,63}$`)
)

// ParseAddress reads a form such as docs.google.com/document/d/ or {account}.atlassian.net/browse/. A form always names a part of the path, since a whole host mostly holds help and prices beside what a plugin reads.
func ParseAddress(form string) (Address, error) {
	host, path, _ := strings.Cut(form, "/")
	path, below := strings.CutSuffix(path, "/")
	if !below || path == "" {
		return Address{}, fmt.Errorf("%q does not name a path and end in a slash", form)
	}
	a := Address{Parts: strings.Split(path, "/")}
	a.Host, a.AnyHost = strings.CutPrefix(host, Account+".")
	switch {
	case !hostForm.MatchString(a.Host):
		return Address{}, fmt.Errorf("%q does not start with a host", form)
	case strings.HasPrefix(a.Host, "www."):
		return Address{}, fmt.Errorf("%q has a www, which Marmot leaves out of addresses", form)
	case len(a.Parts) > maxParts:
		return Address{}, fmt.Errorf("%q has more than %d parts of a path, and Marmot keeps no more", form, maxParts)
	}
	if suffix := community.WildcardSuffix(a.Host); suffix != "" {
		return Address{}, fmt.Errorf("%q would hold every name under the public suffix %q, where anyone can register a name", form, suffix)
	}
	accounts := 0
	if a.AnyHost {
		accounts++
	}
	for _, p := range a.Parts {
		if p == Account {
			accounts++
		} else if !partForm.MatchString(p) {
			return Address{}, fmt.Errorf("%q is not a part of a path", p)
		}
	}
	if accounts > 1 {
		return Address{}, fmt.Errorf("%q names an account twice", form)
	}
	return a, nil
}

// Holds reports whether a host is one of the form's, and the name of the account in it.
func (a Address) Holds(host string) (account string, ok bool) {
	if !a.AnyHost {
		return "", host == a.Host
	}
	account, ok = strings.CutSuffix(host, "."+a.Host)
	return account, ok && account != "" && !strings.Contains(account, ".")
}

// Overlaps reports whether one address could be of both forms.
func (a Address) Overlaps(b Address) bool {
	same := a.Host == b.Host
	if a.AnyHost && !b.AnyHost {
		_, same = a.Holds(b.Host)
	} else if b.AnyHost && !a.AnyHost {
		_, same = b.Holds(a.Host)
	}
	if !same {
		return false
	}
	for i := range min(len(a.Parts), len(b.Parts)) {
		if a.Parts[i] != Account && b.Parts[i] != Account && a.Parts[i] != b.Parts[i] {
			return false
		}
	}
	return true
}

// Forms returns the forms of web addresses that the plugin's own things are at.
func (d *Declaration) Forms() ([]Address, error) {
	if len(d.Addresses) > maxAddresses {
		return nil, fmt.Errorf("more than %d addresses", maxAddresses)
	}
	var out []Address
	for _, form := range d.Addresses {
		a, err := ParseAddress(form)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(out, a.Overlaps) {
			return nil, errors.New("two addresses hold the same: " + form)
		}
		out = append(out, a)
	}
	return out, nil
}
