package joinfinder

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// letters writes a number without a digit, as a digit at the end of a name says something else.
func letters(n int) string {
	return strings.Map(func(r rune) rune { return r - '0' + 'g' }, fmt.Sprint(n))
}

// gaps runs a source every day and gives how many columns were tried, those that tell a table and those that tell none, and the most days between two tries of one or since its last.
func gaps(m *memory, days int) (named, nameless, longest int) {
	d := &diary{last: map[string]int{}, lapses: 30}
	before := map[string]int{}
	for range days {
		d.tried(m, Limits{})
		for what := range d.errs {
			if was, ok := before[what]; ok {
				longest = max(longest, d.day-was)
			}
			before[what] = d.day
		}
	}
	for what, day := range before {
		longest = max(longest, days-day)
		if strings.HasSuffix(what, "_by") {
			nameless++
		} else {
			named++
		}
	}
	return named, nameless, longest
}

func TestNothingCountedLapsesForWantOfATurn(t *testing.T) {
	sizes := []int{200, 450, 1000}
	if os.Getenv("MARMOT_TEST_JOIN_SWEEP") != "" {
		sizes = append(sizes, 5000)
	}
	for _, size := range sizes {
		for _, wide := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d tables, wide %t", size, wide), func(t *testing.T) {
				m := &memory{}
				customers, users := ids(1, 6), ids(2, 6)
				m.add("customers", "id", "id uuid", customers)
				m.add("users", "id", "id uuid", users)
				for i := range size {
					columns := []any{"id uuid", ids(i+3, 6), "customer_id uuid", customers, "created_by uuid", users}
					if wide {
						for _, role := range []string{"old", "new", "first", "last", "main", "other", "billed", "shipped", "asked", "paid", "sent"} {
							columns = append(columns, role+"_customer_id uuid", customers)
						}
						columns = append(columns, "changed_by uuid", users, "seen_by uuid", users)
					}
					m.add("t"+letters(i)+"q", "id", columns...)
				}
				start := time.Now()
				named, nameless, longest := gaps(m, 90)
				t.Logf("tried %d columns that name a table and %d that name none; the longest wait was %d days (%s)", named, nameless, longest, time.Since(start))
				require.Less(t, longest, 60, "what was counted is told for 60 days")
				if !wide {
					require.Equal(t, size, named)
				}
				if size < 1000 && !wide {
					require.Equal(t, size, nameless)
				}
			})
		}
	}
}

// One run comes nowhere near the end of such a source. After as many as it takes, every join there is was found and no other is told.
func TestAWorldLargerThanOneRun(t *testing.T) {
	m := &memory{}
	want := map[string]string{}
	const things, tables = 24, 560
	// No two lists of ids share more than a few numbers
	numbers := func(thing, part int) (out []string) {
		for i := range 40 {
			i -= i % part
			out = append(out, fmt.Sprint((i+3)*(i+3)*997+thing*7919+i*thing))
		}
		return out
	}
	for i := range things {
		m.add("thing"+letters(i)+"s", "id", "id bigint", numbers(i, 1), "label text", numbers(i+100, 1))
	}
	for i := range tables {
		name := "note" + letters(i)
		columns := []any{"id bigint", numbers(i+200, 1)}
		for _, k := range []int{i % things, (i*7 + 5) % things} {
			column := "thing" + letters(k) + "_id"
			if want[name+"."+column] != "" {
				continue
			}
			want[name+"."+column] = "thing" + letters(k) + "s"
			columns = append(columns, column+" bigint", numbers(k, 2))
		}
		// The name fits, but the values are those of a system elsewhere
		if k := (i*11 + 13) % things; want[name+".thing"+letters(k)+"_id"] == "" {
			columns = append(columns, "thing"+letters(k)+"_id bigint", numbers(k+5000, 2))
		}
		m.add(name, "id", columns...)
	}
	d := &diary{last: map[string]int{}, lapses: 30}
	found, runs := map[string]string{}, 0
	for len(found) < len(want) && runs < 20 {
		d.day, runs = d.day+1, runs+1
		d.errs, m.asked = map[string]error{}, nil
		for _, v := range Find(context.Background(), m.tables, m, Limits{Line: d}) {

			if v.Standing == Fact {
				what := v.From.Name + "." + v.FromColumns[0]
				require.Equal(t, want[what], v.To.Name, what)
				found[what] = v.To.Name
			}
		}
		require.LessOrEqual(t, len(m.asked), DefaultLimits.Statements)
	}
	t.Logf("%d joins of %d tables found in %d runs", len(found), len(m.tables), runs)
	require.Equal(t, want, found)
	require.Greater(t, runs, 2, "it is to be more than a run can count")
}

// Whoever keeps verdicts on the way relies on it: none changes later, and each time all about some columns are there.
func TestWhatIsDecidedStaysAsItIs(t *testing.T) {
	m := &memory{}
	customers, users := ids(1, 30), ids(2, 30)
	m.add("customers", "id", "id uuid", customers)
	m.add("users", "id", "id uuid", users)
	m.add("accounts", "id", "id uuid", users)
	m.add("orders", "id+line", "id uuid", ids(3, 30), "line integer", ids(4, 30), "customer_id uuid", customers)
	for i := range 40 {
		m.add("t"+letters(i)+"q", "id", "id uuid", ids(i+5, 30), "customer_id uuid", customers, "created_by uuid", users, "order_id uuid", ids(3, 30), "line integer", ids(4, 30))
	}
	for _, limit := range []int{40, 400} {
		m.asked = nil
		var times []int
		var all [][]Verdict
		end := Find(t.Context(), m.tables, m, Limits{Statements: limit, Decided: func(_ context.Context, so []Verdict) {
			times, all = append(times, len(m.asked)), append(all, slices.Clone(so))
		}})
		require.Greater(t, len(times), 40)
		require.Equal(t, end, all[len(all)-1])
		before := 0
		had := map[string]bool{}
		for _, so := range all {
			require.Equal(t, end[:len(so)], so)
			turn := map[string]bool{}
			for _, v := range so[before:] {
				turn[v.From.Name+"."+strings.Join(slices.Sorted(slices.Values(v.FromColumns)), "+")] = true
			}
			for what := range turn {
				require.False(t, had[what], what)
				had[what] = true
			}
			before = len(so)
		}
	}
}
