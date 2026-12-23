package evals

import (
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
	require.Contains(t, verdict(t, read("expect_order"), "North with 61 and Quay with 58.", card), "wrong_rows", "an order is looked for in the card")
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
