package assistant

import (
	"math"
	"regexp"
)

// summed is a statement that adds values up.
var summed = regexp.MustCompile(`(?i)\bsum(?:if)?\s*\(`)

// residue is how small a value that is not money is before it reads as zero: below what any figure of a query's is worth telling.
const residue = 1e-6

// aboutZero reports whether a value reads as zero: under half a cent for money, under residue for anything else.
func aboutZero(v float64, money bool) bool {
	if money {
		return cents(v) == 0
	}
	return math.Abs(v) < residue
}

// cancelledNote tells the model that the sums of a result came to about zero, everywhere or nearly, which is what rows that cancel each other out leave: gpt-oss and Qwen both summed every record type of a cost table, where credits net usage off, heard 0 for every service and said the spend was nothing, though the table's notes say which rows are spend. Once, one service of 25 kept a few dollars of tax, so the rest, residues of about 1e-7, went unremarked and the answer was the tax. A real zero stays an answer: the note asks the model to check, not to change it. It reads every row the result has, judging money as the card shows it.
func cancelledNote(statement string, columns []string, rows [][]string, d cardDisplay) fixedWords {
	if len(rows) == 0 || !summed.MatchString(statement) {
		return ""
	}
	// figures counts every number, fractions the ones that are not whole, which a sum of amounts is, and residues those of them that read as zero but are not
	figures, fractions, residues, zero := 0, 0, 0, true
	for _, row := range rows {
		for c, cell := range row {
			v, ok := cellNumber(cell)
			if !ok {
				continue
			}
			column := ""
			if c < len(columns) {
				column = columns[c]
			}
			figures++
			near := aboutZero(v, d.money(column, cell))
			zero = zero && near
			if !wholeCell.MatchString(cell) {
				fractions++
				if near && v != 0 {
					residues++
				}
			}
		}
	}
	if figures == 0 || !zero && (fractions == 0 || residues*2 < fractions) {
		return ""
	}
	return "Every sum in this result, or most of them, is about zero. Rows that cancel each other out give that, such as credits netting off usage: check what the notes on these tables say to count, such as only one record type, and query again with that filter before you answer."
}
