package joinfinder

import (
	"slices"
	"strings"
	"unicode"
)

// keyWords say that a column identifies something, and leadWords do so in front of a name (fk_customer, id_client, link_to_event).
var (
	keyWords  = []string{"id", "key", "code", "no", "nr", "num", "number", "sk", "pk", "fk", "uuid", "guid", "ref"}
	leadWords = []string{"fk", "id", "ref", "link", "to"}
)

// words splits a name at underscores, capitals and digits into lower-case words, without a number at its end.
func words(name string) []string {
	var out []string
	var w []rune
	flush := func() {
		if len(w) > 0 {
			out = append(out, strings.ToLower(string(w)))
			w = nil
		}
	}
	rs := []rune(name)
	for i, r := range rs {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
			continue
		case i > 0 && unicode.IsDigit(r) != unicode.IsDigit(rs[i-1]),
			unicode.IsUpper(r) && i > 0 && unicode.IsLower(rs[i-1]),
			unicode.IsUpper(r) && i > 0 && unicode.IsUpper(rs[i-1]) && i+1 < len(rs) && unicode.IsLower(rs[i+1]):
			flush()
		}
		w = append(w, r)
	}
	flush()
	for len(out) > 1 && unicode.IsDigit(rune(out[len(out)-1][0])) {
		out = out[:len(out)-1]
	}
	return out
}

func singular(w string) string {
	switch {
	case len(w) < 4 || strings.HasSuffix(w, "ss") || strings.HasSuffix(w, "us") || strings.HasSuffix(w, "is"):
		return w
	case strings.HasSuffix(w, "ies"):
		return w[:len(w)-3] + "y"
	case strings.HasSuffix(w, "uses") && !strings.HasSuffix(w, "ouses") && !strings.HasSuffix(w, "auses"), strings.HasSuffix(w, "sses"), strings.HasSuffix(w, "xes"), strings.HasSuffix(w, "ches"), strings.HasSuffix(w, "shes"):
		return w[:len(w)-2]
	}
	return strings.TrimSuffix(w, "s")
}

// thing is what a table's name says one row of it is: zip for zip_codes.
func thing(table string) []string {
	ws := words(table)
	for i := range ws {
		ws[i] = singular(ws[i])
	}
	for len(ws) > 1 && slices.Contains(keyWords, ws[len(ws)-1]) {
		ws = ws[:len(ws)-1]
	}
	return ws
}

// meant is what a column's name says it identifies: customer for customer_id, nothing for id. keyed is whether the name has a key word at all.
func meant(column string) (stem []string, keyed bool) {
	ws := words(column)
	for len(ws) > 0 && slices.Contains(keyWords, ws[len(ws)-1]) {
		ws, keyed = ws[:len(ws)-1], true
	}
	for len(ws) > 1 && slices.Contains(leadWords, ws[0]) {
		ws, keyed = ws[1:], true
	}
	if len(ws) == 1 && !keyed {
		for _, k := range []string{"id", "code", "key"} {
			if rest, ok := strings.CutSuffix(ws[0], k); ok && len(rest) > 2 {
				return []string{singular(rest)}, true
			}
		}
	}
	stem = slices.Clone(ws)
	for i := range stem {
		stem[i] = singular(stem[i])
	}
	return stem, keyed
}

// fit is how well a column's name matches a table, the best first.
type fit int

const (
	// exact: customer_id and customers.
	exact fit = iota
	// partly: customer_id and dim_customer, or billing_address_id and addresses.
	partly
	// short: cust_id and customers.
	short
	// loosely: order_date_id and dim_date, which share the last word only.
	loosely
	// sameName: sku and item_master.sku, where nothing but the column's name is shared.
	sameName
	noFit
)

func fits(stem, table []string) fit {
	if len(stem) == 0 || len(table) == 0 {
		return noFit
	}
	if strings.Join(stem, "") == strings.Join(table, "") {
		return exact
	}
	n := min(len(stem), len(table))
	a, b := stem[len(stem)-n:], table[len(table)-n:]
	if slices.Equal(a, b) {
		return partly
	}
	for i := range a {
		if a[i] != b[i] && !shortFor(a[i], b[i]) {
			if a[n-1] == b[n-1] {
				return loosely
			}
			return noFit
		}
	}
	return short
}

// shortFor reports whether a is b with letters left out: cust, acct.
func shortFor(a, b string) bool {
	if len(a) < 3 || len(a) >= len(b) || a[0] != b[0] {
		return false
	}
	i := 0
	for j := 0; j < len(b) && i < len(a); j++ {
		if a[i] == b[j] {
			i++
		}
	}
	return i == len(a)
}
