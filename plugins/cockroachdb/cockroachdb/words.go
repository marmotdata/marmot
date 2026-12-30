package cockroachdb

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// This file is the same in every plugin that checks statements. What a check looks for is compared word by word with what sqlSyntax.read gives, never with a pattern on the text, because engines differ in what ends a word. Where it cannot tell for certain how the engine reads a statement it says so, and the statement is refused.

// sqlSyntax is how an engine writes comments, strings and names.
type sqlSyntax struct {
	// lineComments begin a comment that ends with its line. dashNeedsBlank is set where -- does so only before a blank.
	lineComments   []string
	dashNeedsBlank bool
	// returnEnds is set where a carriage return alone ends a line. Elsewhere a comment that has one is not certain.
	returnEnds bool
	// lineGoesOn is set where a backslash at the end of a line takes its comment on to the next.
	lineGoesOn bool
	// nests says that a comment can hold another, and flat that the first end closes it. With neither, one that holds the start of another is not certain when a second end follows.
	nests, flat bool
	// names and texts are the characters that quote a name and a string.
	names, texts string
	// escapes are the quotes in which a backslash escapes, and unsure those in which it may.
	escapes, unsure string
	// escapesAfter are the prefixes, such as e, that make a backslash escape in a string, and rawAfter those that make it a plain character.
	escapesAfter, rawAfter []string
	// triple is set where three quotes begin a string that three end.
	triple bool
	// tags is set where $tag$ quotes a string, and dollars where only $$ does.
	tags, dollars bool
	// brackets is set where q'[ ]' quotes a string.
	brackets bool
	// curly is set where typographic quotes do what plain ones do.
	curly bool
	// refused are texts outside quotes that no statement may have.
	refused []string
}

type sqlKind int

const (
	kindWord sqlKind = iota
	// kindName is a name in quotes.
	kindName
	kindText
	kindNumber
	// kindSign is any other character.
	kindSign
)

type sqlWord struct {
	kind sqlKind
	// text is in small letters, and without its quotes. A letter that is an ASCII one in its other case is written as that one, because an engine that ignores case may take it for it.
	text string
	// exact is false when the engine may read another name here.
	exact bool
	// glued is set for a word right after a number or a backslash, which may have taken its first letters.
	glued bool
	// from and to are where it stands in the statement.
	from, to int
}

type sqlWords []sqlWord

var (
	// errOpen is a string, a name or a comment without an end, with which no engine runs a statement.
	errOpen = errors.New("a string, a quoted name or a comment in it is not closed")
	// errUnsure is anything that engines or their settings read in more than one way.
	errUnsure = errors.New("it is written in a way that can be read as more than one statement")
	// errComment is errUnsure for a comment.
	errComment = fmt.Errorf("a comment in it holds a sign that can end it elsewhere, take that out: %w", errUnsure)
	// errTwoStrings is errUnsure for a string right after one with escapes.
	errTwoStrings = fmt.Errorf("a string follows an E'...' string, write them as one string or join them with ||: %w", errUnsure)
)

// blankRune reports whether a character can be a blank to some engine. One that no engine knows is a blank here too, as the statement then fails there.
func blankRune(r rune) bool {
	if r < utf8.RuneSelf {
		return r <= ' ' || r == 0x7f
	}
	return !unicode.IsLetter(r) && !unicode.IsMark(r) && !unicode.IsNumber(r)
}

func wordRune(r rune) bool {
	return r == '_' || r == '$' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= utf8.RuneSelf && !blankRune(r)
}

// joinedLetters are single characters that are more than one letter in capitals.
var joinedLetters = strings.NewReplacer("ß", "ss", "ﬀ", "ff", "ﬁ", "fi", "ﬂ", "fl", "ﬃ", "ffi", "ﬄ", "ffl", "ﬅ", "st", "ﬆ", "st")

