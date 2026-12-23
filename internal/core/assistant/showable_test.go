package assistant

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// whenCalled is a turn that has run a query for a question.
func whenCalled(asked string) *review {
	return &review{asked: asked, called: []string{"search", "search_knowledge", "query_data", "list_queryable_sources"}}
}

func TestALastLineOfOnlyToolNamesIsCut(t *testing.T) {
	const answer = "**14** beehives were moved in June."
	for name, line := range map[string]string{
		"one":              "query_data",
		"several":          "list_queryable_sources, fetch, query_data",
		"with and":         "search, fetch and query_data.",
		"in bold":          "**query_data**",
		"each in code":     "`search`, `query_data`",
		"in brackets":      "[query_data]",
		"with its source":  "query_data (apiary)",
		"with an id":       "query_data (8e25ba16-02db-4cd3)",
		"with slashes":     "search / query_data,",
		"marked as a tool": "search_knowledge (tool), read_knowledge (tool)",
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, answer, whenCalled("How many tools were moved in june?").withoutLastTools(answer+"\n\n"+line))
		})
	}
	for name, c := range map[string]struct{ asked, text string }{
		"the person asked about tools":    {"Which tools can you use?", "I can read your data.\n\nsearch, fetch, query_data"},
		"the person named one":            {"what does query_data do", "It runs a query.\n\nquery_data"},
		"the text leads up to it":         {"Which table logs the queries?", "It is this one:\n\nquery_data"},
		"the whole answer":                {"Which table logs the queries?", "query_data"},
		"columns with everyday names":     {"What are the two columns?", "There are two.\n\nsearch, fetch"},
		"a column in code":                {"What is the column?", "It is a boolean.\n\n`fetch`"},
		"a list":                          {"Which tables are there?", "There are two.\n\n- hives\n- query_data"},
		"a line of the same paragraph":    {"Which tables are there?", "They are\nquery_data"},
		"more than names":                 {"Where from?", "14 hives.\n\nquery_data read the hives table."},
		"a table no query was run by":     {"Which tables log a lookup?", "Both of these do.\n\nsearch_docs"},
		"the person asked what was used":  {"How did you find that?", "I ran one query.\n\n**Tools used:** search, query_data"},
		"another company's tool with one": {"Where from?", "14 hives.\n\nquery_data, weigh_hive"},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, c.text, whenCalled(c.asked).withoutLastTools(c.text))
		})
	}
}

// Whatever is cut in the end is not to be seen while the reply is written, letter by letter.
func TestWhatIsCutIsNeverShownWhileItStreams(t *testing.T) {
	const answer = "**14** beehives were moved in June."
	for name, end := range map[string]string{
		"a call":                       "\n\nquery_data(source=\"apiary\", statement=\"SELECT count(*) FROM hives\")",
		"a call of a plain value":      "\n\nquery_data(\"SELECT sum(weight) FROM hives\")",
		"a call in bold":               "\n\n**search**({\"query\": \"hives\"})",
		"a call in a list":             "\n\n- search({\"query\": \"hives\"})",
		"JSON after a colon":           "\n\nsearch: {\"query\": \"hives\"}",
		"a call with no input":         "\n\nlist_queryable_sources {}",
		"a call with its kind":         "\n\nfunctions.search({\"query\": \"hives\"})",
		"a call on the same line":      " query_data(source=\"apiary\", statement=\"SELECT 1\")",
		"a function as JSON":           "\n\n{\"type\": \"function\", \"name\": \"search\", \"parameters\": {}}",
		"names right under it":         "\nlist_queryable_sources, query_data",
		"names with a long remark":     "\n\nquery_data (which read the table of hives and the table of moves, and counted the moves whose day is in June)",
		"the tools used, search first": "\n\n**Tools used:** search, fetch, query_data",
		"a call with JSON":             "\n\nnavigate({label: \"Create pipeline\", path: \"/pipelines/new\"})",
		"JSON after a name":            "  \n\nquery_data json{\"source\": \"apiary\"}",
		"JSON on the next line":        "\n\nsearch\n{\"query\": \"hives\"}",
		"a call in a code block":       "\n\n```tool_code\nsearch(query=\"hives\")\n```",
		"a tag":                        "\n\n<show_items items=[] />",
		"a closing tag":                "</assistant>",
		"a token":                      "<|channel|>commentary to=functions.search",
		"a JSON call":                  "\n\n{\"name\": \"search\", \"arguments\": {\"query\": \"hives\"}}",
		"a call of Mistral's":          "\n\n[TOOL_CALLS]search",
		"names":                        "\n\nlist_queryable_sources, fetch, query_data",
		"names in bold":                "\n\n**query_data**",
		"a name with a source":         "\n\nquery_data (apiary)",
		"the tools used":               "\n\n**Tools used:** query_data",
		"the tools used, one a line":   "\n\n**Tools used**:\n- query_data\n- fetch",
		"the hints copied out":         "\n\nOperations that may fit:\n- query_data (tool)",
	} {
		t.Run(name, func(t *testing.T) {
			text := answer + end
			assert.Equal(t, answer, strings.TrimSpace(whenCalled("").withoutLastTools(withoutLeaks(text))))
			for i := range len(text) {
				assert.True(t, strings.HasPrefix(answer, whenCalled("").showable(text[:i+1])), "%q is shown after %q", whenCalled("").showable(text[:i+1]), text[:i+1])
			}
		})
	}
}

