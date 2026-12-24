package sample

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestMain(m *testing.M) {
	pgtest.Beside(8)
	code := pgtest.Main(m)
	if err := dropFilled(); err != nil {
		fmt.Fprintln(os.Stderr, "dropping the filled database:", err)
		code = max(code, 1)
	}
	os.Exit(code)
}

// truth works the answers out in Go from the rows themselves, sharing nothing with the questions' SQL.
type truth struct {
	tickets, ticketsWithRefunds, seats, sold, soldWithRefunds, back, refunds map[string]int
}

func readTruth(t *testing.T, conn *pgx.Conn) truth {
	t.Helper()
	ctx := context.Background()
	names := func(table string) map[int]string {
		rows, err := conn.Query(ctx, table)
		require.NoError(t, err)
		out := map[int]string{}
		var id int
		var name string
		_, err = pgx.ForEachRow(rows, []any{&id, &name}, func() error { out[id] = name; return nil })
		require.NoError(t, err)
		return out
	}
	films, cinemas := names("select film_id, title from films"), names("select cinema_id, name from cinemas")
	type screen struct{ cinema, seats int }
	screens := map[int]screen{}
	rows, err := conn.Query(ctx, "select screen_id, cinema_id, seats from screens")
	require.NoError(t, err)
	var a, b, c int
	_, err = pgx.ForEachRow(rows, []any{&a, &b, &c}, func() error { screens[a] = screen{b, c}; return nil })
	require.NoError(t, err)

	got := truth{map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}}
	type screening struct{ film, screen int }
	screenings := map[int]screening{}
	rows, err = conn.Query(ctx, "select screening_id, film_id, screen_id from screenings")
	require.NoError(t, err)
	_, err = pgx.ForEachRow(rows, []any{&a, &b, &c}, func() error {
		screenings[a] = screening{b, c}
		got.seats[cinemas[screens[c].cinema]] += screens[c].seats
		return nil
	})
	require.NoError(t, err)

	rows, err = conn.Query(ctx, "select screening_id, tickets, (paid * 100)::int, refunded_on is not null from bookings")
	require.NoError(t, err)
	var refunded bool
	_, err = pgx.ForEachRow(rows, []any{&a, &b, &c, &refunded}, func() error {
		film, cinema := films[screenings[a].film], cinemas[screens[screenings[a].screen].cinema]
		got.ticketsWithRefunds[film] += b
		got.soldWithRefunds[cinema] += b
		if refunded {
			got.back[cinema] += c
			got.refunds[cinema]++
			return nil
		}
		got.tickets[film] += b
		got.sold[cinema] += b
		return nil
	})
	require.NoError(t, err)
	return got
}

// ranked lists the names with the highest number first.
func ranked(by map[string]int) []string {
	var names []string
	for n := range by {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool { return by[names[i]] > by[names[j]] })
	return names
}

// clearlyFirst fails unless the first is at least a tenth above the second, so nobody could call the answer a tie.
func clearlyFirst(t *testing.T, by map[string]int, first string) {
	t.Helper()
	r := ranked(by)
	require.Equal(t, first, r[0])
	require.Greater(t, by[r[0]]*10, by[r[1]]*11, "%s and %s are too close", r[0], r[1])
}

func answer(t *testing.T, conn *pgx.Conn, sql string) [][]string {
	t.Helper()
	rows, err := conn.Query(context.Background(), sql, pgx.QueryExecModeSimpleProtocol)
	require.NoError(t, err)
	defer rows.Close()
	var out [][]string
	for rows.Next() {
		var row []string
		for _, v := range rows.RawValues() {
			row = append(row, string(v))
		}
		out = append(out, row)
	}
	require.NoError(t, rows.Err())
	return out
}

