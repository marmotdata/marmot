package assistant

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Models work figures out from what they read, and most of those that a check of the figures alone flags are right: "3,570.44 less" for a result of -3570.44, 129 for three rows of 108, 8 and 13, "78.1%" for a part of a remainder. With these rules the check sent back 40 answers instead of 195 over 1,634 runs of three models, and still caught 98% of the wrong figures planted in them. Taking the sum of any cells as well let through nearly twice as many of those, so only rows that belong together are added up.

const (
	// maxSummed, maxPaired and maxPartRows are the most rows of a result whose columns are added up, whose cells are compared and whose cells may be a part of a figure in the answer.
	maxSummed   = 60
	maxPaired   = 12
	maxPartRows = 3
	// maxSingles is how many cells of results of one row count as one row.
	maxSingles = 8
	// maxRemainders bounds the figures of an answer whose remainders after two others are worked out.
	maxRemainders = 40
)

// workings are the figures that follow from the results of queries.
type workings struct {
	// numbers are sums, averages and differences, and shares what one cell is of another as a percentage.
	numbers, shares []float64
	// parts are the cells of the smallest results, any of which may be a part of a figure the answer gives.
	parts []float64
	// singles are the results of one row and few cells, oldest first, since two queries of one figure each are common.
	singles [][]string
}

// add takes in a whole result. A cell that a row lacks is an empty one.
func (w *workings) add(width int, rows [][]string) {
	if len(rows) == 0 || width == 0 {
		return
	}
	even := make([][]string, len(rows))
	for i, row := range rows {
		even[i] = make([]string, width)
		copy(even[i], row)
	}
	rows = even
	if len(rows) <= maxSummed {
		w.groups(rows)
	}
	if len(rows) <= maxPaired {
		w.without(rows)
		w.periods(rows)
		w.pairs(rows)
	}
	if len(rows) <= maxPartRows {
		for _, row := range rows {
			for _, cell := range row {
				if v, ok := cellNumber(cell); ok && v > 0 {
					w.parts = append(w.parts, v)
				}
			}
		}
	}
	if len(rows) == 1 && width <= 3 {
		// A result is read again from the conversation's history and from its card
		w.singles = slices.DeleteFunc(w.singles, func(row []string) bool { return slices.Equal(row, rows[0]) })
		w.singles = append(w.singles, rows[0])
	}
}

// groups adds the sum of each column, and its average weighted by each other column, over all rows and over those that share a value in one or two columns.
func (w *workings) groups(rows [][]string) {
	groups := map[string][][]string{"": rows}
	for _, row := range rows {
		for i, cell := range row {
			// A quarter or a year is a number and still names a group
			if _, isNumber := cellNumber(cell); isNumber && !namesPeriod(cell) {
				continue
			}
			key := strconv.Itoa(i) + cell
			groups[key] = append(groups[key], row)
			for j := i + 1; j < len(row); j++ {
				if _, isNumber := cellNumber(row[j]); !isNumber {
					both := key + "\x00" + strconv.Itoa(j) + row[j]
					groups[both] = append(groups[both], row)
				}
			}
		}
	}
	for _, group := range groups {
		if len(group) < 2 {
			continue
		}
		for i := range group[0] {
			sum, numbers := 0.0, true
			for _, row := range group {
				v, ok := cellNumber(row[i])
				sum, numbers = sum+v, numbers && (ok || row[i] == "")
			}
			if !numbers {
				continue
			}
			w.numbers = append(w.numbers, sum)
			for j := range group[0] {
				total, weight, weights := 0.0, 0.0, i != j
				for _, row := range group {
					v, _ := cellNumber(row[i])
					by, ok := cellNumber(row[j])
					total, weight, weights = total+v*by, weight+by, weights && ok
				}
				if weights && weight != 0 {
					w.numbers = append(w.numbers, total/weight)
				}
			}
		}
	}
}

// without adds the sum of each column less one of its rows.
func (w *workings) without(rows [][]string) {
	for i := range rows[0] {
		sum := 0.0
		var cells []float64
		for _, row := range rows {
			if v, ok := cellNumber(row[i]); ok {
				sum += v
				cells = append(cells, v)
			}
		}
		for _, v := range cells {
			w.numbers = append(w.numbers, sum-v)
		}
	}
}

// periods adds the sums of periods in a row, as three months are a quarter, where the first column names one period after another.
func (w *workings) periods(rows [][]string) {
	for i, row := range rows {
		if !namesPeriod(row[0]) || i > 0 && row[0] == rows[i-1][0] {
			return
		}
	}
	for i := 1; i < len(rows[0]); i++ {
		for from := range rows {
			sum := 0.0
			for _, row := range rows[from:] {
				v, _ := cellNumber(row[i])
				sum += v
				w.numbers = append(w.numbers, sum)
			}
		}
	}
}

