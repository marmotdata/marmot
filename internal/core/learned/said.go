package learned

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// page is the name of the page of Marmot's documentation about what it works out by itself.
const page = "/what-marmot-works-out"

// IsPage reports whether an address is that page, of whichever version.
func IsPage(address string) bool { return strings.HasSuffix(strings.TrimSuffix(address, "/"), page) }

// aboutIt are the words people ask about what Marmot works out by itself with, and about what it does unasked.
var aboutIt = regexp.MustCompile(`(?i)\bontolog(?:y|ies|ical)\b|\b(?:knowledge|semantic|context)[\s-]+(?:graph|layer)s?\b|\b(?:marmot|you|it)(?:['’]ve|\s+have|\s+has)?\s+(?:already\s+|also\s+|ever\s+)?(?:learn(?:s|ed|t|ing)?|work(?:s|ed)?\s+out|figured?\s+out)\b|\b(?:are|is)\s+(?:you|marmot|it)\s+(?:still\s+|already\s+)?(?:learning|working\s+out|figuring\s+out)\b|\blearn(?:s|ed|t|ing)?\s+(?:by|on)\s+(?:your|its)\s*(?:self|own)\b|\b(?:in|doing)\s+(?:the\s+)?background\b` +
	// The joins it found
	`|\bundeclared\s+(?:joins?|keys?|links?|relation(?:ship)?s?)\b|\bjoins?\b[^.?!]{0,60}\b(?:no|not|without|never|undeclared)\b[^.?!]{0,30}\b(?:foreign\s+keys?|declare[sd]?)\b|\b(?:no|without|missing)\s+(?:a\s+|any\s+)?(?:declared\s+)?foreign\s+keys?\b` +
	`|\bjoins?\s+(?:that\s+|which\s+)?(?:did\s+|have\s+|has\s+)?(?:you|marmot)\s+(?:find|found|discover(?:ed)?|detect(?:ed)?|prove[dn]?)\b|\b(?:did|have|has)\s+(?:you|marmot)\s+(?:find|found|discover(?:ed)?|detect(?:ed)?)\s+(?:any\s+|the\s+|new\s+)?joins?\b|\b(?:tables?|data)\s+(?:that\s+)?(?:belongs?|go(?:es)?|fits?)\s+together\b` +
	`|\bwhat\s+(?:did|have)\s+(?:you|marmot)\s+(?:find|found)(?:\s+out)?(?:\s+so\s+far|\s+by\s+yourself)?\s*(?:\?|$)`)

// Asks reports whether words are about what Marmot works out by itself.
func Asks(words string) bool { return aboutIt.MatchString(words) }

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

const what = "Marmot works out by itself, without being asked, how what is in the connected sources belongs together, which people call an ontology or a knowledge graph. Of a semantic layer it is only that part: definitions and metrics are written by people, as glossary terms and knowledge, and Marmot makes up none."

// Said is what was learned as sentences for a model, in numbers alone, with nothing in it that anybody else wrote.
func (l *Learned) Said() string {
	if l.Things == 0 {
		if l.Working {
			return what + " It is reading or counting its first source at this moment, so there are no numbers yet."
		}
		return what + " It has worked out nothing so far, since nothing from a source is in the catalog that this person may see. It begins by itself once a source is connected: a person picks one on the Plugins page, under Add a source."
	}
	out := []string{fmt.Sprintf(what+" So far it has, exactly counted and of what this person may see, %s in the catalog and %s between them", count(l.Things, "thing", "things"), count(l.Links, "link", "links"))}
	var of []string
	if l.Contained > 0 {
		of = append(of, strconv.Itoa(l.Contained)+" that say what is inside what")
	}
	if l.BetweenSystems > 0 {
		of = append(of, strconv.Itoa(l.BetweenSystems)+" that Marmot made because one thing names an address or identifier that only the other has")
	}
	if len(of) > 0 {
		out[0] += " (among them " + strings.Join(of, " and ") + ")"
	}
	out[0] += "."
	switch {
	case l.Joins.Proved > 0 && l.Counted > 0:
		out = append(out, fmt.Sprintf("It found %s of tables that no source declares, by comparing their values, each told on the Schema tab of its table, and counted what %s.", count(l.Joins.Proved, "join", "joins"), count(l.Counted, "table holds", "tables hold")))
	case l.Joins.Proved > 0:
		out = append(out, fmt.Sprintf("It found %s of tables that no source declares, by comparing their values, each told on the Schema tab of its table.", count(l.Joins.Proved, "join", "joins")))
	case l.Counted > 0:
		out = append(out, fmt.Sprintf("It counted what %s, and found no join yet that no source declares.", count(l.Counted, "table holds", "tables hold")))
	default:
		out = append(out, "It has not counted what any table holds, so it found no join yet that no source declares.")
	}
	if l.Joins.Confirmed > 0 {
		out = append(out, "People said of "+count(l.Joins.Confirmed, "more join", "more joins")+" that no source declares that it is right, which counting alone could not prove.")
	}
	if l.Replaces > 0 {
		out = append(out, "People said of "+count(l.Replaces, "table", "tables")+" that another replaces it.")
	}
	if l.LastLearnedAt != nil {
		out = append(out, "The last of this was learned on "+l.LastLearnedAt.UTC().Format("2 January 2006 at 15:04")+" UTC.")
	}
	if !l.Working {
		out = append(out, "Nothing is being read or counted at this moment; it goes on with the next run of a pipeline.")
	}
	return strings.Join(out, " ")
}

// maxSaid is how many of the newest are named to a model.
const maxSaid = 5

// Named are lines about what is under way and the newest of what was learned. The names in them are from sources, each as quote writes it.
func (l *Learned) Named(quote func(string) string) []string {
	var out []string
	for _, d := range l.Now {
		line := map[string]string{
			Reading: "reading the pipeline " + quote(d.Of), Writing: "writing down what the pipeline " + quote(d.Of) + " read", Counting: "counting " + quote(d.Of),
			Joining: "comparing the values of " + quote(d.Of) + " and " + quote(d.With), Linking: "linking things of different systems", Placing: "placing things on the map on Home",
		}[d.Doing]
		if line != "" {
			out = append(out, "Now: "+line)
		}
	}
	for _, i := range l.Newest[:min(len(l.Newest), maxSaid)] {
		if line := i.said(quote); line != "" {
			out = append(out, "Learned "+i.At.UTC().Format("2 January 2006")+": "+line)
		}
	}
	return out
}

func (i Item) said(quote func(string) string) string {
	of, with := quote(i.Of), quote(i.With)
	switch i.What {
	case WhatJoin:
		s := of + " (" + columns(i.Columns, quote) + ") joins " + with + " (" + columns(i.ToColumns, quote) + ")"
		if i.Values != nil && i.ValuesFound != nil {
			s += fmt.Sprintf(", as %d of %d values are there", *i.ValuesFound, *i.Values)
		}
		if i.Confirmed != nil {
			s += ". A person said that this is right"
		}
		return s
	case WhatLink:
		return of + " names " + with
	case WhatReplaces:
		s := "a person said that " + of + " replaces " + with
		if i.Standing != StandingFact {
			s += ", which nobody has confirmed"
		}
		return s
	case WhatSpan:
		return of + ": " + quote(i.Said)
	}
	return ""
}

func columns(names []string, quote func(string) string) string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = quote(n)
	}
	return strings.Join(out, ", ")
}
