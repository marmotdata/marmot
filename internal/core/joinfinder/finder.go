// Package joinfinder finds joins between tables that nobody declared, by code and without a model: names, types and unique columns propose them, a few read-only counts test them, and each comes out as a fact, a guess or neither with what that rests on.
package joinfinder

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"time"
)

// Column is a column with the type its source gives it.
type Column struct{ Name, Type string }

// Table is a table as its source describes it.
type Table struct {
	// ID is what the caller knows it by, and is only used to settle a guess.
	ID           string
	Schema, Name string
	// Database is set where the tables are in several, and no count reads two of them. Schema then says it as well.
	Database string
	Columns  []Column
	// Key is the primary key the source holds the rows to. Leave it out where a source accepts a key without checking it.
	Key []string
}

// Join says that From's columns hold values of To's columns, pair by pair.
type Join struct {
	From, To               *Table
	FromColumns, ToColumns []string
}

// Compare is how the values of the two sides are compared.
type Compare int

const (
	// AsIs compares values of one type.
	AsIs Compare = iota
	// AsText compares them as text without blanks, capitals and zeros in front.
	AsText
)

// Held is what a column holds: rows with a value, and different values.
type Held struct{ Filled, Distinct int64 }

// Match is what counting a join gave.
type Match struct {
	// Rows are the rows of From with a value and Values the different values in them. RowsFound and ValuesFound are those To holds.
	Rows        int64 `json:"rows"`
	RowsFound   int64 `json:"rows_found"`
	Values      int64 `json:"values"`
	ValuesFound int64 `json:"values_found"`
	// Run are the values found that stand in a run of numbers in To: of the gaps to the next two on either side, two that touch are equal. The number of a code counts as well, and its last letter where it ends in one. With several columns it is about the last one, among the rows that agree on the others.
	Run int64 `json:"run"`
	// Of are the different values of To, Past those above the highest one of From, Between those from its lowest to its highest and Holes the places there where To skips numbers. All are 0 where no whole numbers are compared.
	Of      int64 `json:"of"`
	Past    int64 `json:"past"`
	Between int64 `json:"between"`
	Holes   int64 `json:"holes"`
}

// What a Counter answers where nothing was asked. Any other error is that of a count that was made and gave no result.
var (
	// ErrMayNot means that the caller does not let this be counted, which another try would not change.
	ErrMayNot = errors.New("it may not be counted")
	// ErrStop means that nothing more is to be asked in this run.
	ErrStop = errors.New("the source is left alone")
)

// Due is whether columns are to be tried in this run.
type Due int

const (
	NotDue Due = iota
	IsDue
	// Lapses means that what was counted of them is soon too old to be told, so that they go before all others.
	Lapses
)

// Line is the order in which columns have their turn, since a run may end before it has come to all of them.
type Line interface {
	// Turn says when the joins of some columns were last tried, which is never where last is zero, and whether they are due.
	Turn(from *Table, columns []string) (last time.Time, due Due)
	// Tried tells that they were, with the errors of the counts that gave no result. Columns the run did not get through are not told of, as long as it was other columns that took up its limits.
	Tried(from *Table, columns []string, err error)
}

// Counter answers counts about tables. An error means not counted, whatever the reason.
type Counter interface {
	// Hold counts the rows of a table and what some of its columns hold, in one statement.
	Hold(ctx context.Context, t *Table, columns []string) (rows int64, held []Held, err error)
	// Match counts how much of a join holds, in one statement.
	Match(ctx context.Context, j Join, how Compare) (Match, error)
}

// Standing is what a join is taken for.
type Standing string

const (
	Fact    Standing = "fact"
	Guess   Standing = "guess"
	Dropped Standing = "dropped"
	// NotChecked means that a count failed or did not run, which says nothing of the join.
	NotChecked Standing = "not checked"
)

// Doubt is a reason why a join whose values were found is a guess.
type Doubt string

const (
	SomeMissing     Doubt = "some values are missing on the other side"
	TypeBeside      Doubt = "a column beside it says which table each row means"
	OtherType       Doubt = "the values are of another type on the other side"
	ByChance        Doubt = "so few values, or codes that count up, match by chance"
	FromCopy        Doubt = "the table is a copy"
	SeveralFit      Doubt = "several tables fit the name and hold the values"
	RivalNotChecked Doubt = "another table that fits the name was not checked"
	RivalLacks      Doubt = "another table that fits the name lacks some of the values"
	CopyHoldsMore   Doubt = "a copy of the other table holds more of the values"
	// JoinedElsewhere is the one doubt that no count raises, see Settle.
	JoinedElsewhere Doubt = "people join it to another table"
)

