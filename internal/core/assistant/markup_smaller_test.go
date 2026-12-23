package assistant

import (
	"slices"
	"testing"
)

const (
	augustJars = "SELECT count(*) AS n FROM jars WHERE filled_on >= '2026-08-01' AND filled_on <= '2026-09-01'"
	rowsTag    = "\n\n<show_items items=[{\"kind\":\"asset\",\"id\":\"mrn://asset/table/postgres/jars\"}] />"
	pageTag    = "\n\n.navigate(path=\"/pipelines/new?plugin=kafka\", label=\"Add Kafka\")"
)

// A model asked to check its query stands by it: the person reads its first answer, which was written to them, whether or not each reply also held markup, and keeps the page it offered.
func TestAnAnswerStoodByReadsTheSameBesideMarkup(t *testing.T) {
	const first = "We filled **120** jars in August."
	const again = "The query was right as it stands, so my answer of **120** jars holds."
	for name, c := range map[string]struct {
		first, again string
		page         bool
	}{
		"no markup":                {first, again, false},
		"rows on the first":        {first + rowsTag, again, false},
		"rows on both":             {first + rowsTag, again + rowsTag, false},
		"a page on both":           {first + pageTag, first + pageTag, true},
		"a page on the first only": {first + pageTag, first, true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, PlanLimits{}, calls(call("q1", "query_data", queryIn{Source: "tools", Statement: augustJars})), answer(c.first), answer(c.again))
			h.api.mcp = queryServer(resultOf("| n |", "| --- |", "| 120 |"))
			e, _, _ := ask(t, h, "", "How many jars did we fill in August 2026?")
			texts, pages := replyAndPages(t, e)
			if !slices.Equal(texts, []string{first}) {
				t.Errorf("replies = %q, want the first answer", texts)
			}
			if (len(pages) == 1) != c.page {
				t.Errorf("pages = %q, want one: %v", pages, c.page)
			}
		})
	}
}

// A right answer from a query nothing is wrong with is shown at once, with the page written beside it.
func TestARightAnswerBesideMarkupIsShownAtOnce(t *testing.T) {
	for name, tag := range map[string]string{"rows": rowsTag, "a page": pageTag} {
		h := newHarness(t, PlanLimits{}, calls(call("q1", "query_data", queryIn{Source: "tools", Statement: "SELECT count(*) AS n FROM jars"})), answer("We filled **120** jars."+tag))
		h.api.mcp = queryServer(resultOf("| n |", "| --- |", "| 120 |"))
		e, _, _ := ask(t, h, "", "How many jars did we fill?")
		texts, pages := replyAndPages(t, e)
		if !slices.Equal(texts, []string{"We filled **120** jars."}) || len(h.model.Turns) != 2 || (len(pages) == 1) != (tag == pageTag) {
			t.Errorf("%s: replies = %q, pages = %q after %d turns", name, texts, pages, len(h.model.Turns))
		}
	}
}

// A figure nothing holds is sent back beside markup, whatever else is wrong with the answer it is in.
func TestAWrongFigureBesideMarkupAndAClaimIsNotShown(t *testing.T) {
	const right = "We filled **120** jars. Nothing was tagged."
	for name, tag := range map[string]string{"no markup": "", "rows": rowsTag} {
		h := newHarness(t, PlanLimits{}, calls(call("q1", "query_data", queryIn{Source: "tools", Statement: "SELECT count(*) AS n FROM jars"})), answer("I've tagged the table. We filled **999** jars."+tag), answer(right))
		h.api.mcp = queryServer(resultOf("| n |", "| --- |", "| 120 |"))
		e, _, _ := ask(t, h, "", "Tag the jars table as honey and tell me how many jars we filled")
		if texts, _ := replyAndPages(t, e); !slices.Equal(texts, []string{right}) {
			t.Errorf("%s: replies = %q", name, texts)
		}
	}
}
