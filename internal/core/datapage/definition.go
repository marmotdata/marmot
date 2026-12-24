package datapage

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/safetext"
)

// ErrInvalid is a page or a change that breaks a rule of this file.
var ErrInvalid = errors.New("invalid page")

// ErrUnit refuses a unit that reads like none.
var ErrUnit = errors.New("not a unit")

// The kinds of part a page has. Whether a result is drawn as a figure, a chart or a table is worked out from its rows each time, and what it covers, when it was read and from where are drawn with it, so neither is a part someone could take away.
const (
	KindWords  = "words"
	KindResult = "result"
)

// Bounds on a page.
const (
	maxParts     = 20
	maxQueries   = 8
	maxTitle     = 200
	maxWords     = 20_000
	maxStatement = 100_000
)

// Part is one block of a page, in the order it is read.
type Part struct {
	Kind string `json:"kind"`
	// Text is for words: Markdown, drawn as chat answers are.
	Text string `json:"text,omitempty"`
	// Result is for a result: its place in the take, from 0.
	Result int `json:"result,omitempty"`
	// Unit is for a result: the unit its owner gave the figure or chart, where an empty one means none. Absent while what the source states stands.
	Unit *string `json:"unit,omitempty"`
	// WrittenFor is for words: when the figures they were written for were read. It moves on with a refresh only when the results are the same.
	WrittenFor time.Time `json:"written_for,omitzero"`
	// Stale is for words: the figures in them that the results no longer hold.
	Stale []string `json:"stale,omitempty"`
	// Hidden is for words that are not shown, since figures they give are gone from the results. They come back when their owner changes them, with whatever is still stale named beside them.
	Hidden bool `json:"hidden,omitempty"`
	// Class and Why are for words: what the model had read when it wrote them. Empty for words a person wrote.
	Class sensitivity.Class `json:"class,omitempty"`
	Why   string            `json:"why,omitempty"`
}

// Query is one statement of a page with how its result was shown in the answer. It is only ever taken from an answer's own card, never from a request.
type Query struct {
	Source    string `json:"source"`
	Statement string `json:"statement"`
	Format    string `json:"format,omitempty"`
	Unit      string `json:"unit,omitempty"`
	Chart     *Chart `json:"chart,omitempty"`
	// Basis is what the statement covers, in words.
	Basis string `json:"basis,omitempty"`
	// Extra is set on a draft for a query the chat only folds, which a page is made without when it does not run.
	Extra bool `json:"-"`
	// Named are the columns the answer's own result had, which tell what is missing when an extra query does not run.
	Named []string `json:"-"`
}

// Chart is how the answer drew a result, which a page draws again when the rows still fit it.
type Chart struct {
	Kind   string `json:"kind"`
	X      string `json:"x"`
	Y      string `json:"y"`
	Series string `json:"series,omitempty"`
}

// Draft is a page about to be made.
type Draft struct {
	Title string
	// MadeFrom is the chat message that asked the question.
	MadeFrom int64
	// Asked is the whole question. The figures in it, such as a target, are the person's own.
	Asked string
	Words string
	// WrittenFor is when the answer read its figures, and Holds what the conversation had read.
	WrittenFor time.Time
	Holds      sensitivity.Held
	Queries    []Query
	// Same reports whether results, one for each of Queries, are what the answer read, as far as its cards show it, and whether they show all of it.
	Same func(results []Result) (same, whole bool)
}

func (d *Draft) check() error {
	var err error
	if d.Title, err = cleanTitle(d.Title); err != nil {
		return err
	}
	if d.Words, err = cleanWords(d.Words); err != nil {
		return err
	}
	switch {
	case len(d.Queries) == 0:
		return fmt.Errorf("%w: a page needs at least one result", ErrInvalid)
	case len(d.Queries) > maxQueries:
		return fmt.Errorf("%w: a page holds at most %d results", ErrInvalid, maxQueries)
	}
	for _, q := range d.Queries {
		if strings.TrimSpace(q.Source) == "" || strings.TrimSpace(q.Statement) == "" || len(q.Statement) > maxStatement {
			return fmt.Errorf("%w: a result has no statement that can be run", ErrInvalid)
		}
	}
	return nil
}

// Edit is a person's change to a page. Parts are the page's parts as they shall be, in order, and whatever part it does not name is taken off.
type Edit struct {
	// Version is the one they were looking at.
	Version int        `json:"version"`
	Title   string     `json:"title"`
	Parts   []PartEdit `json:"parts"`
} // @name DataPageEdit

// PartEdit is one part of an edited page: one the page has, or new words.
type PartEdit struct {
	// Part is the part's place on the page they were looking at, from 0. Left out for new words.
	Part *int `json:"part,omitempty"`
	// Text is the words, for new ones or to change those of a part. A result takes none.
	Text *string `json:"text,omitempty"`
	// Unit is a result's unit, such as EUR or kg, and empty for none. Left out to keep what it has.
	Unit *string `json:"unit,omitempty"`
} // @name DataPagePartEdit

// anyUnit is what a unit may look like: a currency code or a short measure, in any alphabet.
var anyUnit = regexp.MustCompile(`^[\p{L}%°µ][\p{L}\p{M}\d%°µ²³/]{0,11}$`)

// cleanUnit is a unit as a person writes it, with the sign of a currency that has only one written as its code.
func cleanUnit(s string) (string, error) {
	s = safetext.Line(s)
	switch s {
	case "":
		return "", nil
	case "€":
		return "EUR", nil
	case "£":
		return "GBP", nil
	case "₹":
		return "INR", nil
	}
	if !anyUnit.MatchString(s) {
		return "", ErrUnit
	}
	return s, nil
}

