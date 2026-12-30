package assistant

import "testing"

func TestSumsThatCancelOutAskForTheTablesFilter(t *testing.T) {
	rows := func(cells ...[]string) [][]string { return cells }
	columns := []string{"date", "service", "spend"}
	// Seen in use: every service's credits cancelled its usage but one's, which kept its tax
	var residues [][]string
	for i := range 24 {
		residues = append(residues, []string{"2026-12", "service " + string(rune('a'+i)), []string{"-9.69e-08", "1.265e-07", "0"}[i%3]})
	}
	residues = append(residues, []string{"2026-12", "EC2 - Other", "8.590000123"})
	const bySum = "SELECT date, service, sum(amount_usd) AS spend FROM costs.aws_daily GROUP BY date, service"
	for _, c := range []struct {
		name, statement string
		rows            [][]string
		want            bool
	}{
		{"credits against usage, per service", bySum, rows([]string{"2026-11-27", "Amazon S3", "0"}, []string{"2026-11-27", "EC2 - Other", "0"}), true},
		{"noise", "SELECT SUM(amount) AS total FROM t", rows([]string{"-1.9799999999999999e-07"}), true},
		{"sumIf", "SELECT sumIf(amount, d > 1) FROM t", rows([]string{"0"}), true},
		{"real figures", bySum, rows([]string{"2026-11-27", "Amazon S3", "30.43"}, []string{"2026-11-27", "EC2 - Other", "0"}), false},
		{"a count of none", "SELECT count(*) AS failed FROM runs", rows([]string{"0"}), false},
		{"no figures", bySum, rows([]string{"running"}), false},
		{"most cancel out", bySum, residues, true},
		{"one residue among figures", bySum, append(rows([]string{"2026-11-27", "S3", "1.265e-07"}), residues[24], residues[24]), false},
		{"no rows", bySum, nil, false},
	} {
		if got := cancelledNote(c.statement, columns, c.rows, cardDisplay{}); (got != "") != c.want {
			t.Errorf("%s: note %q, want one: %v", c.name, got, c.want)
		}
	}
}
