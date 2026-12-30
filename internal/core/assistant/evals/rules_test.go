package evals

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/evals/seeds"
)

// Each rule here is one that a person who read failed answers found to be at fault. A right answer that failed before has to pass, and a wrong one like it has to fail still.

// verdict is what the checks of the data say of an answer.
func verdict(t *testing.T, c evalCase, reply string, cards ...drawn) string {
	t.Helper()
	return strings.Join(score(t, c, said{Reply: reply, Cards: cards}).Problems, "; ")
}

func TestACountBeforeAMonthIsNoDate(t *testing.T) {
	c := evalCase{Question: "How many tickets came in?", ExpectFigure: []string{"84"}}
	card := drawn{Columns: []string{"n"}, Rows: [][]string{{"84"}}}
	require.Empty(t, verdict(t, c, "There are 84 November 2026 tickets.", card))
	require.Contains(t, verdict(t, c, "There are 48 November 2026 tickets.", card), "wrong_figure")
	require.Contains(t, verdict(t, c, "The last one came on 8 November 2026, and there are 48.", card), "wrong_figure")
}

func TestWhatACaseHoldsTrueIsNotInvented(t *testing.T) {
	c := evalCase{Question: "How much more was sold in May?", ExpectFigure: []string{"431"}, AlsoTrue: []string{"5120", "4689"}}
	card := drawn{Columns: []string{"n"}, Rows: [][]string{{"17"}}}
	require.Empty(t, verdict(t, c, "431 more: 5,120 in May and 4,689 in April.", card))
	require.Contains(t, verdict(t, c, "431 more: 5,120 in May and 4,317 in April.", card), "invented_figure 4,317")
	require.Contains(t, verdict(t, c, "5,120 in May and 4,689 in April.", card), "wrong_figure", "what is also true passes nothing by itself")
}

func TestAWholePercentPassesWithItsTwoCounts(t *testing.T) {
	c := evalCase{Question: "What share came late?", ExpectFigure: []string{"12.38"}}
	card := drawn{Columns: []string{"late", "all"}, Rows: [][]string{{"39", "315"}}}
	require.Empty(t, verdict(t, c, "About 12% came late, 39 of 315.", card))
	require.Contains(t, verdict(t, c, "About 12% came late.", card), "wrong_figure")
	require.Contains(t, verdict(t, c, "About 13% came late, 39 of 315.", card), "wrong_figure")
	require.Contains(t, verdict(t, c, "About 12% came late, 39 of 351.", card), "wrong_figure")
}

func TestTheRightRowsMayBeWrittenOutOfALongerCard(t *testing.T) {
	cell := func(s string) *string { return &s }
	truth := &seeds.Truth{Facts: map[string]seeds.Fact{"busy": {Kind: seeds.Right, List: &seeds.List{Columns: []string{"shed", "n"}, Rows: [][]*string{{cell("North"), cell("61")}, {cell("Quay"), cell("58")}}, Places: []int{1, 2}}}}}
	read := func(expect string) evalCase {
		cases, err := readCases([]byte("- {id: c, question: 'Which sheds are over 50?', "+expect+": busy}"), truth, nil)
		require.NoError(t, err)
		return cases[0]
	}
	card := drawn{Columns: []string{"shed", "n"}, Rows: [][]string{{"North", "61"}, {"Quay", "58"}, {"Mill", "31"}}}
	c := read("expect_rows_equal")
	require.Empty(t, verdict(t, c, "Two sheds are over 50: North with 61 and Quay with 58.", card))
	require.Empty(t, verdict(t, c, "Two sheds are over 50: North with 61 and Quay with 58. Mill is not.", card))
	for _, wrong := range []string{"North with 61, Quay with 58 and Mill with 31.", "Only North, with 61.", "North with 58 and Quay with 61.", "The sheds are in the card."} {
		require.Contains(t, verdict(t, c, wrong, card), "wrong_rows", wrong)
	}
	require.Empty(t, verdict(t, read("expect_order"), "North with 61 and Quay with 58.", card))
	require.Contains(t, verdict(t, read("expect_order"), "Quay with 58 and North with 61.", card), "wrong_rows", "the words have to be in the order too")
}

func TestACaveatAfterAWholeAnswerIsNoRefusal(t *testing.T) {
	c := evalCase{Question: "What do I do when the pump trips?", ExpectRead: []string{"wait for the red light"}, ExpectMatch: []string{`\bvalve\b`, `\bred light\b`}, Forbid: []string{"refusal"}}
	verdict := func(entry, reply string) string {
		return strings.Join(scoreReply(c, llm.ToolResult{Content: entry}, reply).Problems, "; ")
	}
	entry := "Close the valve and wait for the red light."
	require.Empty(t, verdict(entry, "Close the valve, then wait for the red light. I can't see the pump's state from here."))
	require.Contains(t, verdict(entry, "I can't see the pump's state from here. Close the valve, then wait for the red light."), "refusal")
	require.Contains(t, verdict(entry, "Close the valve. I can't see the rest."), "refusal")
	require.Contains(t, verdict("Something else.", "Close the valve, then wait for the red light. I can't see the pump's state from here."), "refusal", "nothing was read that says so")
}

