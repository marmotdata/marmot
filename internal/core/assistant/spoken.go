package assistant

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// spoken is text for the model that stands outside the data tag, where it follows what it reads. It is made of fixed words, and what goes in them from anywhere else is either quoted on one line or inside a data tag of its own, so nothing that was read can pass for Marmot's word. Only the functions here make it.
type spoken []part

type part struct {
	text string
	// read is set for text that goes inside the data tag.
	read bool
}

// inTag is a value of told for text that was read somewhere, such as an error of a database or the names of people: it goes inside a data tag, where a short value of the model's own is only quoted.
type inTag string

// told is f with a value in place of each %s: a string quoted, several quoted with commas between, and inTag inside the data tag.
func told(f fixedWords, values ...any) spoken {
	texts := strings.Split(string(f), "%s")
	var out spoken
	if texts[0] != "" {
		out = spoken{{text: texts[0]}}
	}
	for i, text := range texts[1:] {
		if i < len(values) {
			switch v := values[i].(type) {
			case spoken:
				out = append(out, v...)
			case fixedWords:
				out = append(out, part{text: string(v)})
			case inTag:
				out = append(out, part{text: string(v), read: true})
			case int:
				out = append(out, part{text: strconv.Itoa(v)})
			case []string:
				all := make([]string, len(v))
				for i, s := range v {
					all[i] = quotedValue(s)
				}
				out = append(out, part{text: strings.Join(all, ", ")})
			case string:
				out = append(out, part{text: quotedValue(v)})
			}
		}
		if text != "" {
			out = append(out, part{text: text})
		}
	}
	return out
}

// ownWords is text that Marmot put together from nothing but its own: what is built in of its operations and kinds of knowledge, and a date. Nothing that was read or written by anyone goes in it.
func ownWords(text string) spoken { return spoken{{text: text}} }

func (w spoken) and(more ...spoken) spoken {
	out := append(spoken{}, w...)
	for _, m := range more {
		out = append(out, m...)
	}
	return out
}

// under is the words as a model reads them in the conversation whose data tag has nonce.
func (w spoken) under(nonce string) string {
	var b strings.Builder
	for _, p := range w {
		if p.read {
			b.WriteString(llm.WrapData(nonce, truncate(p.text, maxResultRunes)))
		} else {
			b.WriteString(p.text)
		}
	}
	return b.String()
}

// maxQuoted bounds a value that is quoted outside the data tag.
const maxQuoted = 80

var (
	quoteMarks = regexp.MustCompile("[\"`“”„‟«»″‶＂❝❞〝〞〟ˮʺ״⹂🙶🙷「」『』]")
	brackets   = strings.NewReplacer("<", "‹", ">", "›", "＜", "‹", "＞", "›")
)

// quotedValue is a value between quotation marks that it cannot close, on one line that it cannot end, without a credential, a character nobody can see or what a model's template or the data tag is written with.
func quotedValue(s string) string {
	s = llm.PlainMarkers(llm.RedactSecrets(llm.Scrub(s)))
	s = brackets.Replace(quoteMarks.ReplaceAllString(s, "'"))
	return `"` + truncate(strings.Join(strings.Fields(s), " "), maxQuoted) + `"`
}

// insideTag is the text in the first data tag of a result, or all of it when it has none.
func insideTag(content string) string {
	open := dataTagOpen.FindStringSubmatchIndex(content)
	if open == nil {
		return content
	}
	text, _, _ := strings.Cut(content[open[1]:], "\n</"+content[open[2]:open[3]]+">")
	return text
}

var dataTagOpen = regexp.MustCompile(`<(data-[0-9a-f]+)>\n`)
