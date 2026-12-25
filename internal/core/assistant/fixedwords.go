package assistant

import (
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// fixedWords are Marmot's own words to the model beside a result. They stand outside the data tag, where the model is told to follow what it reads, so they are only ever constants: a name or a value from the catalogue, the data or a statement goes inside the tag. The type keeps it so, since text that was put together is a string and does not fit it.
type fixedWords string

// What the model is to do about a doubt. What the doubt is about is beside the rows, inside the data tag.
const (
	askRange     fixedWords = "Run the query again with the whole day or period, as it is written out there."
	askHeld      fixedWords = "Run the query again with the values the column holds."
	askMeant     fixedWords = "Run the query again with the value that is meant, or look for the person's word in another column, table or source. If you find it nowhere, say so instead of giving 0."
	askElsewhere fixedWords = "The person's word may be in another column, table or source: look there, and run the query again if it is. If you find it nowhere, say so instead of giving 0."
	askPart      fixedWords = "The column has too many values to list, so look for part of the word with LIKE."
	askLike      fixedWords = "Look for part of the word with LIKE."
	askCount     fixedWords = "Do not list the values that may be sensitive: count the rows that hold part of the word with LIKE."
	askLook      fixedWords = "Read the column's values with the statement given there, then run your query again if they are written another way."
	askBlanks    fixedWords = "Unless the person wants the rows with no value left out, run the query again with the condition given there that keeps them."
	askJoinKind  fixedWords = "Join the table named there and run the query again with a condition on the column that holds the word."
	askCondition fixedWords = "Read the values of the likeliest column, as with the statement given there, and run the query again with a condition on it."
	askSome      fixedWords = "Read the values of the likeliest column, as with the statement given there, and run the query again with a condition on it. Do not list the values that may be sensitive."
	askUnseen    fixedWords = "Do not list the values that may be sensitive: run the query again with a condition on the likeliest column."
	askOnce      fixedWords = "To take each row in once, look in each table that can have several for one with EXISTS or total it in a subquery instead of joining it."
	askOnceAll   fixedWords = "To take each row in once, total each table that can have several for one in a subquery with one row for each value it is joined on, and join that."
	askThrough   fixedWords = "Join them the way given there and run the query again."
	askEach      fixedWords = "Run the query again with the column named there in the select list and in GROUP BY."
	askNames     fixedWords = "Join the table that has the names, run the query again with the name in place of the id, and answer with the names."
	askNewer     fixedWords = "If the statement's own dates leave out newer rows, change them. Otherwise this table may be a summary that is no longer filled, and newer rows may be in another table: find the one with a row for each single thing counted here, with search and fetch, and query that. Do not answer with an earlier year in place of the one asked about, unless no table has newer rows, and then say so first."
	askNewest    fixedWords = "If the statement's dates are not the period asked about, change them. Before you say there was none, query the newest date there is with max, on the column named there. If that is before the period, the table may be a summary that is no longer filled, and none is not the answer: find the table with a row for each single thing counted here, with search and fetch, and query that."
)

// What the model is told beside a result whatever the doubts.
const (
	checkQuery   fixedWords = "Check the query before you answer, against what is said of it under \"About this query\":"
	checkTables  fixedWords = "Check the query against what the catalogue says of its tables under \"About these tables\"."
	chartAnswer  fixedWords = "The chart only supports your answer: still give the answer itself in your sentence, with its figures as this result gives them, never only that it is in the chart. Do not list the rows again."
	chartRanked  fixedWords = "The chart only supports your answer: still give the answer itself in your sentence, with its figures as this result gives them, such as the total and the largest given under \"The chart\", never only that it is in the chart. Do not list the rows again."
	chartLargest fixedWords = "The chart only supports your answer: still give the answer itself in your sentence, with its figures as this result gives them, such as the largest given under \"The chart\", never only that it is in the chart. Do not list the rows again."
	chartTotals  fixedWords = "The chart only supports your answer: still give the answer itself in your sentence, with its figures as this result gives them, such as the largest over the whole span by its total, never only that it is in the chart. Name the one or two that matter rather than every one. Do not list the rows again."
	chartCut     fixedWords = "The query may have left out rows, so never give the sum of these as the total of all."
	linkPage     fixedWords = "Answer from what the page says and end with a link to it by its full address, such as [MCP server](https://marmotdata.io/docs/MCP/)."
	chartPartial fixedWords = "The period the chart leaves out is not over yet: leave it out of the figures you give too, or say they include a partial period."
)

// besideTag is what follows a result's data tag, each once.
func besideTag(said ...fixedWords) string {
	var b strings.Builder
	for i, s := range said {
		if s != "" && !slices.Contains(said[:i], s) {
			b.WriteString("\n\n" + string(s))
		}
	}
	return b.String()
}

// besidePage is what follows a page of the documentation that was read. It is added after what was read is noted, or the address in it would count as one the model was given.
func besidePage(call llm.ToolCall, r llm.ToolResult) string {
	if call.Name != toolDocsPage || r.IsError {
		return ""
	}
	return besideTag(linkPage)
}

// asksOf is what to do about each doubt, one to a line and each once.
func asksOf(doubts []doubt) []fixedWords {
	var out []fixedWords
	for _, d := range doubts {
		if d.ask != "" && !slices.Contains(out, d.ask) {
			out = append(out, d.ask)
		}
	}
	return out
}

// listed is several fixed words as a list.
func listed(asks []fixedWords) string {
	var b strings.Builder
	for _, a := range asks {
		b.WriteString("\n- " + string(a))
	}
	return b.String()
}