// Verdict is what became of one join and what that rests on.
type Verdict struct {
	Join
	Standing Standing
	// Reason says in a few words why the join stands as it does.
	Reason string
	// Doubts are why a join whose values were found is no fact, all of them. One that was dropped for another table has them too, as a witness may name that one.
	Doubts  []Doubt
	Compare Compare
	Match   Match
	At      time.Time
	// Witness is what settled a guess, see Settle.
	Witness *Seen
}

// AwaitsWitness reports whether a second source that names the same join settles it without another count: the values are there, and in doubt is only whether they are meant. Where each row says which table it means, the join holds for some of them alone.
func (v Verdict) AwaitsWitness() bool {
	return len(v.Doubts) > 0 && !slices.Contains(v.Doubts, SomeMissing) && !slices.Contains(v.Doubts, TypeBeside)
}

// Code is what the verdict rests on in the same words every time, so that verdicts can be counted by it.
func (v Verdict) Code() string {
	switch {
	case v.Witness != nil:
		return "seen"
	case v.Standing == Fact && v.Match.chance() > unlikely:
		return "running numbers"
	case v.Standing == Fact:
		return "counted"
	case v.Standing == Guess:
		return string(v.Doubts[0])
	}
	return string(v.Standing)
}

// Share is the part of From's rows whose value To holds.
func (m Match) Share() float64 {
	if m.Rows == 0 {
		return 0
	}
	return float64(m.RowsFound) / float64(m.Rows)
}

// follows reports whether running numbers are To's and not those of another list that counts up: From's end where To's do, and none is one that To skips, though From uses enough of the others to have met one. Another list does either once in a hundred times. Neither is enough alone, as two lists may grow in step or leave out the same numbers.
func (m Match) follows() bool {
	if m.Between == 0 || m.RowsFound < m.Rows {
		return false
	}
	used := float64(m.Values) / float64(m.Between)
	return float64(m.Past+1) <= unlikely*float64(m.Of) && math.Pow(1-used, float64(m.Holes)) <= unlikely
}

// chance is how likely as many values would all be found if they were drawn at random from around where they stand.
func (m Match) chance() float64 {
	// One more is taken to stand in a run, since a few values do not show how dense the rest is
	runs := float64(m.Run+1) / float64(m.ValuesFound+1)
	if runs >= dense {
		return 1
	}
	// Of numbers drawn at random at a density, each two gaps that touch are equal with a chance of density/(2-density), and there are three such pairs
	equal := 1 - math.Cbrt(1-runs)
	density := 2 * equal / (1 + equal)
	return math.Pow(density, float64(m.ValuesFound))
}

const (
	// holds is the share of rows a fact needs, and nearly the share a guess needs.
	holds, nearly = 0.99, 0.90
	// dense is the part of the values that may stand in a run before finding them says nothing. Numbers of which a quarter is left out at random reach it.
	dense = 0.95
	// unlikely is the chance at which a match may still be a fact.
	unlikely = 0.01
	// few is how many different values a fact needs, and more how many when the names do not fit exactly, as short lists of codes are much alike.
	few, more = 5, 10
	// aside is the part of the statements, one in so many, that columns whose names tell no table may use before all others had their turn. Each may take many.
	aside = 4
	// maxSharing is how many tables are asked at most whether they have uuids of another.
	maxSharing = 20
)

// Limits bound what a run asks of the source.
type Limits struct {
	// Statements is the most a run may ask, and PerTable the most on behalf of one table.
	Statements, PerTable int
	// Line, where there is one, has those go first whose count lapses, then those never tried and then the one tried longest ago, and leaves out what is not due. A run can count again what an earlier one counted, so none lapses for want of a turn.
	Line Line
	// Wrong, where there is one, tells which joins are known to be wrong. They are not counted and stand in the way of no other.
	Wrong func(Join) bool
	// Decided, where there is one, is given all verdicts so far each time the turn of some columns is over. No later turn changes them or adds to those about the same columns.
	Decided func(ctx context.Context, all []Verdict)
}

// DefaultLimits are used where a limit is 0.
var DefaultLimits = Limits{Statements: 400, PerTable: 20}

// Find proposes joins between tables and tests them. The tables most read come first, since the limits may leave the last ones out for now. How large a table may be and how long a statement may run is up to the caller and the counter.
func Find(ctx context.Context, tables []*Table, counter Counter, limits Limits) []Verdict {
	f := &finder{counter: counter, line: limits.Line, wrong: limits.Wrong, decided: limits.Decided, named: map[string][]hit{}, statements: cmp.Or(limits.Statements, DefaultLimits.Statements), perTable: cmp.Or(limits.PerTable, DefaultLimits.PerTable)}
	f.left = f.statements
	for i, t := range tables {
		f.tables = append(f.tables, read(t))
		f.tables[i].place = i
	}
	return f.run(ctx)
}