// apply is the title and parts of a page after an edit. unheld gives the figures in a text that the page's results do not hold, and takenAt is when they were read.
func (e Edit) apply(parts []Part, takenAt time.Time, unheld func(text string) []string) (string, []Part, error) {
	title, err := cleanTitle(e.Title)
	if err != nil {
		return "", nil, err
	}
	switch {
	case len(e.Parts) == 0:
		return "", nil, fmt.Errorf("%w: a page needs at least one part", ErrInvalid)
	case len(e.Parts) > maxParts:
		return "", nil, fmt.Errorf("%w: a page holds at most %d parts", ErrInvalid, maxParts)
	}
	used := map[int]bool{}
	out := make([]Part, 0, len(e.Parts))
	for _, pe := range e.Parts {
		p := Part{Kind: KindWords}
		if pe.Part != nil {
			i := *pe.Part
			if i < 0 || i >= len(parts) || used[i] {
				return "", nil, fmt.Errorf("%w: part %d is not on the page or is named twice", ErrInvalid, i)
			}
			used[i], p = true, parts[i]
		}
		switch {
		case pe.Text == nil && pe.Part == nil:
			return "", nil, fmt.Errorf("%w: new words have no text", ErrInvalid)
		case pe.Text != nil && p.Kind != KindWords:
			return "", nil, fmt.Errorf("%w: a result's text cannot be changed", ErrInvalid)
		case pe.Unit != nil && p.Kind != KindResult:
			return "", nil, fmt.Errorf("%w: only a result has a unit", ErrInvalid)
		case pe.Unit != nil:
			unit, err := cleanUnit(*pe.Unit)
			if err != nil {
				return "", nil, err
			}
			p.Unit = &unit
		case pe.Text != nil:
			text, err := cleanWords(*pe.Text)
			if err != nil {
				return "", nil, err
			}
			if text == "" {
				return "", nil, fmt.Errorf("%w: words cannot be empty", ErrInvalid)
			}
			if text != p.Text {
				p.Text, p.WrittenFor, p.Hidden = text, takenAt, false
				if len(p.Stale) > 0 {
					open := unheld(text)
					p.Stale = slices.DeleteFunc(slices.Clone(open), func(f string) bool { return !among(p.Stale, f) })
				}
			}
		}
		out = append(out, p)
	}
	return title, out, nil
}

// among reports whether f is one of figures, however either is punctuated: 1,042 and 1042 are one figure.
func among(figures []string, f string) bool {
	bare := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsDigit(r) || unicode.IsLetter(r) {
				return r
			}
			return -1
		}, s)
	}
	return slices.ContainsFunc(figures, func(other string) bool { return bare(other) == bare(f) })
}

// refreshed is the parts of a page over new results, read at takenAt where the old ones were read at before. same reports whether they are the old ones again; unheldBefore and unheldNow give the figures in a text that the old and the new results do not hold. found reports whether one that was missing is there now.
func refreshed(parts []Part, before, takenAt time.Time, same, found bool, unheldBefore, unheldNow func(text string) []string) []Part {
	out := slices.Clone(parts)
	for i, p := range out {
		if p.Kind != KindWords {
			continue
		}
		if same {
			// Rows that match the last ones say nothing of words written for others before those
			if len(p.Stale) == 0 && p.WrittenFor.Equal(before) {
				out[i].WrittenFor = takenAt
			}
			continue
		}
		// A figure the old results did not hold either, such as a target the owner typed, is not theirs to disprove
		own := unheldBefore(p.Text)
		out[i].Stale = slices.DeleteFunc(unheldNow(p.Text), func(f string) bool {
			return slices.Contains(own, f) && !among(p.Stale, f)
		})
		// A figure the owner chose to leave in is no reason to hide the words again
		// Nor are words of the owner's own, which nobody else can put right: what is stale is named beside them
		// But one that was only named while a result was missing is wrong once that is there without it
		out[i].Hidden = p.Class != "" && len(out[i].Stale) > 0 && (p.Hidden || found || slices.ContainsFunc(out[i].Stale, func(f string) bool { return !among(p.Stale, f) }))
	}
	return out
}

// onPage is the parts with their results numbered from 0 without gaps, and the old number of each, so a refresh runs only what the page still shows.
func onPage(parts []Part) ([]Part, []int) {
	out := slices.Clone(parts)
	var kept []int
	for i, p := range out {
		if p.Kind != KindResult {
			continue
		}
		at := slices.Index(kept, p.Result)
		if at < 0 {
			at, kept = len(kept), append(kept, p.Result)
		}
		out[i].Result = at
	}
	return out, kept
}

func cleanTitle(s string) (string, error) {
	s = safetext.Line(s)
	switch n := utf8.RuneCountInString(s); {
	case n == 0:
		return "", fmt.Errorf("%w: a page needs a title", ErrInvalid)
	case n > maxTitle:
		return "", fmt.Errorf("%w: a title has at most %d characters", ErrInvalid, maxTitle)
	}
	return s, nil
}

func cleanWords(s string) (string, error) {
	s = strings.TrimSpace(safetext.Clean(s))
	if utf8.RuneCountInString(s) > maxWords {
		return "", fmt.Errorf("%w: words have at most %d characters", ErrInvalid, maxWords)
	}
	return s, nil
}
