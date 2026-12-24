// Package joinfinder finds joins between tables that nobody declared, by code and without a model: names, types and unique columns propose them, a few read-only counts test them, and each comes out as a fact, a guess or neither with what that rests on.
package joinfinder

import (
	"cmp"
	"context"
	"math"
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
	// Room is how many values lie between the lowest and the highest of From and Taken how many of those To holds, for whole numbers also when kept as text. With several columns it is about the last one, summed over the values of the others. 0 means that the values are no numbers.
	Room, Taken int64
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

// Verdict is what became of one join and what that rests on.
type Verdict struct {
	Join
	Standing Standing
	// Reason says in a few words why the join stands as it does.
	Reason  string
	Compare Compare
	Match   Match
	At      time.Time
}

// Share is the part of From's rows whose value To holds.
func (m Match) Share() float64 {
	if m.Rows == 0 {
		return 0
	}
	return float64(m.RowsFound) / float64(m.Rows)
}

// chance is how likely as many values would all be found if they were drawn at random from the numbers between the lowest and the highest.
func (m Match) chance() float64 {
	if m.Room == 0 {
		return 0
	}
	density := min(1, float64(m.Taken)/float64(m.Room))
	if density >= dense {
		return 1
	}
	return math.Pow(density, float64(m.Values))
}

const (
	// holds is the share of rows a fact needs, and nearly the share a guess needs.
	holds, nearly = 0.99, 0.90
	// dense is how full a run of whole numbers may be before finding values in it says nothing.
	dense = 0.90
	// unlikely is the chance at which a match of numbers may still be a fact.
	unlikely = 0.001
	// few is how many different values are too few to speak for a join whose names leave a doubt.
	few = 10
)

// Limits bound what a run asks of the source.
type Limits struct {
	// Statements is the most a run may ask, and PerTable the most on behalf of one table.
	Statements, PerTable int
}

// DefaultLimits are used where a limit is 0.
var DefaultLimits = Limits{Statements: 400, PerTable: 12}

// maxRivals is how many tables are tried for one column.
const maxRivals = 4

// Find proposes joins between tables and tests them. The tables most read come first, since the limits may leave the last ones out.
func Find(ctx context.Context, tables []*Table, counter Counter, limits Limits) []Verdict {
	f := &finder{tables: tables, counter: counter, left: cmp.Or(limits.Statements, DefaultLimits.Statements), perTable: cmp.Or(limits.PerTable, DefaultLimits.PerTable), asked: map[*Table]int{}, unique: map[*Table]map[string]answer{}, copyOf: map[*Table]*Table{}}
	return f.run(ctx)
}