// smallLetters is a name as sqlWord keeps it, and whether only its case was changed.
func smallLetters(s string) (text string, exact bool) {
	exact = true
	text = strings.Map(func(r rune) rune {
		if r < utf8.RuneSelf {
			return unicode.ToLower(r)
		}
		for _, other := range []rune{unicode.ToUpper(r), unicode.ToLower(r)} {
			if other < utf8.RuneSelf {
				exact = false
				return unicode.ToLower(other)
			}
		}
		return unicode.ToLower(r)
	}, s)
	if joined := joinedLetters.Replace(text); joined != text {
		return joined, false
	}
	return text, exact
}

// read splits a statement into words, without its comments and blanks. Its error is errOpen or errUnsure.
func (x sqlSyntax) read(statement string) (sqlWords, error) {
	var words sqlWords
	odd, escaped := false, false
	add := func(w sqlWord) {
		w.exact = w.exact && !odd
		if n := len(words); n > 0 && words[n-1].to == w.from {
			before := words[n-1]
			w.glued = w.kind == kindWord && (before.kind == kindNumber || before.sign(`\`))
		}
		words = append(words, w)
		odd = false
	}
	for i := 0; i < len(statement); {
		rest := statement[i:]
		r, size := utf8.DecodeRuneInString(rest)
		if r == utf8.RuneError && size < 2 {
			return nil, errUnsure
		}
		if slices.ContainsFunc(x.refused, func(s string) bool { return strings.HasPrefix(rest, s) }) {
			return nil, errUnsure
		}
		if end, isComment, err := x.comment(rest); isComment {
			if err != nil {
				return nil, err
			}
			i += end
			continue
		}
		if w, end, isQuote, err := x.quoted(rest, words.before(i)); isQuote {
			// Where a blank beyond ASCII is a letter, a dollar sign or a prefix right after it is part of a name. A prefix after a number may be part of that, and one after # is part of a name in Oracle
			if last := words.at(len(words) - 1); odd && r == '$' || last.to == i && (!last.exact || last.glued) && x.prefix(words.before(i)) || x.prefixInside(words.before(i)) || x.brackets && last.to == i && x.prefix(last.text) && words.at(len(words)-2).sign("#") && words.at(len(words)-2).to == last.from {
				return nil, errUnsure
			}
			if err != nil {
				return nil, err
			}
			// A string on the next line goes on with the one before, escapes and all
			if escaped && w.kind == kindText {
				return nil, errTwoStrings
			}
			escaped = w.kind == kindText && slices.Contains(x.escapesAfter, words.before(i))
			w.from, w.to = i, i+end
			add(w)
			i += end
			continue
		}
		switch {
		case blankRune(r):
			if size > 1 || !strings.ContainsRune(" \t\r\n\f\v", r) {
				odd = true
				if n := len(words); n > 0 {
					words[n-1].exact = false
				}
			}
			i += size
			continue
		case r >= '0' && r <= '9':
			end, ok := numberEnd(rest)
			if !ok {
				return nil, errUnsure
			}
			add(sqlWord{kind: kindNumber, text: rest[:end], exact: true, from: i, to: i + end})
			i += end
		case r != '$' && wordRune(r):
			end := strings.IndexFunc(rest, func(r rune) bool { return !wordRune(r) })
			if end < 0 {
				end = len(rest)
			}
			// After a number or a letter beyond ASCII some engines begin a string at the dollar sign
			beyond := strings.IndexFunc(rest[:end], func(r rune) bool { return r >= utf8.RuneSelf })
			last := words.at(len(words) - 1)
			if last.kind == kindNumber && last.to == i && strings.Contains(rest[:end], "$") || beyond >= 0 && (x.tags || x.dollars) && strings.Contains(rest[beyond:end], "$") {
				return nil, errUnsure
			}
			text, exact := smallLetters(rest[:end])
			add(sqlWord{kind: kindWord, text: text, exact: exact, from: i, to: i + end})
			i += end
		default:
			add(sqlWord{kind: kindSign, text: rest[:size], exact: true, from: i, to: i + size})
			i += size
		}
		escaped = false
	}
	return words, nil
}

// before is the word that ends where a quote at i begins, with the sign between them in U&.
func (words sqlWords) before(i int) string {
	last, sign := words.at(len(words)-1), ""
	if last.sign("&") && last.to == i {
		i, last, sign = last.from, words.at(len(words)-2), "&"
	}
	if last.kind != kindWord || last.to != i {
		return ""
	}
	return last.text + sign
}

// prefix reports whether a word changes how the string right after it is read.
func (x sqlSyntax) prefix(word string) bool {
	return word == "u&" || slices.Contains(x.escapesAfter, word) || slices.Contains(x.rawAfter, word) || x.brackets && (word == "q" || word == "nq")
}

// prefixInside reports whether a word ends with a prefix after a character that not every engine has in a word.
func (x sqlSyntax) prefixInside(word string) bool {
	at := strings.LastIndexFunc(word, func(r rune) bool { return r == '$' || r >= utf8.RuneSelf })
	if at < 0 {
		return false
	}
	_, size := utf8.DecodeRuneInString(word[at:])
	return x.prefix(word[at+size:])
}

// hintQuoted is a name or a text that ends at the same quote for every engine.
var hintQuoted = regexp.MustCompile("'[^'\"`\\\\*]*'|\"[^'\"`\\\\*]*\"|`[^'\"`\\\\*]*`")

// comment gives the end of the comment that rest begins with.
func (x sqlSyntax) comment(rest string) (end int, isComment bool, err error) {
	if strings.HasPrefix(rest, "/*") {
		end, err = x.blockEnd(rest)
		if err != nil {
			return 0, true, err
		}
		// Some engines read a hint as code. In every reading it ends here when all its quotes are closed and it holds no comment
		if hint := hintQuoted.ReplaceAllString(rest[2:end-2], " "); strings.HasPrefix(hint, "+") && (strings.ContainsAny(hint, "'\"`\\") || strings.Contains(hint+"*", "/*") || slices.ContainsFunc(x.lineComments, func(s string) bool { return strings.Contains(hint, s) })) {
			return 0, true, errComment
		}
		return end, true, nil
	}
	if !slices.ContainsFunc(x.lineComments, func(s string) bool { return strings.HasPrefix(rest, s) }) {
		return 0, false, nil
	}
	if x.dashNeedsBlank && strings.HasPrefix(rest, "--") && len(rest) > 2 && rest[2] > ' ' && rest[2] != 0x7f {
		return 0, false, nil
	}
	ends := "\n"
	if x.returnEnds {
		ends = "\r\n"
	}
	end = strings.IndexAny(rest, ends)
	if end < 0 {
		end = len(rest)
	}
	text := rest[:end]
	if end < len(rest) {
		text = strings.TrimSuffix(text, "\r")
	}
	// Other characters end a line for some engines
	if strings.ContainsAny(text, "\r\v\f\x00\u0085\u2028\u2029") || x.lineGoesOn && strings.HasSuffix(text, `\`) {
		return 0, true, errComment
	}
	return end, true, nil
}

// blockEnd is where the comment that s begins with ends.
func (x sqlSyntax) blockEnd(s string) (int, error) {
	if !x.nests {
		end := strings.Index(s[2:], "*/")
		switch {
		case end < 0:
			return 0, errOpen
		// The star of an end such as /*/ can open another, and then there is another end
		case !x.flat && (strings.Contains(s[2:3+end], "/*") || s[2:2+end] == "*") && strings.Contains(s[end+4:], "*/"):
			return 0, errComment
		}
		return end + 4, nil
	}
	depth := 0
	for i := 0; i+1 < len(s); i++ {
		switch s[i : i+2] {
		case "/*":
			depth++
			i++
		case "*/":
			i++
			if depth--; depth == 0 {
				return i + 1, nil
			}
		}
	}
	return 0, errOpen
}

// quoted reads the string or the name in quotes that rest begins with. before is the word right in front of it.
func (x sqlSyntax) quoted(rest, before string) (w sqlWord, end int, isQuote bool, err error) {
	text := func(from int, closing string) (sqlWord, int, bool, error) {
		at := strings.Index(rest[from:], closing)
		if at < 0 {
			return w, 0, true, errOpen
		}
		return sqlWord{kind: kindText, exact: true}, from + at + len(closing), true, nil
	}
	switch {
	case x.dollars && strings.HasPrefix(rest, "$$"):
		return text(2, "$$")
	case x.tags && rest[0] == '$':
		length := strings.IndexFunc(rest[1:], func(r rune) bool { return r == '$' || r < utf8.RuneSelf && !wordRune(r) })
		if length < 0 || rest[1+length] != '$' {
			return w, 0, false, nil
		}
		tag := rest[:length+2]
		if tag[1] >= '0' && tag[1] <= '9' || strings.ContainsFunc(tag, func(r rune) bool { return r >= utf8.RuneSelf }) {
			return w, 0, true, errUnsure
		}
		return text(len(tag), tag)
	case x.curly && strings.HasPrefix(rest, "‘"):
		return text(len("‘"), "’")
	case x.curly && strings.HasPrefix(rest, "“"):
		_, end, _, err := text(len("“"), "”")
		if err != nil || strings.Contains(rest[:end], `\`) {
			return w, 0, true, errUnsure
		}
		w.kind = kindName
		w.text, w.exact = smallLetters(rest[len("“") : end-len("”")])
		return w, end, true, nil
	}
	quote := rest[:1]
	isName := strings.Contains(x.names, quote)
	if !isName && !strings.Contains(x.texts, quote) {
		return w, 0, false, nil
	}
	if x.brackets && quote == "'" && slices.Contains([]string{"q", "nq"}, before) {
		opens, size := utf8.DecodeRuneInString(rest[1:])
		if len(rest) < 3 || blankRune(opens) {
			return w, 0, true, errUnsure
		}
		closes := string(opens)
		if at := strings.IndexRune("[{(<", opens); at >= 0 {
			closes = "]})>"[at : at+1]
		}
		return text(1+size, closes+"'")
	}
	// A name in code points can spell any other
	if isName && before == "u&" {
		return w, 0, true, errUnsure
	}
	raw := slices.Contains(x.rawAfter, before)
	escapes := !raw && (strings.Contains(x.escapes, quote) || quote == "'" && slices.Contains(x.escapesAfter, before))
	unsure := raw || strings.Contains(x.unsure, quote)
	from, closing := 1, quote
	if quote == "[" {
		closing = "]"
	}
	if three := strings.Repeat(quote, 3); x.triple && !isName && strings.HasPrefix(rest, three) {
		from, closing = 3, three
	}
	var inside strings.Builder
	escaped := false
	for i := from; i < len(rest); i++ {
		switch {
		case rest[i] == '\\' && (unsure && i+1 < len(rest) && rest[i+1] == closing[0] || escapes && isName):
			return w, 0, true, errUnsure
		case rest[i] == '\\' && escapes:
			escaped = true
			i++
		case !strings.HasPrefix(rest[i:], closing):
			inside.WriteByte(rest[i])
		case from == 1 && strings.HasPrefix(rest[i+1:], closing):
			inside.WriteByte(rest[i])
			i++
		default:
			w.kind, w.exact = kindText, true
			if isName {
				w.kind = kindName
			}
			// Double quotes hold a name for a server that is set to it
			if isName || quote == `"` {
				w.text, w.exact = smallLetters(inside.String())
				w.exact = w.exact && !escaped
			}
			return w, i + len(closing), true, nil
		}
	}
	return w, 0, true, errOpen
}

// numberEnd is where the number that s begins with ends. It is false where engines differ in how much of what follows is part of it.
func numberEnd(s string) (int, bool) {
	at := func(i int, any string) bool { return i < len(s) && strings.IndexByte(any, s[i]) >= 0 }
	digits := func(i int, any string) int {
		for at(i, any) || at(i, "_") && at(i+1, any) {
			i++
		}
		return i
	}
	const decimal, hexadecimal = "0123456789", "0123456789abcdefABCDEF"
	end, hex := digits(0, decimal), false
	if s[0] == '0' && at(1, "xX") && at(2, hexadecimal) {
		end, hex = digits(2, hexadecimal), true
	} else {
		if at(end, ".") {
			end = digits(end+1, decimal)
		}
		if at(end, "eE") {
			sign := end + 1
			if at(sign, "+-") {
				sign++
			}
			if at(sign, decimal) {
				end = digits(sign, decimal)
			}
		}
	}
	// A word right after hexadecimal digits may have lost its first letters to them
	if hex && end < len(s) && (s[end] >= 'a' && s[end] <= 'z' || s[end] >= 'A' && s[end] <= 'Z') {
		return 0, false
	}
	if at(end, "$") || at(end, "eEpP") && at(end+1, "+-") || hex && strings.IndexByte("eE", s[end-1]) >= 0 && at(end, "+-") {
		return 0, false
	}
	return end, true
}

// can reports whether w can be one of the names, which are in small letters, or end with one that a number stands before.
func (w sqlWord) can(names func(name string) bool) bool {
	// A name this long is none, and all its ends would take long to look up
	if w.glued && len(w.text) > 200 {
		return true
	}
	for i := range w.text {
		if names(w.text[i:]) {
			return true
		}
		if !w.glued {
			break
		}
	}
	return false
}

// is reports whether w can be one of the words. A name in quotes is none of them.
func (w sqlWord) is(any ...string) bool {
	return w.kind == kindWord && w.can(func(name string) bool { return slices.Contains(any, name) })
}

func (w sqlWord) sign(s string) bool { return w.kind == kindSign && w.text == s }

// at is the word at i, or a sign that is none.
func (words sqlWords) at(i int) sqlWord {
	if i < 0 || i >= len(words) {
		return sqlWord{kind: kindSign, from: -1, to: -1}
	}
	return words[i]
}

// first is the word a statement begins with, after opening brackets.
func (words sqlWords) first() sqlWord {
	for i := 0; ; i++ {
		if w := words.at(i); !w.sign("(") {
			return w
		}
	}
}

// has reports whether the words of the sequence stand somewhere one after the other.
func (words sqlWords) has(sequence ...string) bool {
	for i := range words {
		found := true
		for j, s := range sequence {
			found = found && words.at(i+j).is(s)
		}
		if found {
			return true
		}
	}
	return false
}

// uses gives the first word that can be one of the names, or empty. A name in quotes is none of them.
func (words sqlWords) uses(names map[string]bool) string {
	for _, w := range words {
		if w.kind == kindWord && w.can(func(name string) bool { return names[name] }) {
			return w.text
		}
	}
	return ""
}

// single gives where the last word of a statement ends, before the semicolons that may follow it, and is false when there is more after them.
func (words sqlWords) single() (int, bool) {
	end := 0
	for i, w := range words {
		if w.sign(";") {
			return end, !slices.ContainsFunc(words[i:], func(w sqlWord) bool { return !w.sign(";") })
		}
		end = w.to
	}
	return end, true
}

// calls gives the names that stand before an opening bracket, each with the parts in front of its dots. Words such as IN and the names that WITH gives are among them.
func (words sqlWords) calls() []sqlWords {
	named := func(w sqlWord) bool {
		return w.kind == kindWord || w.kind == kindName || w.kind == kindText && w.text != ""
	}
	var out []sqlWords
	for i := range words {
		if !words[i].sign("(") || !named(words.at(i-1)) {
			continue
		}
		from := i - 1
		for words.at(from-1).sign(".") && named(words.at(from-2)) {
			from -= 2
		}
		var path sqlWords
		for ; from < i; from += 2 {
			path = append(path, words[from])
		}
		out = append(out, path)
	}
	return out
}

// called reports whether a function that is one of the names, in small letters, can be called in the statement, whatever schema stands before it.
func (words sqlWords) called(names func(name string) bool) bool {
	return slices.ContainsFunc(words.calls(), func(path sqlWords) bool {
		return path[len(path)-1].can(names)
	})
}
