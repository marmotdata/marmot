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

// WithoutListedValues is a text such as the SQL of a table with every type that lists its values, as enum('a', 'b') does, by its name alone. Any other string in it stays. A list whose end cannot be told, as in a text that was cut, goes with all that follows, which the text then says.
func WithoutListedValues(text string) string {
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
