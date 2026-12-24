// Package joinfinder finds joins between tables that nobody declared, by code and without a model: names, types and unique columns propose them, a few read-only counts test them, and each comes out as a fact, a guess or neither with what that rests on.
package joinfinder

import (
	"cmp"
	"context"
	"math"
	"slices"
	"time"
)

// Column is a column with the type its source gives it.
type Column struct{ Name, Type string }

// Table is a table as its source describes it.
type Table struct {
	Schema, Name string
	Columns      []Column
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
	Rows, RowsFound, Values, ValuesFound int64
	// Run are the values found that stand in a run of numbers in To: the next lower and the next higher one there are equally far away. Numbers behind letters count as well. With several columns it is about the last one, among the rows that agree on the others.
	Run int64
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
	OtherType       Doubt = "the values are of another type on the other side"
	ByChance        Doubt = "so few values, or codes that count up, match by chance"
	FromCopy        Doubt = "the table is a copy"
	SeveralFit      Doubt = "several tables fit the name and hold the values"
	RivalNotChecked Doubt = "another table that fits the name was not checked"
	RivalLacks      Doubt = "another table that fits the name lacks some of the values"
	CopyHoldsMore   Doubt = "a copy of the other table holds more of the values"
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
}

// AwaitsWitness reports whether a second source that names the same join settles it without another count: the values are there, and in doubt is only whether they are meant.
func (v Verdict) AwaitsWitness() bool {
	return len(v.Doubts) > 0 && !slices.Contains(v.Doubts, SomeMissing)
}

// Share is the part of From's rows whose value To holds.
func (m Match) Share() float64 {
	if m.Rows == 0 {
		return 0
	}
	return float64(m.RowsFound) / float64(m.Rows)
}

// chance is how likely as many values would all be found if they were drawn at random from around where they stand.
func (m Match) chance() float64 {
	// Of numbers drawn at random so densely, regular have equal gaps on both sides. One more is taken to be regular, since a few values do not show how dense the rest is
	regular := float64(m.Run+1) / float64(m.ValuesFound+1)
	density := 2 * regular / (1 + regular)
	if density >= dense {
		return 1
	}
	return math.Pow(density, float64(m.ValuesFound))
}

const (
	// holds is the share of rows a fact needs, and nearly the share a guess needs.
	holds, nearly = 0.99, 0.90
	// dense is how full a run of whole numbers may be before finding values in it says nothing.
	dense = 0.90
	// unlikely is the chance at which a match may still be a fact.
	unlikely = 0.01
	// few is how many different values a fact needs when the names do not fit exactly, as short lists of codes are much alike.
	few = 10
)

// Limits bound what a run asks of the source.
type Limits struct {
	// Statements is the most a run may ask, and PerTable the most on behalf of one table.
	Statements, PerTable int
}

// DefaultLimits are used where a limit is 0.
var DefaultLimits = Limits{Statements: 400, PerTable: 12}

// Find proposes joins between tables and tests them. The tables most read come first, since the limits may leave the last ones out. How large a table may be and how long a statement may run is up to the caller and the counter.
func Find(ctx context.Context, tables []*Table, counter Counter, limits Limits) []Verdict {
	f := &finder{counter: counter, named: map[string][]hit{}, left: cmp.Or(limits.Statements, DefaultLimits.Statements), perTable: cmp.Or(limits.PerTable, DefaultLimits.PerTable)}
	for _, t := range tables {
		f.tables = append(f.tables, read(t))
	}
	return f.run(ctx)
}
