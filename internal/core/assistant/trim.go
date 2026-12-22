package assistant

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// Every model call sends the whole conversation again, and with no prompt cache each call pays for all of it. Tool results are most of it: a docs page runs to 12,000 characters, an API response or a query's rows to 16,000. The model needs a result whole when it reads it and while it works from it, rarely several calls later.
//
// So within a turn the last two steps' results are sent whole: the results the call carries and the ones before them, the latest in the history. Older results longer than oldResultRunes keep their first keptRunes and a note of how long they were. When a turn ends, every result is cut the same way before the history is stored, so a later turn sends what was said in full and what was read only in part; the model looks again if it needs more. A turn that stops for an approval has not ended, and keeps its latest results whole for when it carries on.
const (
	// wholeResultsInHistory is how many of the history's latest messages of results stay whole during a turn; with the results a call carries, that is two steps.
	wholeResultsInHistory = 1
	oldResultRunes        = 400
	keptRunes             = 300
)

// shortenedNote ends every result cut here, so one is never cut again.
const shortenedNote = "Call the tool again if you need the rest.]"

// trimResults cuts the results in chat's history that are older than its latest keep messages of results.
func trimResults(chat llm.Chat, nonce string, keep int) {
	chat.TrimResults(func(r llm.PastResult) (string, bool) {
		if r.Age < keep {
			return "", false
		}
		return shortenResult(r, nonce)
	})
}

var toolName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// shortenResult is r's first keptRunes and a note of its length, or false when it is short enough already. Data stays inside its data tag, so the part kept is still read as data; the note outside it is the harness's. Marmot's own text before or after the data, such as the note on an approved change, is kept whole outside the tag.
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
		head = r.Content[:i] + llm.WrapData(nonce, truncate(body, keptRunes)) + r.Content[j+len(end):]
	} else {
		head = truncate(r.Content, keptRunes)
	}
	tool := "tool"
	if toolName.MatchString(r.Tool) {
		tool = r.Tool
	}
	return fmt.Sprintf("%s\n[Shortened: this %s result had %d characters and only its start is kept. %s", head, tool, n, shortenedNote), true
}
