package tasks

import (
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

func TestAColumnOfMoneyIsToldFromOtherNumbers(t *testing.T) {
	for column, want := range map[string]bool{
		"billed numeric(10,2)": true, "bill numeric": true, "totalPrice double": true, "refund_amount integer": true, "worth money": true, "fees Decimal(18, 4)": true, "late_charge numeric(6,2)": true,
		"id bigint": false, "client_id integer": false, "weight_kg numeric(6,2)": false, "price_id integer": false, "bags integer": false, "paid_at timestamp": false, "bill text": false,
		"tax_rate numeric(5,2)": false, "distance_km numeric(8,2)": false, "payment_count integer": false,
	} {
		name, typ, _ := strings.Cut(column, " ")
		if got := holdsMoney(name, typ); got != want {
			t.Errorf("%s: %t", column, got)
		}
	}
}

func TestTheTablesOfADraftKnowTheirMoney(t *testing.T) {
	s := &Service{
		queries: tableLister{names: []string{"pickups"}},
		catalog: columnReader{columns: map[string]string{"mrn://pickups": `[{"column_name":"collected_on","data_type":"date"},{"column_name":"weight_kg","data_type":"numeric(6,2)"},{"column_name":"billed","data_type":"numeric(10,2)"}]`}},
	}
	cat := &draftCatalogue{CanQuery: []string{"warehouse"}}
	s.draftTables(t.Context(), identityWith(asUser(person("alice")), "assets:view"), cat, "bill the pickups")
	if len(cat.Tables) != 1 || !slices.Equal(cat.Tables[0].money, []string{"billed"}) {
		t.Errorf("%+v", cat.Tables)
	}
}

func TestADraftSaysWhichMoneyItAddsUpWhereThereIsMore(t *testing.T) {
	laundry := []draftTable{{Name: "public.faults", money: []string{"bill"}}, {Name: "public.pickups", money: []string{"billed"}}, {Name: "public.depots"}}
	shop := []draftTable{{Name: "orders", money: []string{"gross", "net"}}, {Name: "refunds", money: []string{"amount"}}, {Name: "payouts", money: []string{"amount"}}}
	for _, c := range []struct {
		name, said, prompt string
		tables             []draftTable
		want               string
	}{
		{"repair bills for billing", "total billing per depot", "Sum faults.bill per depot.", laundry, "The amounts come from faults.bill. pickups.billed holds amounts too: name the one you mean in the instructions if this is not it."},
		{"in words", "what each depot brings in", "Add up the billed column of public.pickups by depot.", laundry, "The amounts come from pickups.billed. faults.bill holds amounts too: name the one you mean in the instructions if this is not it."},
		{"two of one table", "takings every day", "SELECT sum(net) FROM orders", shop, "The amounts come from orders.net. orders.gross, refunds.amount and payouts.amount hold amounts too: name the one you mean in the instructions if this is not it."},
		{"one name in two tables", "money given back", "Sum amount in refunds by day.", shop, "The amounts come from refunds.amount. orders.gross, orders.net and payouts.amount hold amounts too: name the one you mean in the instructions if this is not it."},
		{"no table named", "weekly sales", "Sum gross by day.", shop, "The amounts come from orders.gross. orders.net, refunds.amount and payouts.amount hold amounts too: name the one you mean in the instructions if this is not it."},
		{"the person named it", "add up faults.bill per depot", "Sum faults.bill per depot.", laundry, ""},
		{"no money in it", "count the pickups", "Count the rows of pickups per depot.", laundry, ""},
		{"nothing else to choose", "repair bills", "Sum faults.bill.", laundry[:1], ""},
	} {
		got := (&draftCatalogue{Tables: c.tables, said: c.said}).moneyIssues(c.prompt)
		note := ""
		if len(got) > 0 {
			note = got[0].Note
		}
		if note != c.want || len(got) > 0 && got[0].Fix != "" {
			t.Errorf("%s: %q", c.name, note)
		}
	}
}

func TestAComparisonOfWeeksIsToldFromOtherTalkOfWeeks(t *testing.T) {
	for _, yes := range []string{
		"Each Tuesday at 7am I'd like last week's billing next to the week before's, so I can see whether we're going up or down",
		"Every Monday compare last week's returns with the previous week's",
		"Every Friday, did we ship more than the week before?",
		"On Mondays at 8 show week-on-week takings",
		"Put the last two full weeks of orders side by side every Monday",
		"Tell me each Monday how last week went versus the one before",
		"Weekly, how have pickups changed against the prior week",
	} {
		if !comparesWeeks(yes) {
			t.Errorf("not taken for a comparison: %s", yes)
		}
	}
	for _, no := range []string{
		"Tell me how many faults were noticed last week",
		"Every week list the vans off the road for more than two weeks",
		"Every Monday compare the last 7 days with the 7 days before, not the week before",
		"Compare this week so far with last week",
		"Every Monday compare last week's returns with the forecast",
		"Each week compare depots with each other",
		"Every Monday compare last week with the week before. Our weeks start on Sunday",
		"Compare this month with last month every week",
	} {
		if comparesWeeks(no) {
			t.Errorf("taken for a comparison: %s", no)
		}
	}
}

func TestADraftThatComparesWeeksUsesWholeOnes(t *testing.T) {
	propose := func(instructions string) func(llm.Turn) *llm.Reply {
		return reply(toolCall("c1", draftToolName, map[string]any{
			"name": "Billing by week", "instructions": instructions, "when": map[string]any{"type": "schedule", "cron": "0 7 * * 2"},
		}))
	}
	const says = "Each Tuesday at 7am compare last week's billing with the week before"
	const rolling = "Sum billed from current_date - interval '8 days' to current_date - interval '1 day', and the 7 days before."
	const whole = "Sum billed for each of the last two weeks, Monday to Sunday."
	for _, c := range []struct {
		name    string
		replies []func(llm.Turn) *llm.Reply
		turns   int
		ends    string
	}{
		{"put right when asked", []func(llm.Turn) *llm.Reply{propose(rolling), propose(whole)}, 2, whole + "\n\n" + agent.WholeWeeks},
		{"never put right", []func(llm.Turn) *llm.Reply{propose(rolling), propose(rolling), propose(rolling)}, 3, agent.WholeWeeks + " This goes before any number of days given above."},
		{"right at once", []func(llm.Turn) *llm.Reply{propose(whole)}, 1, whole + "\n\n" + agent.WholeWeeks},
	} {
		a := newActionHarness(t)
		a.model.replies = c.replies
		d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: says})
		if err != nil {
			t.Fatal(err)
		}
		if len(a.model.turns) != c.turns || !strings.HasSuffix(d.Prompt, c.ends) || !slices.ContainsFunc(d.Dropped, func(s string) bool { return strings.HasPrefix(s, "Weeks are counted as whole weeks") }) {
			t.Errorf("%s: %d calls, %q %q", c.name, len(a.model.turns), d.Prompt, d.Dropped)
		}
	}
}