// The answers follow the day the sample is loaded on, so each is checked on every day of a week, over New Year and on a leap day.
func TestEachQuestionHasOneRightAnswer(t *testing.T) {
	t.Parallel()
	days := []string{"2027-01-01", "2028-02-29"}
	for d := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC); len(days) < 9; d = d.AddDate(0, 0, 1) {
		days = append(days, d.Format(time.DateOnly))
	}
	for _, on := range days {
		t.Run(on, func(t *testing.T) {
			t.Parallel()
			day, err := time.Parse(time.DateOnly, on)
			require.NoError(t, err)
			c, err := readCatalog(day)
			require.NoError(t, err)
			require.Len(t, c.Questions, 3)
			pool := pgtest.EmptyDB(t)
			held, err := pool.Acquire(context.Background())
			require.NoError(t, err)
			defer held.Release()
			conn := held.Conn()
			require.NoError(t, fill(context.Background(), conn, day))
			want := readTruth(t, conn)

			var films [][]string
			for _, f := range ranked(want.tickets) {
				films = append(films, []string{f, fmt.Sprint(want.tickets[f])})
			}
			require.Equal(t, films, answer(t, conn, c.Questions[0].SQL))
			clearlyFirst(t, want.tickets, "Captain Biscuit and the Soggy Sea")
			clearlyFirst(t, want.ticketsWithRefunds, "Captain Biscuit and the Soggy Sea")

			full, fullWithRefunds := map[string]int{}, map[string]int{}
			for cinema, seats := range want.seats {
				full[cinema] = (200*want.sold[cinema] + seats) / (2 * seats)
				fullWithRefunds[cinema] = 100 * want.soldWithRefunds[cinema] / seats
			}
			rows := answer(t, conn, c.Questions[1].SQL)
			require.Len(t, rows, 6)
			var last = 101
			for _, r := range rows {
				require.Equal(t, []string{fmt.Sprint(want.seats[r[0]]), fmt.Sprint(want.sold[r[0]]), fmt.Sprint(full[r[0]])}, r[1:], r[0])
				require.LessOrEqual(t, full[r[0]], last)
				last = full[r[0]]
			}
			clearlyFirst(t, full, "Quillbury")
			clearlyFirst(t, fullWithRefunds, "Quillbury")
			var order, orderWithRefunds []string
			for _, r := range rows {
				order = append(order, r[0])
			}
			orderWithRefunds = ranked(fullWithRefunds)
			require.Equal(t, order, orderWithRefunds, "whether refunded tickets count changes no place")
			require.Equal(t, "Caldmere", rows[5][0], "the largest cinema is the emptiest")

			rows = answer(t, conn, c.Questions[2].SQL)
			var back [][]string
			for _, cinema := range ranked(want.back) {
				back = append(back, []string{cinema, fmt.Sprintf("%d.%02d", want.back[cinema]/100, want.back[cinema]%100), fmt.Sprint(want.refunds[cinema])})
			}
			require.Equal(t, back, rows)
			clearlyFirst(t, want.back, "Ambercombe")
			clearlyFirst(t, want.refunds, "Ambercombe")

			var first, end time.Time
			require.NoError(t, conn.QueryRow(context.Background(), "select min(starts_at)::date, max(starts_at)::date from screenings").Scan(&first, &end))
			require.Equal(t, day.AddDate(0, 0, -42), first)
			require.Equal(t, day.AddDate(0, 0, -1), end)
			var strangers int
			require.NoError(t, conn.QueryRow(context.Background(), "select count(*) from bookings b join screenings s using (screening_id) join members m using (member_id) where m.joined_on > s.starts_at").Scan(&strangers))
			require.Zero(t, strangers, "a member booked before joining")
			var over int
			require.NoError(t, conn.QueryRow(context.Background(), "select count(*) from (select 1 from bookings join screenings using (screening_id) join screens using (screen_id) group by screening_id, seats having sum(tickets) > seats) q").Scan(&over))
			require.Zero(t, over, "a screening sold more tickets than it has seats")
		})
	}
}

// Every name the catalog mentions is in it or in the database.
func TestCatalogNamesOnlyWhatThereIs(t *testing.T) {
	t.Parallel()
	c, err := readCatalog(time.Now())
	require.NoError(t, err)
	var teams, terms, things []string
	for _, x := range c.Teams {
		teams = append(teams, x.Name)
	}
	for _, x := range c.Terms {
		terms = append(terms, x.Name)
		require.Contains(t, teams, x.Owner)
	}
	has := func(names, among []string) {
		t.Helper()
		for _, n := range names {
			require.Contains(t, among, n)
		}
	}
	for _, x := range c.Tables {
		require.Regexp(t, regexp.MustCompile(`(?m)^create (table|view) `+x.Name+` `), schemaSQL)
		things = append(things, x.Name)
		has(x.Owners, teams)
		has(x.Terms, terms)
		for _, col := range x.Columns {
			require.Regexp(t, regexp.MustCompile(`(?m)^\t`+col.Name+` `), schemaSQL)
			has(col.Terms, terms)
		}
	}
	for _, x := range c.Others {
		things = append(things, x.Name)
	}
	for _, x := range c.Others {
		has(x.Owners, teams)
		has(slices.Concat(x.Reads, x.Feeds), things)
	}
	for _, x := range c.Knowledge {
		has(x.About, things)
		has(x.Owners, teams)
	}
	require.NotContains(t, catalogYAML+schemaSQL+dataSQL, "—")
	require.Empty(t, regexp.MustCompile(`[\w.]+@[\w.]+`).FindAllString(strings.ReplaceAll(catalogYAML+schemaSQL, "@example.org", ""), -1))
}
