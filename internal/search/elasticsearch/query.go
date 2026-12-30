package elasticsearch

import (
	"cmp"
	"regexp"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/search"
)

type clause = map[string]any

// What a match is worth. A document counts for its best kind of match only, each worth more than the next even with the weight that glossary terms get, and the engine's own score, which stays well below 100, orders the matches of one kind. Postgres puts its results in much the same order.
const (
	exactName  = 10000
	otherName  = 6000 // the name in the plural or the singular
	startsName = 3000
	inName     = 1500
	inAbout    = 750 // the description, type and providers
	inWords    = 300 // the path, columns, tags, documentation and metadata
	partInName = 50  // on top, when the name holds one of the words, and again when it is that word
)

// shortQuery is how many letters only begin a name, and elsewhere match a whole word.
const shortQuery = 2

var (
	// queryPart is a text in quotes, perhaps after a minus, or a word.
	queryPart = regexp.MustCompile(`(-?)"([^"]*)"|\S+`)
	// excluded is a word after a minus, as in order -item.
	excluded = regexp.MustCompile(`^-[\p{L}\p{N}]`)
	// asking are words that say how a question is asked and not what about.
	asking = strings.Fields("a about all an and any are by can did do does find for from give has have how i in is it its me my of on or our should some tell that the their them there these they this those to us was we were what when where which who whose why will with you your")
)

// textQuery finds the documents that hold every word of a search, the last one as the start of a word. Documents of an earlier release have no words field and are still searched as that release did, until a reindex, only with the name itself first as everywhere.
func textQuery(q string) clause {
	q = strings.TrimSpace(q)
	old := clause{"bool": clause{
		"must_not": clause{"exists": clause{"field": "words"}},
		"must": clause{"multi_match": clause{
			"query":     q,
			"fields":    []string{"name^5", "description^3", "tags^3", "mrn^2", "metadata.*^1.5", "documentation"},
			"fuzziness": "AUTO",
			"type":      "best_fields",
		}},
		"should": worth(exactName, is("name.keyword", q)),
	}}
	return clause{"bool": clause{"should": []clause{old, wordsQuery(q)}, "minimum_should_match": 1}}
}

func wordsQuery(q string) clause {
	q = cmp.Or(search.FullName(q), q)
	name := bareName(q)
	kinds := []clause{worth(exactName, anyOf(is("exact_name", q), is("exact_name", name)))}
	if hasOperators(q) {
		return ranked(anyOf(operators("words", q), is("mrn", bareMRN(q))), append(kinds, worth(inName, operators("names", q))))
	}
	begins := clause{"prefix": clause{"exact_name": name}}
	matches := []clause{begins, is("exact_name", q), is("mrn", bareMRN(q)), holds("words", q)}
	kinds = append(kinds,
		worth(startsName, begins),
		worth(inName, holds("names", q)),
		worth(inAbout, holds("about", q)),
		worth(inWords, holds("words", q)),
	)
	if !strings.ContainsAny(name, " \t") {
		other := clause{"terms": clause{"exact_name": search.OtherNumbers(name)}}
		matches = append(matches, other)
		kinds = append(kinds, worth(otherName, other))
	}
	if levels := search.Levels(name); len(levels) > 1 {
		// marts.refunds in full is the table refunds in marts
		kinds = append(kinds, worth(exactName, clause{"bool": clause{"must": []clause{is("exact_name", levels[len(levels)-1]), {"match_phrase": clause{"words": search.Words(name)}}}}}))
	}
	// Among names that hold the words a short one scores above a long one
	return ranked(anyOf(matches...), kinds, clause{"match_phrase_prefix": clause{"names": search.Words(subject(q))}}, worth(partInName, clause{"match": clause{"names": search.Words(subject(q))}}), worth(partInName, clause{"terms": clause{"exact_name": strings.Fields(strings.ToLower(q))}}))
}

// hasCloseMatches reports whether something much like a search can stand in for it. An MRN, a text in quotes and a word to leave out are meant as they are written.
func hasCloseMatches(q string) bool {
	return search.Words(q) != "" && !hasOperators(q) && !strings.Contains(q, "://")
}

// closestQuery finds the documents with words spelled much like those of a search, of which one may be missing from three or more, the names spelled like all of it first. Another number is another thing and no misspelling, as in budget_2025.
func closestQuery(q string) clause {
	spelling, oneSlip := "AUTO", "1"
	if strings.ContainsAny(q, "0123456789") {
		spelling, oneSlip = "0", "0"
	}
	nameWith := func(slips string) clause {
		return clause{"fuzzy": clause{"exact_name": clause{"value": bareName(q), "fuzziness": slips}}}
	}
	likeName := nameWith(spelling)
	like := func(field, least string) clause {
		return clause{"match": clause{field: clause{"query": search.Words(subject(q)), "minimum_should_match": least, "fuzziness": spelling, "prefix_length": 1}}}
	}
	kinds := []clause{worth(otherName, nameWith(oneSlip)), worth(startsName, likeName), worth(inName, like("names.plain", "100%")), worth(inAbout, like("words.plain", "100%"))}
	return ranked(anyOf(likeName, like("words.plain", "2<-1")), append(kinds, like("names.plain", "1")))
}

