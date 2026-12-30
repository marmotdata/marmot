package asset

import (
	"reflect"
	"regexp"
	"strings"
)

// ListCut stands for the rest of a text after a list whose end cannot be told.
const ListCut = " (the rest is left out)"

// listStart is where a type starts to list its values, whether the text it stands in is SQL or a string within it. A method called set is none.
var listStart = regexp.MustCompile("(?i)(?:^|[^\\w.])`?(?:(enum(?:8|16)?)`?\\s*\\(|(set)`?\\s*\\(\\s*\\\\?['\"])")

// valueLists are the ways to write such a list: by how the quotes in a value are written and, last, how those around it are where the type is in a string itself.
var valueLists = func() (out []*regexp.Regexp) {
	for _, value := range []string{`'(?:[^']|'')*'`, `'(?:[^'\\]|''|\\(?s:.))*'`, `"(?:[^"\\]|""|\\(?s:.))*"`, `\\'(?:[^'\\]|\\\\)*\\'`, `''(?:[^'\\]|\\(?s:.))*''`} {
		one := value + `\s*(?:=\s*-?\d+\s*)?`
		out = append(out, regexp.MustCompile(`^\(\s*`+one+`(?:,\s*`+one+`)*,?\s*\)`))
	}
	return out
}()

var (
	// checkStart is where a table's constraint starts. ClickHouse writes one without parentheses, after its name.
	checkStart = regexp.MustCompile("(?i)(?:^|[^\\w.])(?:check(" + sqlGap + ")\\(|constraint\\s+(?:if\\s+not\\s+exists\\s+)?(?:`[^`]*`|\"[^\"]*\"|[^\\s`\"]+)\\s+(?:check|assume)\\b(" + sqlGap + "))")
	// checkGoesOn is what makes the parentheses a constraint starts with only its first part.
	checkGoesOn = regexp.MustCompile(`(?i)^\s*(?:(?:and|or|xor|is|global|(?:not\s+)?(?:in|i?like|between|similar|regexp|rlike|glob))\b|[=<>!+*%|~?&^\[.]|::|-[^-]|/[^*])`)
	// checkLists is a list of values in a constraint, checkSays any text in one and checkOpens either in one that was cut.
	checkLists = regexp.MustCompile(`(?i)\b(?:in|any|some)\s*[(\[]`)
	checkSays  = regexp.MustCompile(`(?i)'|\$\$|(?:[=<>]|like)\s*\\?"`)
	checkOpens = regexp.MustCompile(`(?i)\b(?:in|any|some)\s*[(\[]|[=<>]\s*['"]`)
)

const (
	// checkCut stands for a constraint that names values.
	checkCut = " (left out)"
	// sqlGap is what may stand between two words of SQL.
	sqlGap = `(?:\s|/\*(?s:.*?)\*/|--[^\n]*\n)*`
	// checkSteps is how often a text is read over in search of the ends of its constraints, past any that has them.
	checkSteps = 20
)

// WithoutListedValues is a text such as the SQL of a table with every type that lists its values, as enum('a', 'b') does, by its name alone, and without every CHECK that names values. Any other string in it stays. A list whose end cannot be told, as in a text that was cut, goes with all that follows, which the text then says.
func WithoutListedValues(text string) string { return withoutListedTypes(withoutChecks(text)) }

func withoutChecks(text string) string {
	var b strings.Builder
	steps, opens := checkSteps*len(text), -1
	for {
		at := checkStart.FindStringSubmatchIndex(text)
		if at == nil {
			b.WriteString(text)
			return b.String()
		}
		if opens < 0 {
			// The last one, counted from the end, since the text gets shorter
			opens = 0
			if all := checkOpens.FindAllStringIndex(text, -1); len(all) > 0 {
				opens = len(text) - all[len(all)-1][0]
			}
		}
		// Where the word ends and where what it checks starts
		word, start := max(at[2], at[4]), max(at[3], at[5])
		end := max(checkEnd(text[start:], false, &steps), checkEnd(text[start:], true, &steps))
		switch {
		case end < 0 && len(text)-start >= opens && opens > 0:
			b.WriteString(text[:word])
			return b.String() + ListCut
		case end < 0:
			end = 1
			fallthrough
		case !checkLists.MatchString(text[start:start+end]) && !checkSays.MatchString(text[start:start+end]):
			b.WriteString(text[:start+end])
		default:
			b.WriteString(text[:word] + checkCut)
		}
		text = text[start+end:]
	}
}

// checkEnd is the length of the constraint a text starts with, or -1 when its end cannot be told or no steps are left to look for it. Sources differ on whether a backslash hides the quote after it.
func checkEnd(text string, escapes bool, steps *int) int {
	depth, whole := 0, strings.HasPrefix(text, "(")
	text = text[:min(len(text), max(*steps, 0))]
	i := 0
	defer func() { *steps -= i }()
	past := func(end string) bool {
		n := strings.Index(text[i:], end)
		if n < 0 {
			i = len(text)
			return false
		}
		i += n + len(end) - 1
		return true
	}
	for ; i < len(text); i++ {
		switch c := text[i]; c {
		case '\\':
			if escapes {
				i++
			}
		case '-', '/':
			if comment := text[i:]; strings.HasPrefix(comment, "--") && !past("\n") || strings.HasPrefix(comment, "/*") && !past("*/") {
				return -1
			}
		case '\'', '"', '`':
			for i++; i < len(text) && text[i] != c; i++ {
				if escapes && text[i] == '\\' {
					i++
				}
			}
			if i >= len(text) {
				return -1
			}
		case '(', '[':
			depth++
		case ')', ']':
			if depth == 0 {
				return i
			}
			if depth--; depth == 0 && whole {
				if !checkGoesOn.MatchString(text[i+1:]) {
					return i + 1
				}
				whole = false
			}
		case ',', ';':
			if depth == 0 {
				return i
			}
		}
	}
	if whole || depth > 0 || *steps <= i {
		return -1
	}
	return len(text)
}

func withoutListedTypes(text string) string {
	var b strings.Builder
	for {
		at := listStart.FindStringSubmatchIndex(text)
		if at == nil {
			b.WriteString(text)
			return b.String()
		}
		name := max(at[3], at[5])
		b.WriteString(text[:name])
		text = text[name:]
		if text[0] == '`' {
			b.WriteByte('`')
		}
		text = text[strings.IndexByte(text, '('):]
		end := 0
		// Sources differ on whether a backslash hides the quote after it, so the longest list goes
		for _, l := range valueLists {
			end = max(end, len(l.FindString(text)))
		}
		if end == 0 {
			return b.String() + ListCut
		}
		text = text[end:]
	}
}

// WithoutListedValuesIn is WithoutListedValues for every text in a value as JSON has it. What it is given stays as it was.
func WithoutListedValuesIn(v any) any {
	switch v := v.(type) {
	case string:
		return WithoutListedValues(v)
	case []string:
		out := make([]string, len(v))
		for i, s := range v {
			out[i] = WithoutListedValues(s)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, inner := range v {
			out[i] = WithoutListedValuesIn(inner)
		}
		return out
	case map[string]any:
		if v == nil {
			return v
		}
		out := make(map[string]any, len(v))
		for key, inner := range v {
			out[key] = WithoutListedValuesIn(inner)
		}
		return out
	}
	return v
}

// ListsValuesIn reports whether WithoutListedValuesIn would change the value.
func ListsValuesIn(v any) bool { return !reflect.DeepEqual(WithoutListedValuesIn(v), v) }
