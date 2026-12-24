package firstquestions

import (
	"slices"
	"strings"
	"unicode"
)

// expanded are abbreviations with one meaning in a database, by the word people say.
var expanded = map[string]string{
	"ord": "order", "prod": "product", "pmt": "payment", "shpmt": "shipment", "cat": "category", "ctgry": "category", "stat": "status", "sts": "status", "ctry": "country", "rgn": "region", "mthd": "method", "prio": "priority",
}

// wrapping are words of a table's name that say how it is kept, or in which program, and not what is in it.
var wrapping = strings.Fields("tbl tb t dim fct fact v vw view hdr header mst mstr master app core shop wp wc mdl crm erp pos")

// apart are the words of a schema whose tables are not asked about: those that hold copies, and those where even orders and tickets can be about somebody's private matters.
var apart = strings.Fields("archive old backup bak tmp temp test staging stg stage raw snapshot snapshots history import export hr people personnel staff payroll clinic clinical medical health patient patients care legal court tax police")

// business are the things asked about. The list is short on purpose: what is harmless in one company, such as appointments, deliveries or transactions, is somebody's private matter in another, and no question is better than that one.
var business = strings.Fields("order invoice payment purchase shipment ticket issue subscription refund opportunity")

// before are the words that may stand before a thing. Another thing may not, since product_orders most often only links the two.
var before = strings.Fields("customer support sales online purchase")

// categories are the columns whose groups are asked for, first those that most often differ in size. Any other can hold a private matter or a name, even a region, which some call after who sells there.
var categories = strings.Fields("status country priority severity")

// qualifiers are the words that may stand before a category, besides the thing itself.
var qualifiers = strings.Fields("order payment sales billing shipping")

// linked are what a row may point to besides things and countries. One that points to anything else, such as a patient or an employee, can be about their private matters.
var linked = strings.Fields("customer user account buyer seller creator requester reporter assignee company organization organisation tenant team workspace supplier vendor currency address location site project channel campaign parent external plan batch session cart coupon stripe tracking owner author member category brand store shop branch warehouse outlet carrier country region product")

// neutral are the words of a date that says when a row came to be, best first. Of an order, "each month" then means what a reader takes it to mean.
var neutral = strings.Fields("ordered placed booked occurred happened date on created creation recorded inserted added")

// others are what else can happen to a row, for a question such as "How many invoices were issued each month?".
var others = strings.Fields("issued shipped delivered opened raised reported started submitted received paid sent completed")

// split divides a name into lower case words, at anything but letters and digits and where a capital follows a small letter.
func split(name string) []string {
	var out []string
	start, prev := -1, rune(0)
	runes := []rune(name)
	for i, r := range runes {
		letter := unicode.IsLetter(r) || unicode.IsDigit(r)
		if start >= 0 && (!letter || unicode.IsUpper(r) && unicode.IsLower(prev)) {
			out, start = append(out, strings.ToLower(string(runes[start:i]))), -1
		}
		if start < 0 && letter {
			start = i
		}
		prev = r
	}
	if start >= 0 {
		out = append(out, strings.ToLower(string(runes[start:])))
	}
	return out
}

// said writes the abbreviations among the words out.
func said(ws []string) []string {
	for i, w := range ws {
		if full, ok := expanded[w]; ok {
			ws[i] = full
		}
	}
	return ws
}

// once drops a word that repeats the one before, as the framework that names tables by app and model makes of bookings_booking.
func once(ws []string) []string {
	return slices.CompactFunc(ws, func(a, b string) bool { return singular(a) == singular(b) })
}

func plural(w string) string {
	switch {
	case strings.HasSuffix(w, "ss"), strings.HasSuffix(w, "x"), strings.HasSuffix(w, "ch"), strings.HasSuffix(w, "sh"):
		return w + "es"
	case strings.HasSuffix(w, "s"):
		return w
	case strings.HasSuffix(w, "y") && len(w) > 1 && !strings.ContainsRune("aeiou", rune(w[len(w)-2])):
		return strings.TrimSuffix(w, "y") + "ies"
	}
	return w + "s"
}

func singular(w string) string {
	if stem, ok := strings.CutSuffix(w, "ies"); ok && len(stem) > 1 {
		return stem + "y"
	}
	for _, end := range []string{"es", "s"} {
		c := strings.TrimSuffix(w, end)
		if c != w && c != "" && plural(c) == w {
			return c
		}
	}
	return w
}
