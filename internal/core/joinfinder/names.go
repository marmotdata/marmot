package joinfinder

import (
	"slices"
	"strings"
	"unicode"
)

// keyWords say that a column identifies something.
var keyWords = []string{"id", "key", "code", "cd", "no", "nr", "num", "number", "sk", "pk", "fk", "uuid", "guid", "ref"}

// staleWords say that a table is not the one in use.
var staleWords = []string{"old", "bak", "backup", "tmp", "temp", "legacy", "archive", "archived", "copy"}

// copyWords say with the ones above and any number that a table is another one's copy: customers_2023, uat_orders. Two tables whose names differ in other words are two things: orders and purchase_orders.
var copyWords = []string{"new", "v", "test", "uat", "dev", "staging", "import", "export", "snapshot", "hist", "hst", "history", "retired", "deleted", "raw"}

// layerWords stand in front of a table's name and say what sort of table it is: tblStaff, dim_date, stg_orders.
var layerWords = []string{"t", "tb", "tbl", "dim", "fct", "fact", "stg", "raw", "src", "lkp", "ref"}

// typeWords end the name of a column that says which table the one beside it means.
var typeWords = []string{"type", "kind", "class", "table", "model"}

// words splits a name at underscores, capitals and digits into lower-case words.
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
	return out
}

func singular(w string) string {
	switch {
	case len(w) < 4 || strings.HasSuffix(w, "ss") || strings.HasSuffix(w, "us") || strings.HasSuffix(w, "is"):
		return w
	case strings.HasSuffix(w, "ies"):
		return w[:len(w)-3] + "y"
	case strings.HasSuffix(w, "ie"):
		// As movies becomes movy
		return w[:len(w)-2] + "y"
	case strings.HasSuffix(w, "uses") && !strings.HasSuffix(w, "ouses") && !strings.HasSuffix(w, "auses"), strings.HasSuffix(w, "sses"), strings.HasSuffix(w, "xes"), strings.HasSuffix(w, "ches"), strings.HasSuffix(w, "shes"):
		return w[:len(w)-2]
	}
	return strings.TrimSuffix(w, "s")
}

// thing is what a table's name says one row of it is: zip for zip_codes. A number stays, as customers_2023 are not the customers.
func thing(table string) []string {
	ws := words(table)
	for i := range ws {
		ws[i] = singular(ws[i])
	}
	for len(ws) > 1 && slices.Contains(keyWords, ws[len(ws)-1]) {
		ws = ws[:len(ws)-1]
	}
	for len(ws) > 1 && slices.Contains(layerWords, ws[0]) {
		ws = ws[1:]
	}
	// Django writes members_member
	return slices.Compact(ws)
}

// meant is what a column's words say it identifies: customer for customer_id, nothing for id. keyed is whether there is a key word at all.
func meant(ws []string) (stem []string, keyed bool) {
	for len(ws) > 1 && unicode.IsDigit(rune(ws[len(ws)-1][0])) {
		ws = ws[:len(ws)-1]
	}
	for len(ws) > 0 && slices.Contains(keyWords, ws[len(ws)-1]) {
		ws, keyed = ws[:len(ws)-1], true
	}
	// id_cliente
	if len(ws) > 1 && ws[0] == "id" {
		ws, keyed = ws[1:], true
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