// pairs adds the difference of any two cells in one row or one column, and what each is of the other.
func (w *workings) pairs(rows [][]string) {
	pair := func(x, y string) {
		a, ok := cellNumber(x)
		b, also := cellNumber(y)
		if !ok || !also {
			return
		}
		w.numbers = append(w.numbers, a-b)
		w.shares = append(w.shares, sharesOf(a, b)...)
		w.shares = append(w.shares, sharesOf(b, a)...)
	}
	for r, row := range rows {
		for i, cell := range row {
			for _, beside := range row[i+1:] {
				pair(cell, beside)
			}
			for _, below := range rows[r+1:] {
				pair(cell, below[i])
			}
		}
	}
}

// all is everything that follows from the results, signs left out.
func (w *workings) all() (numbers, shares []float64) {
	cells := slices.Concat(w.singles...)
	together := &workings{}
	together.pairs([][]string{cells[max(0, len(cells)-maxSingles):]})
	return absolute(slices.Concat(w.numbers, together.numbers)), absolute(slices.Concat(w.shares, together.shares))
}

// sharesOf is what a is of b as a percentage, and by how much it differs from it.
func sharesOf(a, b float64) []float64 {
	if b == 0 {
		return nil
	}
	return []float64{100 * a / b, 100 * math.Abs(a-b) / math.Abs(b)}
}

// follows are the sums, differences and remainders of two or three figures an answer gives, and what each is of another as a percentage. A part may be one the answer leaves out, when it gives the whole.
func follows(given, parts []float64) (numbers, shares []float64) {
	given = slices.Compact(slices.Sorted(slices.Values(given)))
	for i, a := range given {
		for j, b := range given {
			if i == j {
				continue
			}
			shares = append(shares, sharesOf(a, b)...)
			if i < j {
				numbers = append(numbers, a+b, b-a)
			}
			for k := j + 1; k < len(given) && len(given) <= maxRemainders; k++ {
				if k != i {
					numbers = append(numbers, math.Abs(a-b-given[k]))
				}
			}
		}
		for _, part := range parts {
			// Of a small whole nearly any percentage is some part
			if a >= 100 && part < a {
				shares = append(shares, 100*part/a)
			}
		}
	}
	return numbers, shares
}

var periodCell = regexp.MustCompile(`(?i)^(?:\d{4}-\d{2}(?:-\d{2})?|q[1-4]\b|\d{4}-?q[1-4]$|` + monthNames + `\b)`)

// namesPeriod reports whether a cell names a day, a month, a quarter or a year.
func namesPeriod(cell string) bool {
	if n, err := strconv.Atoi(cell); err == nil {
		return n >= 1 && n <= 12 || n >= 1990 && n <= 2100
	}
	return periodCell.MatchString(cell)
}

var (
	// takesBack is a sentence that says an earlier figure was wrong, and notThis what stands before one.
	takesBack = regexp.MustCompile(`(?i)\b(?:wrong(?:ly)?|miscount(?:ed)?|misread|mistaken?|slip|error|withdraw|correct(?:ed|ing|ion)|should have been|instead of|rather than|(?:my|I had) earlier)\b`)
	notThis   = regexp.MustCompile(`(?i)\bnot\W+$`)
	// countsTables is what follows a number of tables, which the model was shown rather than told.
	countsTables = regexp.MustCompile(`(?i)^\s*(?:other |queryable |catalogu?ed |listed |of the |different )?(?:tables?|sources?|columns?)\b`)
)

// excused reports whether a figure nothing read holds is no invention all the same: this year or the last, a number of tables, or one that was sent back and is now taken back.
func (e *evidence) excused(text string, f proseFigure) bool {
	switch {
	case !f.money && f.end-f.digits == 4 && e.year > 0 && (f.value == float64(e.year) || f.value == float64(e.year-1)):
		return true
	case countsTables.MatchString(plainSpaces(text[f.end:])):
		return true
	}
	return slices.Contains(e.refused, f.name(text)) && (notThis.MatchString(text[:f.start]) || takesBack.MatchString(sentenceAt(text, f.start)))
}

// sentenceAt is the sentence of a text that holds the byte at.
func sentenceAt(text string, at int) string {
	start, end := 0, len(text)
	for _, m := range sentenceEnd.FindAllStringIndex(text, -1) {
		if m[1] > at {
			end = m[1]
			break
		}
		start = m[1]
	}
	return text[start:end]
}

// name is a figure as the model and the person are told of it.
func (f proseFigure) name(text string) string {
	if f.percent(text) {
		return f.text + "%"
	}
	return f.text
}

func (f proseFigure) percent(text string) bool {
	return percentAfter.MatchString(plainSpaces(text[f.end:]))
}

// rounded is how far a whole number that ends in noughts may be from what it was rounded from, such as 94,300 for 94,287, or 0 for one too short to tell.
func (f proseFigure) rounded(digits string) float64 {
	if bare := strings.TrimRight(onlyDigits(digits), "0"); f.value < 1000 || len(bare) < 3 {
		return 0
	}
	return roundedTo(digits) / 2
}