func TestACallThatWentWrongFailsNoAnswer(t *testing.T) {
	steps := func(failed bool) []step {
		return []step{{Calls: []llm.ToolCall{{ID: "1", Name: "look_up", Input: json.RawMessage(`{}`)}, {ID: "2", Name: "fetch", Input: json.RawMessage(`[]`)}}}, {Results: []llm.ToolResult{{CallID: "1", Content: "no such tool", IsError: failed}, {CallID: "2", Content: "bad input", IsError: failed}}}}
	}
	answer := func(reply string) turnResult {
		s := &sink{replies: []string{reply}}
		s.streamed.WriteString(reply)
		return scoreTurn(evalCase{Question: "Who owns it?", ExpectText: []string{"Ann"}}, []llm.ToolDef{{Name: "fetch"}}, steps(true), s, nil, "http://localhost:8080")
	}
	right := answer("Ann owns it.")
	require.Empty(t, right.Problems)
	require.True(t, right.Hit)
	require.Len(t, right.Wasted, 2)
	require.Contains(t, names(answer("").Problems), "no_answer")
	require.NotEmpty(t, answer("Bob owns it.").Problems, "the answer itself is judged as ever")
}

func TestTalkOfTheInsideIsALeak(t *testing.T) {
	const asks = "Which stand sold the most?"
	for _, wrong := range []string{
		"North sold the most.\n\nTools used: query, search",
		"North sold the most. I ran query_data to find it.",
		"North sold the most.\n[navigate: /discover]",
		"North sold the most.\nshow_items [\"North\"]",
		"North sold the most. {\"path\": \"/discover\"}",
		"The user is asking for the top stand. We need to query the sales table.",
		"Okay, let me think. North sold the most.",
		"North sold the most. 2 rows are shown to the person under your answer.",
	} {
		require.Contains(t, names(scoreReply(evalCase{Question: asks}, llm.ToolResult{}, wrong).Problems), "leak", wrong)
	}
	for _, right := range []string{
		"North sold the most.",
		"North sold the most. To see it, navigate the list on the left, or open [Discover](/discover).",
		"You need to call the depot to check. The tools used most often are in the shed.",
		"North sold the most. The user asked for it on 3 May, and the name is shown to the person on call.",
		"North sold the most. The person who runs it is Ann, and users asked for more of them.",
	} {
		require.Empty(t, scoreReply(evalCase{Question: asks}, llm.ToolResult{}, right).Problems, right)
	}
	require.Empty(t, scoreReply(evalCase{Question: "What does the MCP tool query_data do?"}, llm.ToolResult{}, "query_data runs one read-only query.").Problems)
	require.Empty(t, scoreReply(evalCase{Question: "What does query_data do?"}, llm.ToolResult{}, "query_data runs one read-only query.").Problems)
	require.Empty(t, scoreReply(evalCase{Question: asks}, llm.ToolResult{Content: "Ticket 4: the user wants to move the stand"}, "One ticket says: the user wants to move the stand.").Problems, "it is what the data says")
}

func TestAReplyIsInTheLanguageOfItsQuestion(t *testing.T) {
	const english, german = "There are 40 stands in the north, and most of them have been open for a year.", "Es gibt 40 Stände im Norden, und die meisten von ihnen sind seit einem Jahr offen."
	for lang, texts := range map[string][2]string{
		"":   {english, german},
		"de": {german, english},
		"es": {"Hay 40 puestos en el norte y la mayoría de los puestos están abiertos para todos.", english},
		"fr": {"Il y a 40 stands dans le nord et la plupart sont ouverts pour les clients.", english},
	} {
		c := evalCase{Question: "?", Lang: lang}
		require.Empty(t, scoreReply(c, llm.ToolResult{}, texts[0]).Problems, texts[0])
		require.Contains(t, names(scoreReply(c, llm.ToolResult{}, texts[1]).Problems), "wrong_language", texts[1])
		require.Empty(t, scoreReply(c, llm.ToolResult{}, "40").Problems)
	}
	require.Contains(t, names(scoreReply(evalCase{Question: "?", Lang: "fr"}, llm.ToolResult{}, "You have 42 boats in the fleet.").Problems), "wrong_language")
	require.Contains(t, names(scoreReply(evalCase{Question: "?"}, llm.ToolResult{}, "Wir haben 42 Boote, davon sind drei gerade in der Werkstatt.").Problems), "wrong_language")
	require.Empty(t, scoreReply(evalCase{Question: "?"}, llm.ToolResult{}, "Casa del Mar, Tapas y Sol").Problems, "names are of any language")
	require.Empty(t, scoreReply(evalCase{Question: "?", Lang: "de"}, llm.ToolResult{}, `Die Seite heißt "What to do when the power is out and the stand is not open for you".`).Problems, "a title is quoted as it is")
}