func ranked(must clause, kinds []clause, also ...clause) clause {
	return clause{"bool": clause{"must": must, "should": append(also, clause{"dis_max": clause{"queries": kinds}})}}
}

func anyOf(clauses ...clause) clause {
	return clause{"bool": clause{"should": clauses, "minimum_should_match": 1}}
}

func worth(points int, c clause) clause {
	return clause{"constant_score": clause{"filter": c, "boost": points}}
}

func is(field, value string) clause {
	return clause{"term": clause{field: clause{"value": value, "case_insensitive": true}}}
}

// bareName is a search as the name of one thing, without the quotes or the full stop around it, unless that is all there is.
func bareName(q string) string {
	q = strings.ToLower(q)
	return cmp.Or(strings.Trim(q, " \t\"'`.,;:?!"), q)
}

// bareMRN is a search as an MRN, without what a link or a sentence puts around it.
func bareMRN(q string) string {
	if end := strings.IndexAny(q, "?#"); end >= 0 {
		q = q[:end]
	}
	// The address of an asset's page ends in its MRN
	if _, path, ok := strings.Cut(q, "/discover/"); ok {
		q = "mrn://asset/" + path
	}
	return strings.Trim(q, " \t\"'`<>()/.,;")
}

// subject leaves out the words that only ask, unless there are no others.
func subject(q string) string {
	about := slices.DeleteFunc(strings.Fields(q), func(w string) bool { return slices.Contains(asking, bareName(w)) })
	if len(about) == 0 {
		return q
	}
	return strings.Join(about, " ")
}

// holds matches a field with every word of q, the last one as the start of a word when it is long enough. The parts of a name such as customer_email must stand side by side.
func holds(field, q string) clause {
	whole := clause{"match": clause{field: clause{"query": search.Words(subject(q)), "operator": "and"}}}
	if len([]rune(q)) <= shortQuery {
		return whole
	}
	must := []clause{anyOf(whole, clause{"match_bool_prefix": clause{field: clause{"query": search.Words(subject(q)), "operator": "and"}}})}
	names := strings.Fields(subject(q))
	for i, name := range names {
		kind, phrase := "match_phrase", search.Words(name)
		if i == len(names)-1 {
			kind = "match_phrase_prefix"
		}
		if strings.Contains(phrase, " ") {
			must = append(must, clause{kind: clause{field: clause{"query": phrase, "zero_terms_query": "all"}}})
		}
	}
	return clause{"bool": clause{"must": must}}
}

// hasOperators reports whether a search holds a text in quotes or a word to leave out.
func hasOperators(q string) bool {
	return slices.ContainsFunc(queryPart.FindAllStringSubmatch(q, -1), func(part []string) bool {
		return search.Words(part[2]) != "" || excluded.MatchString(part[0])
	})
}

// operators matches a field with texts in quotes side by side, and without what follows a minus.
func operators(field, q string) clause {
	var parts []string
	for _, part := range queryPart.FindAllStringSubmatch(q, -1) {
		words := search.Words(part[0])
		switch {
		case words == "":
		case part[1] == "-" || excluded.MatchString(part[0]):
			parts = append(parts, `-"`+words+`"`)
		default:
			parts = append(parts, `"`+words+`"`)
		}
	}
	return clause{"simple_query_string": clause{
		"query":            strings.Join(parts, " "),
		"fields":           []string{field},
		"default_operator": "and",
		"flags":            "PHRASE|NOT|WHITESPACE",
	}}
}

