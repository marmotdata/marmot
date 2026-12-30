package sqlwitness

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// storedView is a view as a real database gave it back, with what it truly says, written down before the reader was run.
type storedView struct {
	ID, Why, SQL, DB, Dialect, Text string
	// Truth has "= line" for what should be said and "? line" for what may be said. A question mark behind converted or more leaves that word open.
	Truth []string
}

var fewValues = strings.Fields("kind colour state status cause fare tier role reason")

func storedViews(t testing.TB) ([]storedView, map[string]*Catalogue) {
	raw, err := os.ReadFile("testdata/views/stored.json")
	require.NoError(t, err)
	var file struct {
		Cases []storedView
		Cats  map[string][]struct {
			S, T string
			C    [][2]string
		}
	}
	require.NoError(t, json.Unmarshal(raw, &file))
	catalogues := map[string]*Catalogue{}
	for dialect, tables := range file.Cats {
		var out []Table
		for _, x := range tables {
			path := []string{"rail", x.S, x.T}
			if x.S == "" {
				path = []string{"rail", x.T}
			}
			k := Table{ID: strings.Join(path, "."), Path: path}
			for _, c := range x.C {
				k.Columns = append(k.Columns, Column{Name: c[0], Type: c[1], Values: slices.Contains(fewValues, c[0])})
			}
			out = append(out, k)
		}
		catalogues[dialect] = NewCatalogue(out)
	}
	return file.Cases, catalogues
}

type verdict struct {
	right, wrong, missed []string
	// bold are joins said without the converted or more they need, and shy those with one they do not need.
	bold, shy []string
}

func bare(line string) string {
	for _, w := range []string{" more?", " more", " converted?", " converted"} {
		line = strings.TrimSuffix(line, w)
	}
	return line
}

// judge compares what is said with the truth. A join of only some of the columns is no false line where it says that there is more, but the whole is missed.
func judge(got, truth []string) (v verdict) {
	seen := map[int]bool{}
	for _, g := range got {
		i := slices.IndexFunc(truth, func(w string) bool { return bare(w[2:]) == bare(g) })
		if i < 0 {
			if !strings.HasSuffix(g, " more") || !slices.ContainsFunc(truth, func(w string) bool { return partOf(bare(g), bare(w[2:])) }) {
				v.wrong = append(v.wrong, g)
			}
			continue
		}
		seen[i] = true
		short, long := false, false
		for _, w := range []string{" converted", " more"} {
			if strings.Contains(truth[i], w+"?") {
				continue
			}
			short = short || strings.Contains(truth[i], w) && !strings.Contains(g, w)
			long = long || !strings.Contains(truth[i], w) && strings.Contains(g, w)
		}
		switch {
		case short:
			v.bold = append(v.bold, g+", but it is "+truth[i][2:])
		case long:
			v.shy = append(v.shy, g+", but it is "+truth[i][2:])
		default:
			v.right = append(v.right, g)
		}
	}
	for i, w := range truth {
		if !seen[i] && w[0] == '=' {
			v.missed = append(v.missed, w[2:])
		}
	}
	return v
}

var joinLine = regexp.MustCompile(`^join (\S+)\((.*)\) = (\S+)\((.*)\)$`)

func partOf(some, all string) bool {
	s, a := joinLine.FindStringSubmatch(some), joinLine.FindStringSubmatch(all)
	if s == nil || a == nil || s[1] != a[1] || s[3] != a[3] {
		return false
	}
	pairs := func(m []string) (out []string) {
		right := strings.Split(m[4], ", ")
		for i, l := range strings.Split(m[2], ", ") {
			out = append(out, l+"="+right[i])
		}
		return out
	}
	whole := pairs(a)
	return !slices.ContainsFunc(pairs(s), func(p string) bool { return !slices.Contains(whole, p) })
}

// TestTesterStoredViews fails for each line that is not true of a view. What is missed is only logged.
func TestTesterStoredViews(t *testing.T) {
	cases, catalogues := storedViews(t)
	type score struct{ views, skipped, wanted, right, wrong, bold, shy, missed int }
	scores := map[string]*score{}
	for _, c := range cases {
		s := scores[c.DB]
		if s == nil {
			s = &score{}
			scores[c.DB] = s
		}
		r := catalogues[c.Dialect].Read(c.Text, Dialect(c.Dialect), Place{})
		v := judge(slices.DeleteFunc(told2lines(r), func(l string) bool { return l == "skipped" }), c.Truth)
		s.views++
		s.skipped += r.Skipped
		s.right += len(v.right)
		s.wrong += len(v.wrong)
		s.bold += len(v.bold)
		s.shy += len(v.shy)
		s.missed += len(v.missed)
		for _, w := range c.Truth {
			if w[0] == '=' {
				s.wanted++
			}
		}
		for _, w := range slices.Concat(v.wrong, v.bold) {
			t.Errorf("FALSE %s %s, %s: %s\n%s", c.DB, c.ID, c.Why, w, c.Text)
		}
		if len(v.shy)+len(v.missed) > 0 {
			t.Logf("NOTE %s %s, %s: skipped %d, too careful %q, missed %q", c.DB, c.ID, c.Why, r.Skipped, v.shy, v.missed)
		}
	}
	for db, s := range scores {
		t.Logf("SCORE %s %+v", db, *s)
	}
}
