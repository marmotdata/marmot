package elasticsearch

import (
	"regexp"
	"strings"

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
	inWords    = 400 // the columns, tags, documentation and metadata
	alikeName  = 200 // a name spelled a little differently
)

// shortQuery is how many letters only begin a name, and elsewhere match a whole word.
const shortQuery = 2

// excludes finds a word after a minus, as in order -item.
var excludes = regexp.MustCompile(`(^|\s)-[\p{L}\p{N}]`)

// textQuery finds the documents that hold every word of a search, the last one as the start of a word. Documents of an earlier release have no words field and are still searched as that release did, until a reindex.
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
	}}
	return clause{"bool": clause{"should": []clause{old, wordsQuery(q)}, "minimum_should_match": 1}}
}

func wordsQuery(q string) clause {
	name := strings.ToLower(strings.Trim(q, `"`))
	kinds := []clause{worth(exactName, clause{"term": clause{"exact_name": name}})}
	if strings.Contains(q, `"`) || excludes.MatchString(q) {
		return ranked(operators("words", q), append(kinds, worth(inName, operators("names", q))))
	}
	begins := clause{"prefix": clause{"exact_name": name}}
	matches := []clause{begins, {"term": clause{"mrn": q}}, alike("words", q)}
	kinds = append(kinds,
		worth(startsName, begins),
		worth(inName, holds("names", q)),
		worth(inAbout, holds("about", q)),
		worth(alikeName, alike("names", q)),
	)
	if len([]rune(q)) > shortQuery {
		matches = append(matches, holds("words", q))
		kinds = append(kinds, worth(inWords, holds("words", q)))
	}
	if !strings.ContainsAny(q, " \t") {
		other := clause{"terms": clause{"exact_name": search.OtherNumbers(q)}}
		matches = append(matches, other)
		kinds = append(kinds, worth(otherName, other))
	}
	// Among names that hold the words a short one scores above a long one
	return ranked(anyOf(matches...), kinds, clause{"match_phrase_prefix": clause{"names": search.Words(q)}})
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

// holds matches a field with every word of q, the last one as the start of a word. The parts of a name such as customer_email must stand side by side.
func holds(field, q string) clause {
	must := []clause{anyOf(
		clause{"match": clause{field: clause{"query": search.Words(q), "operator": "and"}}},
		clause{"match_bool_prefix": clause{field: clause{"query": search.Words(q), "operator": "and"}}},
	)}
	return clause{"bool": clause{"must": append(must, sideBySide(field, q)...)}}
}

// alike matches a field with every word of q anywhere in it, each perhaps misspelled after its first letter.
func alike(field, q string) clause {
	return clause{"match": clause{field: clause{"query": search.Words(q), "operator": "and", "fuzziness": "AUTO", "prefix_length": 1}}}
}

func sideBySide(field, q string) []clause {
	var phrases []clause
	names := strings.Fields(q)
	for i, name := range names {
		kind, phrase := "match_phrase", search.Words(name)
		if i == len(names)-1 {
			kind = "match_phrase_prefix"
		}
		if strings.Contains(phrase, " ") {
			phrases = append(phrases, clause{kind: clause{field: clause{"query": phrase, "zero_terms_query": "all"}}})
		}
	}
	return phrases
}

// operators matches a field with words in quotes side by side, and without the words that follow a minus.
func operators(field, q string) clause {
	return clause{"simple_query_string": clause{
		"query":            strings.ReplaceAll(q, "_", " "),
		"fields":           []string{field},
		"default_operator": "and",
		"flags":            "PHRASE|NOT|WHITESPACE",
	}}
}

// buildSearchQuery translates a search.Filter into an Elasticsearch query body.
func buildSearchQuery(filter search.Filter) map[string]interface{} {
	must := []interface{}{}
	filterClauses := []interface{}{}

	if filter.Query != "" {
		must = append(must, textQuery(filter.Query))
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
				"field": "tags",
				"size":  50,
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
