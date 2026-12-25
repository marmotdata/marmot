package assistant

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// Every model call sends the whole conversation again. Tool results are most of it: a docs page runs to 12,000 characters, an API response or a query's rows to 16,000.
//
// So results stay whole for as long as they fit what the model's window leaves and maxWholeTokens (fitResults), in the turn that read them and in later ones. When they no longer do, the oldest are cut first, to their outline: the names of the tables they found and of their columns, which a model writes its next statement from, or their first keptRunes when they name none. They were once all cut when a turn ended, and Haiku then took back what it had said from them, such as who owns a table, because it no longer saw it: in 35 of 60 replies, with a note that it had read them whole in 32, and with the results left whole in none.
const (
	// wholeResultsInHistory is how many of the history's latest messages of results are cut last during a turn, since the model is working from them.
	wholeResultsInHistory = 1
	// maxWholeTokens bounds the results sent whole with each call, however large the window, since each call pays for all of them.
	maxWholeTokens = 16_000
	oldResultRunes = 400
	keptRunes      = 300
	// outlineRunes bounds the outline kept of a result that names tables or columns.
	outlineRunes = 1500
)

// pastResults is what a conversation on a model holds of its lookups.
type pastResults interface {
	History() (json.RawMessage, error)
	TrimResults(trim func(llm.PastResult) (string, bool))
}

// fitResults cuts the results in chat's history that do not fit: need is how many tokens the next call takes beside the history and the reply, and window the model's context.
func fitResults(chat pastResults, nonce string, need, window int) {
	history, err := chat.History()
	if err != nil {
		trimResults(chat, nonce, wholeResultsInHistory)
		return
	}
	type past struct {
		id        string
		age, size int
	}
	var results []past
	whole := 0
	chat.TrimResults(func(r llm.PastResult) (string, bool) {
		n := textTokens(r.Content)
		results = append(results, past{r.CallID, r.Age, n})
		whole += n
		return "", false
	})
	over := max(need+textTokens(string(history))-window, whole-maxWholeTokens)
	if over <= 0 {
		return
	}
	slices.SortStableFunc(results, func(a, b past) int { return b.age - a.age })
	for _, p := range results {
		if over <= 0 {
			return
		}
		chat.TrimResults(func(r llm.PastResult) (string, bool) {
			if r.CallID != p.id {
				return "", false
			}
			short, ok := shortenResult(r, nonce)
			if ok {
				over -= p.size - textTokens(short)
			}
			return short, ok
		})
	}
}

// shortenedStart starts the note under a result that was cut.
const shortenedStart = "[Shortened: this "

// textTokens is about how many tokens a text takes, as llm.EstimateTokens counts them.
func textTokens(s string) int { return llm.EstimateTokens(s, nil) }

// shortenedNote ends every result cut here, so one is never cut again.
const shortenedNote = "Call the tool again if you need the rest.]"

// trimResults cuts the results in chat's history that are older than its latest keep messages of results.
func trimResults(chat pastResults, nonce string, keep int) {
	chat.TrimResults(func(r llm.PastResult) (string, bool) {
		if r.Age < keep {
			return "", false
		}
		return shortenResult(r, nonce)
	})
}

var toolName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

var (
	// outlineLine are the lines of a lookup's result that name something: a card's heading and MRN and who owns it, a search result and its id.
	outlineLine = regexp.MustCompile(`^(?:# .*|mrn: .*|Owners: .*|- \S.*? \([a-z]+, [^)]*\)|  id: .*|- \*\*.*)`)
	columnLine  = regexp.MustCompile(`^- [^:]+: [^,]*`)
)

// outline is what a result names, one to a line: the tables and other things it found, and a table's columns with their types. Empty when it names none.
func outline(text string) string {
	var out []string
	columns := false
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, "\n")
		switch {
		case strings.HasPrefix(line, "## Schema"), strings.HasPrefix(line, "Columns ("):
			columns = true
			out = append(out, line)
		case columns && columnLine.MatchString(line):
			out = append(out, columnLine.FindString(line))
		default:
			columns = false
			if name := outlineLine.FindString(line); name != "" {
				out = append(out, name)
			}
		}
	}
	return strings.Join(out, "\n")
}

// kept is what stays of a result that is cut.
func kept(tool, text string) string {
	if tool == "fetch" || tool == "search" || tool == "list_queryable_sources" {
		if names := outline(text); names != "" {
			return truncate(names, outlineRunes)
		}
	}
	return truncate(text, keptRunes)
}

// shortenResult is what is kept of r and a note of its length, or false when it is short enough already. Data stays inside its data tag, so the part kept is still read as data; the note outside it is the harness's. Marmot's own text before or after the data, such as the note on an approved change, is kept whole outside the tag, but for what it says of a query, which points at notes that are cut.
func shortenResult(r llm.PastResult, nonce string) (string, bool) {
	n := utf8.RuneCountInString(r.Content)
	if n <= oldResultRunes || strings.HasSuffix(r.Content, shortenedNote) {
		return "", false
	}
	open, end := "<"+llm.DataTag(nonce)+">\n", "\n</"+llm.DataTag(nonce)+">"
	var head string
	i, j := strings.Index(r.Content, open), strings.LastIndex(r.Content, end)
	if i >= 0 && j >= i+len(open) {
		body := r.Content[i+len(open) : j]
		head = r.Content[:i] + llm.WrapData(nonce, kept(r.Tool, body))
		if r.Tool != "query_data" {
			head += r.Content[j+len(end):]
		}
	} else {
		head = kept(r.Tool, r.Content)
	}
	what := "its start"
	if r.Tool == "fetch" || r.Tool == "search" {
		what = "what it names"
	}
	tool := "tool"
	if toolName.MatchString(r.Tool) {
		tool = r.Tool
	}
	return fmt.Sprintf("%s\n"+shortenedStart+"%s result had %d characters and only %s is kept. %s", head, tool, n, what, shortenedNote), true
}
