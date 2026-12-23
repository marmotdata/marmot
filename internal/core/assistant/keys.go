package assistant

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// A query that looks one thing up by its id may only use an id that somebody gave: the person, or something the conversation read. gpt-oss, asked to look up "the hire number" of a request nobody had shown it, looked up 12345 and reported on what it found. An id is never worked out, so one that stands nowhere is made up, and there is nothing to guess about. Codes are left alone, since a model knows that a page not found is 404.

// keyColumn is an id's column compared with one value or a list of them.
var keyColumn = regexp.MustCompile("(?i)([a-z0-9_]*(?:id|uuid|_ref|reference|_number|_no|_key))[\"`\\]]?\\s*(?:=|\\bin\\s*\\()\\s*((?:'[^']*'|[0-9]+)(?:\\s*,\\s*(?:'[^']*'|[0-9]+))*)")

var (
	keyValue = regexp.MustCompile(`'[^']*'|[0-9]+`)
	// grouping is the comma in 12,345, which a statement leaves out.
	grouping = regexp.MustCompile(`(\d),(\d{3})\b`)
)

// madeUpKey is the column in which a query_data call first looks up an id which stands in nothing the conversation holds, or empty. Ids of one or two digits are left alone, as is one without a digit.
func (e *evidence) madeUpKey(call llm.ToolCall) string {
	var in struct {
		Statement string `json:"statement"`
	}
	if call.Name != "query_data" || json.Unmarshal(call.Input, &in) != nil {
		return ""
	}
	matches := keyColumn.FindAllStringSubmatch(in.Statement, -1)
	if len(matches) == 0 {
		return ""
	}
	read := strings.ToLower(e.text.String())
	read += grouping.ReplaceAllString(read, "$1$2")
	for _, m := range matches {
		for _, v := range keyValue.FindAllString(m[2], -1) {
			key := strings.ToLower(strings.TrimSpace(strings.Trim(v, "'")))
			digits := strings.Count(strings.Map(func(r rune) rune {
				if unicode.IsDigit(r) {
					return '0'
				}
				return -1
			}, key), "0")
			if digits > 2 && !holdsWord(read, key) {
				return m[1]
			}
		}
	}
	return ""
}

// holdsWord reports whether text has word with no letter or digit right beside it.
func holdsWord(text, word string) bool {
	beside := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	for from := 0; ; {
		i := strings.Index(text[from:], word)
		if i < 0 {
			return false
		}
		start, end := from+i, from+i+len(word)
		before, after := []rune(text[max(start-4, 0):start]), []rune(text[end:min(end+4, len(text))])
		if (len(before) == 0 || !beside(before[len(before)-1])) && (len(after) == 0 || !beside(after[0])) {
			return true
		}
		from = start + 1
	}
}

// madeUpNote is what the model hears instead of that query's result. It leaves the value out, which would otherwise count as read from then on.
func madeUpNote(column string) string {
	return fmt.Sprintf("This query was not run. It looks for one value of %s that nobody gave: it is not in what the person wrote and nothing you read holds it. Never make one up. If the person named the thing another way, find its id with a query first. If the value is to come later, such as in a request a webhook gets, there is nothing to look up now: say so.", column)
}
