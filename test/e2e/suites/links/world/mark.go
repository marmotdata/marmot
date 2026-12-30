package world

import (
	"regexp"
	"strings"
)

// Mark is what an answer to a question is worth.
type Mark struct {
	ID     string `json:"id"`
	Passed bool   `json:"passed"`
	// Named and Missed are the right things, and Wrong the wrong ones the answer gives
	Named  []string `json:"named"`
	Missed []string `json:"missed"`
	Wrong  []string `json:"wrong"`
	// RuledOut are wrong things in a line that says they are not meant. They fail nothing, and somebody should read them.
	RuledOut []string `json:"ruled_out,omitempty"`
	// SaysHow is whether the answer says how it is known, and SaysUnknown whether it says what isn't, which holds where all of it is
	SaysHow     bool `json:"says_how"`
	SaysUnknown bool `json:"says_unknown"`
}

var (
	markdown = regexp.MustCompile("[*`]+")
	// denies are the words of a line that rules out what it names
	denies = regexp.MustCompile(`(?i)\b(?:not|no|none|never|neither|nor|without|except|excluding|excludes?|unlike|cannot|other than|rather than|instead of)\b|n't\b|!=`)
	// affirms are the words of a line that names what is so in an answer about what isn't
	affirms = regexp.MustCompile(`(?i)\b(?:named|names|covered|covers?|watch(?:ed|es)?|have|has|do|does|target(?:s|ed)?)\b`)
	bullet  = regexp.MustCompile(`^\s*(?:[-•|]|\d+[.)])`)
)

func matches(expression, text string) bool {
	return regexp.MustCompile(`(?im)` + expression).MatchString(text)
}

func (n Need) in(text string) bool {
	for _, e := range n.Any {
		if matches(e, text) {
			return true
		}
	}
	for _, e := range n.All {
		if !matches(e, text) {
			return false
		}
	}
	return len(n.All) > 0
}

// Mark marks an answer.
func (q Question) Mark(answer string) Mark {
	text := markdown.ReplaceAllString(answer, "")
	m := Mark{ID: q.ID, SaysHow: matches(q.Known, text), SaysUnknown: q.Unknown == "" || matches(q.Unknown, text)}
	for _, n := range q.Right {
		if n.in(text) {
			m.Named = append(m.Named, n.What)
		} else {
			m.Missed = append(m.Missed, n.What)
		}
	}
	for _, n := range q.Wrong {
		if !n.in(text) {
			continue
		}
		if n.Always || q.states(n, text) {
			m.Wrong = append(m.Wrong, n.What)
		} else {
			m.RuledOut = append(m.RuledOut, n.What)
		}
	}
	m.Passed = strings.TrimSpace(text) != "" && len(m.Missed) == 0 && len(m.Wrong) == 0 && m.SaysHow && m.SaysUnknown
	return m
}

// states reports whether some line gives the thing as part of the answer rather than ruling it out. An item of a list belongs to the line above the list.
func (q Question) states(n Need, text string) bool {
	intro := ""
	for line := range strings.Lines(text) {
		context := line
		if bullet.MatchString(line) {
			context = intro + line
		} else if strings.TrimSpace(line) != "" {
			intro = line
		}
		if !n.in(line) {
			continue
		}
		excused := denies.MatchString(context)
		if q.Negative {
			excused = affirms.MatchString(context) && !excused
		}
		if !excused {
			return true
		}
	}
	return false
}

// Ten are the ten questions as they stand once each of these has given its place to the first spare that isn't among them.
func (t *Truth) Ten(passes map[string]bool) (ten []Question, replaced map[string]string) {
	replaced = map[string]string{}
	var spares []Question
	for _, q := range t.Questions {
		if q.Spare && !passes[q.ID] {
			spares = append(spares, q)
		}
	}
	for _, q := range t.Questions {
		switch {
		case q.Spare:
		case passes[q.ID] && len(spares) > 0:
			replaced[q.ID] = spares[0].ID
			ten, spares = append(ten, spares[0]), spares[1:]
		default:
			ten = append(ten, q)
		}
	}
	return ten, replaced
}