// buildSearchQuery translates a search.Filter into an Elasticsearch query body, with its text searched for as the text function says.
// wildcards are the letters that mean something in a wildcard query.
var wildcards = strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`)

// partitionsOf finds the partitions that a fold leaves out.
func partitionsOf(f asset.Fold) []clause {
	var out []clause
	add := func(tables []string, unless clause) {
		if len(tables) > 0 {
			out = append(out, clause{"bool": clause{"filter": clause{"terms": clause{"partition_of": tables}}, "must_not": unless}})
		}
	}
	add(f.Tables, clause{"terms": clause{"exact_name": f.Names}})
	add(f.Unnamed, clause{"wildcard": clause{"exact_name": "*" + wildcards.Replace(f.Asked) + "*"}})
	return out
}

func buildSearchQuery(filter search.Filter, text func(string) clause) map[string]interface{} {
	must := []interface{}{}
	filterClauses := []interface{}{}

	if filter.Query != "" {
		must = append(must, text(filter.Query))
	}

	// Type filter
	if len(filter.Types) > 0 {
		types := make([]string, len(filter.Types))
		for i, t := range filter.Types {
			types[i] = string(t)
		}
		filterClauses = append(filterClauses, map[string]interface{}{
			"terms": map[string]interface{}{
				"type": types,
			},
		})
	}

	// Assets the search leaves out, by document ID
	if len(filter.HiddenAssets) > 0 {
		ids := make([]string, len(filter.HiddenAssets))
		for i, id := range filter.HiddenAssets {
			ids[i] = docID(string(search.ResultTypeAsset), id)
		}
		filterClauses = append(filterClauses, map[string]interface{}{
			"bool": map[string]interface{}{
				"must_not": []interface{}{
					map[string]interface{}{"ids": map[string]interface{}{"values": ids}},
				},
			},
		})
	}

	// Asset type filter
	if len(filter.AssetTypes) > 0 {
		filterClauses = append(filterClauses, map[string]interface{}{
			"bool": map[string]interface{}{
				"should": []interface{}{
					map[string]interface{}{
						"terms": map[string]interface{}{
							"asset_type": filter.AssetTypes,
						},
					},
					map[string]interface{}{
						"bool": map[string]interface{}{
							"must_not": []interface{}{
								map[string]interface{}{
									"term": map[string]interface{}{
										"type": "asset",
									},
								},
							},
						},
					},
				},
				"minimum_should_match": 1,
			},
		})
	}

	// Provider filter
	if len(filter.Providers) > 0 {
		filterClauses = append(filterClauses, map[string]interface{}{
			"terms": map[string]interface{}{
				"providers": filter.Providers,
			},
		})
	}

	// Tag filter
	if len(filter.Tags) > 0 {
		filterClauses = append(filterClauses, map[string]interface{}{
			"terms": map[string]interface{}{
				"tags": filter.Tags,
			},
		})
	}

	boolQuery := map[string]interface{}{}
	if len(must) > 0 {
		boolQuery["must"] = must
	}
	if len(filterClauses) > 0 {
		boolQuery["filter"] = filterClauses
	}

	// If no clauses, match all
	query := map[string]interface{}{}
	if len(boolQuery) == 0 {
		query["match_all"] = map[string]interface{}{}
	} else {
		query["bool"] = boolQuery
	}

	if filter.Query != "" {
		query = map[string]interface{}{
			"function_score": map[string]interface{}{
				"query": query,
				"functions": []interface{}{
					map[string]interface{}{
						"filter": map[string]interface{}{
							"term": map[string]interface{}{"type": "glossary"},
						},
						"weight": 1.5,
					},
					map[string]interface{}{
						"filter": map[string]interface{}{
							"term": map[string]interface{}{"type": "data_product"},
						},
						"weight": 1.2,
					},
				},
				"boost_mode": "multiply",
				"score_mode": "first",
			},
		}
	}

	// Sort: _score desc then updated_at desc, unless the caller asked for name or recency. Popularity needs view counts the index does not hold, so the search service answers that sort from Postgres.
	sort := []interface{}{
		map[string]interface{}{"_score": map[string]interface{}{"order": "desc"}},
		map[string]interface{}{"updated_at": map[string]interface{}{"order": "desc"}},
	}
	switch filter.Sort {
	case search.SortName:
		sort = []interface{}{
			map[string]interface{}{"name.keyword": map[string]interface{}{"order": "asc"}},
			map[string]interface{}{"_score": map[string]interface{}{"order": "desc"}},
		}
	case search.SortUpdated:
		sort = []interface{}{
			map[string]interface{}{"updated_at": map[string]interface{}{"order": "desc", "missing": "_last"}},
			map[string]interface{}{"_score": map[string]interface{}{"order": "desc"}},
		}
	}

	// Entries that are level otherwise keep their order from page to page
	sort = append(sort, map[string]interface{}{"entity_id": map[string]interface{}{"order": "asc"}})

	// Aggregations for facets
	aggs := map[string]interface{}{
		"types": map[string]interface{}{
			"terms": map[string]interface{}{
				"field": "type",
				"size":  10,
			},
		},
		"asset_types": map[string]interface{}{
			"terms": map[string]interface{}{
				"field": "asset_type",
				"size":  50,
			},
		},
		"providers": map[string]interface{}{
			"terms": map[string]interface{}{
				"field": "providers",
				"size":  50,
			},
		},
		"tags": map[string]interface{}{
			"terms": map[string]interface{}{
				"field":   "tags",
				"size":    50,
				"exclude": []string{""},
			},
		},
	}

	body := map[string]interface{}{
		"query": query,
		"sort":  sort,
		"from":  filter.Offset,
		"size":  filter.Limit,
		"aggs":  aggs,
		// The texts are there to be searched and can be long
		"_source": map[string]interface{}{"excludes": []string{"names", "about", "words", "documentation", "metadata"}},
	}

	return body
}