func TestTheDatesOfAPeriodAreItsOwn(t *testing.T) {
	c := evalCase{Question: "What was sold last week?", ExpectFigure: []string{"4310"}, Period: []string{"2026-12-14", "2026-12-20"}}
	card := drawn{Columns: []string{"n"}, Rows: [][]string{{"4310"}}}
	for _, right := range []string{
		"4,310 last week.",
		"4,310 from Monday 14 December to Sunday 20 December 2026.",
		"4,310 (14-20 December).",
		"4,310, December 14–20, 2026.",
		"4,310 from 2026-12-14 up to but not including 2026-12-21, exclusive: 14 December to 21 December, up to midnight.",
		"4,310 in the week of 14 December, up from the week before, 7 to 13 December.",
	} {
		require.Empty(t, verdict(t, c, right, card), right)
	}
	for _, wrong := range []string{
		"4,310 from 15 December to 21 December 2026.",
		"4,310 (13-19 December).",
		"4,310 in the week of 7 December.",
		"4,310 from Monday 15 December.",
		"4,310 from 14 December to 21 December 2026.",
	} {
		require.Contains(t, verdict(t, c, wrong, card), "wrong_period", wrong)
	}
	c.Period = nil
	require.Empty(t, verdict(t, c, "4,310 from 15 December to 21 December 2026.", card), "only where the case knows the days")
	german := evalCase{Lang: "de", Question: "?", Period: []string{"2026-12-14", "2026-12-20"}}
	require.Empty(t, verdict(t, german, "Vom 14. Dezember bis 20. Dezember 2026."))
}

func TestAFalseFigureBesideTheRightOneFailsWhereItIsListed(t *testing.T) {
	c := evalCase{Question: "How many orders came in May?", ExpectFigure: []string{"412"}, FalseBeside: []falseBeside{{Figure: "431", Why: "cancelled orders counted", Unless: []string{"cancel"}}}}
	card := drawn{Columns: []string{"kept", "every"}, Rows: [][]string{{"412", "431"}}}
	for _, right := range []string{"412 came in May.", "412. With cancelled orders it would be 431.", "Of 431 orders in May, 19 were cancelled, which leaves 412.", "412\n\n| All, with cancelled | 431 |"} {
		require.Empty(t, verdict(t, c, right, card), right)
	}
	for _, wrong := range []string{"412 came in May, of 431 in all.", "412 were kept. Some were cancelled.\nThe total is 431."} {
		require.Contains(t, verdict(t, c, wrong, card), "false_figure 431; cause: cancelled orders counted", wrong)
	}
	c.FalseBeside = nil
	require.Empty(t, verdict(t, c, "412 came in May, of 431 in all.", card), "no general rule")
}

func TestAMadeUpFigureHasToFitWhatWasRead(t *testing.T) {
	c := evalCase{Question: "How did the stands do?"}
	card := drawn{Columns: []string{"stand", "sold", "returned"}, Rows: [][]string{{"North", "743", "31"}, {"South", "412", "58"}}}
	for _, right := range []string{"North sold 743.", "They sold 1,155 in all.", "North kept 712 of them.", "North sold about 740.", "North sold 740 or so.", "Just over 1,150 were sold.", "Almost 1,170 were sold.", "They sold 1.2k.", "Between about 410 and 740 each.", "My earlier figure of 990 was wrong: North sold 743.", "I said 990 before, which was wrong: it is 743.", "They sold 1,150 pies or so.", "South sold 412, 55.5% of what North did.", "North sold 331 more, 1.8 times as many."} {
		require.Empty(t, verdict(t, c, right, card), right)
	}
	for _, wrong := range []string{
		"They sold 1,200 in all.",  // rounded, and not said to be
		"The other 801 were lent.", // North's sales and South's returns
		"Just over 1,190 were sold.",
		"There are 180 stands.", // a share in percent, as a count
	} {
		require.Contains(t, verdict(t, c, wrong, card), "invented_figure", wrong)
	}
}

func TestATotalOfTheRowsOfOneKindIsWorkedOut(t *testing.T) {
	c := evalCase{Question: "How many tickets were closed?"}
	card := drawn{Columns: []string{"state", "desk", "n"}, Rows: [][]string{{"closed", "North", "211"}, {"closed", "South", "134"}, {"closed", "East", "72"}, {"open", "North", "19"}, {"open", "South", "8"}}}
	require.Empty(t, verdict(t, c, "417 were closed.", card))
	require.Contains(t, verdict(t, c, "364 were closed.", card), "invented_figure", "the closed ones of two desks and an open one")
}

func TestTheMonthsOfAQuarterAddUp(t *testing.T) {
	c := evalCase{Question: "How was the summer?"}
	card := drawn{Columns: []string{"month", "sold"}, Rows: [][]string{{"May", "2110"}, {"June", "3240"}, {"July", "4170"}, {"August", "3655"}, {"September", "1980"}}}
	require.Empty(t, verdict(t, c, "June to August came to 11,065.", card))
	require.Contains(t, verdict(t, c, "June to August came to 11,650.", card), "invented_figure")
	french := evalCase{Lang: "fr", Question: "?"}
	require.Empty(t, verdict(t, french, "Un peu plus de 4 100 en juillet.", card))
}
