// Package discoverlink builds links to Discover with filters or a query, in the form Discover reads its own URL (readParams in web/marmot/src/routes/discover/+page.svelte), for answers that hand people a filtered list rather than repeat it.
package discoverlink

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/search"
	"github.com/marmotdata/marmot/internal/query"
)

// maxPath bounds a link: past it a list of filters is better narrowed than linked.
const maxPath = 500

// maxQuery bounds a query in a link, past which it is more likely a pasted paragraph than a query.
const maxQuery = 300

// Input is what a link filters by. Owners are ids already resolved by the caller, since only it knows who "me" is and which names it may look up.
type Input struct {
	Kind      string
	Types     []string
	Providers []string
	Tags      []string
	Owners    []string
	Query     string
}

// Link is a Discover path with its parameters, whether Discover's total for it can be counted, and a note on anything left out of it.
type Link struct {
	Path   string
	Params url.Values
	// Countable is false for a word search, which the search service does not count.
	Countable bool
	Note      string
}

// kinds maps what a caller may call a kind to Discover's kind parameter.
var kinds = map[string]string{
	"asset": "asset", "assets": "asset", "knowledge": "asset",
	"glossary": "glossary", "glossary_term": "glossary", "term": "glossary",
	"data_product": "data_product", "product": "data_product", "team": "team",
}

// ErrNoFilters is returned for a link that would list everything.
var ErrNoFilters = errors.New("give at least one filter or a query")

// Build makes the link. A query the query language cannot read is left out, so the link never opens on an error, and Note says so.
func Build(in Input) (Link, error) {
	params := url.Values{}
	var notes []string
	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	types := CleanList(in.Types)
	if kind != "" {
		k, ok := kinds[kind]
		if !ok {
			return Link{}, fmt.Errorf("kind must be one of asset, knowledge, glossary_term, data_product or team")
		}
		params.Set("kind", k)
		if kind == "knowledge" && len(types) == 0 {
			for _, k := range knowledge.Kinds() {
				types = append(types, k.Type)
			}
		}
	}
	if len(types) > 0 {
		params.Set("types", strings.Join(types, ","))
	}
	if p := CleanList(in.Providers); len(p) > 0 {
		params.Set("providers", strings.Join(p, ","))
	}
	if t := CleanList(in.Tags); len(t) > 0 {
		params.Set("tags", strings.Join(t, ","))
	}
	if o := CleanList(in.Owners); len(o) > 0 {
		params.Set("owner", strings.Join(o, ","))
	}
	countable := true
	if q := strings.Join(strings.Fields(in.Query), " "); q != "" {
		parsed, err := query.NewParser().Parse(q)
		if err != nil || len(q) > maxQuery || !Readable(q, parsed) {
			notes = append(notes, "The query could not be read, so the link uses only the other filters.")
		} else {
			params.Set("q", q)
			countable = parsed.GetFreeText() == ""
		}
	}
	if len(params) == 0 {
		return Link{Note: strings.Join(notes, " ")}, ErrNoFilters
	}
	path := "/discover?" + params.Encode()
	if len(path) > maxPath {
		return Link{}, fmt.Errorf("the filters make too long a link: use fewer")
	}
	return Link{Path: path, Params: params, Countable: countable, Note: strings.Join(notes, " ")}, nil
}

// unknownField is an @field the query language does not have, which the parser would otherwise take as words to look for.
var unknownField = regexp.MustCompile(`(^|[\s(])@[A-Za-z_]`)

// Readable reports whether a query the parser took is one Discover will read as meant: balanced brackets and quotes, and no field it does not know.
func Readable(q string, parsed *query.Query) bool {
	if strings.Count(q, "\"")%2 != 0 || strings.Count(q, "(") != strings.Count(q, ")") {
		return false
	}
	return !unknownField.MatchString(parsed.GetFreeText())
}

// SearchFilter is the search that lists what the link lists, with limit 1 so it only counts, as Discover itself asks for it.
func (l Link) SearchFilter() search.Filter {
	f := search.Filter{Query: l.Params.Get("q"), Limit: 1}
	kind := l.Params.Get("kind")
	if kind == "" {
		f.Types = []search.ResultType{search.ResultTypeAsset, search.ResultTypeGlossary, search.ResultTypeDataProduct, search.ResultTypeTeam}
	} else {
		f.Types = []search.ResultType{search.ResultType(kind)}
	}
	if kind == "" || kind == "asset" {
		f.AssetTypes = split(l.Params.Get("types"))
		f.Providers = split(l.Params.Get("providers"))
		f.Tags = split(l.Params.Get("tags"))
	}
	f.Owners = split(l.Params.Get("owner"))
	return f
}

func split(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

// listValue keeps a filter value to what Discover's comma-separated parameters can carry.
var listValue = regexp.MustCompile(`^[^,]{1,100}$`)

// CleanList trims values and drops those a comma-separated parameter cannot carry.
func CleanList(in []string) []string {
	var out []string
	for _, v := range in {
		if v = strings.TrimSpace(v); listValue.MatchString(v) {
			out = append(out, v)
		}
	}
	return out
}

// Label is the words for a link to the full list: how many it lists, when that is known.
func Label(total int) string {
	if total > 0 {
		return fmt.Sprintf("See all %d in Discover", total)
	}
	return "See all in Discover"
}