func TestOrdinaryTextDoesNotWait(t *testing.T) {
	for _, text := range []string{
		"search terms are kept for a week and fetch times for a day.",
		"The columns are:\n\n- fetch: when it was fetched\n- search: what was typed",
		"If a < b and [this page](/discover) says so, look at `query_data` in the log.",
		"Tools are lent for a week.\n\nQuery times rose.\n\nOperations stopped.",
		"```sql\nSELECT fetch FROM jobs\n```\n\nIt gives {\"name\": \"Una\"} for one.",
	} {
		waited := 0
		for i := range len(text) {
			if len(strings.TrimRight(text[:i+1], " \n")) > len(whenCalled("").showable(text[:i+1])) {
				waited++
			} else {
				waited = 0
			}
			assert.LessOrEqual(t, waited, 24, "after %q", text[:i+1])
		}
		assert.Equal(t, text, whenCalled("").showable(text + " .")[:len(text)])
	}
}

func TestSomebodysOwnCodeAndNamesStay(t *testing.T) {
	for _, text := range []string{
		"Call it so:\n\n```js\nfetch({url: \"/prices\"})\n```\n\nIt gives the prices.",
		"A row of it:\n\nsearch {\"words\": \"heather honey\"}\n\nThere are 40.",
		"The feed has <commentary> and <score> parts.",
		"**Step 1**\n`search {\"query\": \"hives\"}` finds the tables.\n\nThen read them.",
		"In the log, `query_data(source=\"apiary\")` is one call and there are 12.",
	} {
		assert.Equal(t, text, withoutLeaks(text))
	}
	for _, text := range []string{
		"The columns are:\n\n- **id** (type: bigint)\n- **fetch** (type: timestamp)\n- search (label: Find a hive)\n- navigate (path: Settings, Members)\n\nAll are filled.",
		"There is one.\n\nquery_data (\"hive readings\") has 12 rows.",
		"The loader runs `x = query_data(source='hives')` each night:\n\n```python\nrows = query_data(source='hives')\n```\n\nThen it stops.",
		"It calls:\n\n```js\nfetch({path: \"/prices\"})\n```\n\nevery minute.",
		"Put this in it:\n\n```hcl\nsearch {\n  limit = 3\n}\n```\n\nThen restart.",
		"A row is:\n\n{\"type\": \"function\", \"name\": \"honey\", \"input\": 3}\n\nper hive.",
	} {
		assert.Equal(t, text, withoutLeaks(text))
	}
	assert.Equal(t, "That is all.", withoutLeaks("That is all. query_data(source=\"apiary\")"), "no letter of the words before is lost")
	assert.Equal(t, "Two calls:", withoutLeaks("Two calls:\n\n```json\n{\"name\": \"search\", \"arguments\": {}}\n```\n\n```json\n{\"name\": \"fetch\", \"arguments\": {}}\n````"))
	assert.Equal(t, "Search for the hives:\n\nThat finds two tables.", withoutLeaks("Search for the hives:\n\n```\nsearch {\"query\": \"hives\"}\n```\n\nThat finds two tables."))
}

func TestReasoningThatStreamedIsTakenBack(t *testing.T) {
	h := newHarness(t, PlanLimits{}, answer("They greet me, so I greet them.</think>Good morning."))
	e := &events{}
	require.NoError(t, h.svc.Send(t.Context(), h.alice, "", "Hello there", nil, e))
	_, replies := shown(t, h, e)
	assert.Equal(t, []string{"Good morning."}, replies)
}

func TestTheStreamNeverHasWhatTheKeptAnswerHasNot(t *testing.T) {
	for name, end := range map[string]string{"names": "\n\nsearch, query_data", "a call": "\n\nnavigate({label: \"Pipelines\", path: \"/pipelines\"})"} {
		t.Run(name, func(t *testing.T) {
			h := dataHarness(t, calls(call("q", "query_data", queryIn{Source: "tools", Statement: "SELECT 1 FROM loans"})), answer("Marmot keeps a glossary."+end), answer("Marmot keeps a glossary."+end))
			e := &events{}
			require.NoError(t, h.svc.Send(t.Context(), h.alice, "", "Hello there", nil, e))
			streamed, replies := shown(t, h, e)
			assert.Equal(t, "Marmot keeps a glossary.", streamed)
			assert.Equal(t, []string{"Marmot keeps a glossary."}, replies)
		})
	}
}
