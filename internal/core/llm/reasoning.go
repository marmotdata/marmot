package llm

import (
	"strings"
	"unicode"
)

// reasoningTags are the conventions by which a model that has no thinking
// blocks of its own, such as MiniMax on Bedrock, writes its chain of
// thought into its text. Only these exact, lowercase names count, so a
// literal "<" or markup in an answer is left alone.
var reasoningTags = []struct{ open, close string }{
	{"<reasoning>", "</reasoning>"},
	{"<think>", "</think>"},
	{"<analysis>", "</analysis>"},
}

// bareAnalysis is how GPT-OSS's analysis channel can reach the text when a
// gateway translates its harmony output: the word alone on the first line,
// never closed. It counts only there, followed by a line break or the end.
const bareAnalysis = "<analysis"

// bareAnalysisLine is the longest way it can end its line, which a piece
// of text shorter than it may yet turn out to be.
var bareAnalysisLine = bareAnalysis + "\r\n"

// Harmony, GPT-OSS's format, frames each message as
// <|start|>role<|channel|>name<|message|>text<|end|>. A gateway can pass
// the markers through as text. The header up to <|message|> is dropped,
// the text of an analysis channel is reasoning, and the other markers are
// dropped where they stand.
const (
	harmonyStart     = "<|start|>"
	harmonyChannel   = "<|channel|>"
	harmonyConstrain = "<|constrain|>"
	harmonyMessage   = "<|message|>"
	harmonyEnd       = "<|end|>"
	harmonyReturn    = "<|return|>"
	harmonyCall      = "<|call|>"
	// maxHarmonyHeader bounds a header: one longer is not harmony, and its
	// text is shown after all.
	maxHarmonyHeader = 200
)

var (
	harmonyMarkers = []string{harmonyStart, harmonyChannel, harmonyConstrain, harmonyMessage, harmonyEnd, harmonyReturn, harmonyCall}
	// harmonyEnds end an analysis channel's text: its own end, or the
	// next message starting without one.
	harmonyEnds = []string{harmonyEnd, harmonyReturn, harmonyCall, harmonyStart}
)

// ReasoningFilter takes the model's reasoning out of its text as the text
// arrives. The reasoning is dropped, as thinking blocks are: it is never
// the answer, so it is neither shown nor stored as one. The conversation's
// history still keeps it verbatim, since the model may need it back.
//
// It holds back text only from a "<" until the next characters show
// whether a tag starts there, and inside a section only as much as could
// be the start of the closing tag. The zero value is ready to use.
type ReasoningFilter struct {
	// pending is text not yet decided: a "<" that may start an opening
	// tag, or, inside a section, what may start its closing tag.
	pending string
	// closing are the tags that end the section being read, empty outside
	// one.
	closing []string
	// header is set inside a harmony header, which holds what it has read
	// of it.
	header *strings.Builder
	// after is set from the end of a section until the next character
	// that is not white space, which is dropped with the section so the
	// answer does not open with the blank lines that followed it.
	after bool
	// shown is set once any text that is not white space was let through.
	shown bool
	// stripped is set once any reasoning was taken out.
	stripped bool
}

// Write takes the next piece of the model's text and returns what of it
// is answer and can be shown now.
func (f *ReasoningFilter) Write(s string) string {
	buf := f.pending + s
	f.pending = ""
	var out strings.Builder
	emit := func(s string) {
		out.WriteString(s)
		if strings.TrimSpace(s) != "" {
			f.shown = true
		}
	}
	for buf != "" {
		if len(f.closing) > 0 {
			end, n := firstOf(buf, f.closing)
			if end < 0 {
				f.pending = buf[len(buf)-partialSuffix(buf, f.closing):]
				return out.String()
			}
			// A harmony message that starts where the analysis ends is read as one
			if buf[end:end+n] == harmonyStart {
				n = 0
			}
			buf = buf[end+n:]
			f.closing, f.after = nil, true
			continue
		}
		if f.header != nil {
			var done bool
			buf, done = f.readHeader(buf, emit)
			if !done {
				return out.String()
			}
			continue
		}
		if f.after {
			buf = strings.TrimLeftFunc(buf, unicode.IsSpace)
			if buf == "" {
				return out.String()
			}
			f.after = false
		}
		lt := strings.IndexByte(buf, '<')
		if lt < 0 {
			emit(buf)
			break
		}
		emit(buf[:lt])
		buf = buf[lt:]
		switch tag, n, undecided := f.openingTag(buf); {
		case tag == harmonyStart || tag == harmonyChannel:
			buf = buf[n:]
			f.header = &strings.Builder{}
			f.header.WriteString(tag)
			f.stripped = true
		case tag == bareAnalysis:
			buf = buf[n:]
			f.after, f.stripped = true, true
		case tag != "" && n > 0 && strings.HasPrefix(tag, "<|"):
			// A marker outside a header, such as the end of a final message
			buf = buf[n:]
			f.stripped = true
		case tag != "":
			buf = buf[n:]
			f.closing, f.stripped = []string{tag}, true
		case undecided:
			f.pending = buf
			return out.String()
		default:
			emit("<")
			buf = buf[1:]
		}
	}
	return out.String()
}

// readHeader reads a harmony header up to its <|message|>, returning what
// follows it and whether the header ended. The text of an analysis channel
// then becomes a section to drop.
func (f *ReasoningFilter) readHeader(buf string, emit func(string)) (string, bool) {
	end := strings.Index(buf, harmonyMessage)
	if end < 0 {
		keep := partialSuffix(buf, []string{harmonyMessage})
		f.header.WriteString(buf[:len(buf)-keep])
		if f.header.Len() > maxHarmonyHeader {
			// Too long for a header: it was text, after the marker that began it
			emit(f.header.String())
			f.header = nil
			return buf[len(buf)-keep:], true
		}
		f.pending = buf[len(buf)-keep:]
		return "", false
	}
	f.header.WriteString(buf[:end])
	header := f.header.String()
	f.header = nil
	buf = buf[end+len(harmonyMessage):]
	if channel := harmonyChannelName(header); channel == "analysis" {
		f.closing = harmonyEnds
	}
	return buf, true
}

// harmonyChannelName is the channel a header names, the word after its
// last <|channel|>.
func harmonyChannelName(header string) string {
	i := strings.LastIndex(header, harmonyChannel)
	if i < 0 {
		return ""
	}
	rest := strings.Fields(header[i+len(harmonyChannel):])
	if len(rest) == 0 {
		return ""
	}
	name, _, _ := strings.Cut(rest[0], "<")
	return name
}

// Close ends the text. It returns what was held back as answer, and
// whether a reasoning section was left open, which is dropped.
func (f *ReasoningFilter) Close() (rest string, unclosed bool) {
	if len(f.closing) > 0 {
		f.pending, f.closing = "", nil
		return "", true
	}
	if f.header != nil {
		// A header never ended: the text after its marker is shown
		rest, f.header = f.header.String()+f.pending, nil
		f.pending = ""
		return rest, false
	}
	rest, f.pending = f.pending, ""
	if strings.TrimRight(rest, "\r") == bareAnalysis && !f.shown {
		f.stripped = true
		return "", false
	}
	if f.after {
		rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
	}
	return rest, false
}

// Stripped reports whether any reasoning was taken out.
func (f *ReasoningFilter) Stripped() bool { return f.stripped }

// openingTag reports whether s, which starts with "<", starts with an
// opening tag or harmony marker, giving the tag (its closing tag, for a
// section) and its length, or is too short yet to tell.
func (f *ReasoningFilter) openingTag(s string) (tag string, n int, undecided bool) {
	for _, t := range reasoningTags {
		if strings.HasPrefix(s, t.open) {
			return t.close, len(t.open), false
		}
		if len(s) < len(t.open) && strings.HasPrefix(t.open, s) {
			undecided = true
		}
	}
	for _, m := range harmonyMarkers {
		if strings.HasPrefix(s, m) {
			return m, len(m), false
		}
		if len(s) < len(m) && strings.HasPrefix(m, s) {
			undecided = true
		}
	}
	if !f.shown {
		// Only at the start, and only on a line of its own
		switch {
		case strings.HasPrefix(s, bareAnalysis+"\n"), strings.HasPrefix(s, bareAnalysis+"\r\n"):
			return bareAnalysis, len(bareAnalysis), false
		case len(s) < len(bareAnalysisLine) && strings.HasPrefix(bareAnalysisLine, s):
			undecided = true
		}
	}
	return "", 0, undecided
}

// firstOf is where the first of tags starts in s, and its length, or -1.
func firstOf(s string, tags []string) (at, n int) {
	at = -1
	for _, t := range tags {
		if i := strings.Index(s, t); i >= 0 && (at < 0 || i < at) {
			at, n = i, len(t)
		}
	}
	return at, n
}

// partialSuffix is the length of the longest end of s that one of tags
// starts with, short of the whole tag.
func partialSuffix(s string, tags []string) int {
	best := 0
	for _, tag := range tags {
		for n := min(len(s), len(tag)-1); n > best; n-- {
			if strings.HasSuffix(s, tag[:n]) {
				best = n
				break
			}
		}
	}
	return best
}

// StripReasoning is the answer in a whole text, without the model's
// reasoning. unclosed reports a section left open at the end, which is
// dropped. When reasoning was taken out, the white space it leaves at
// either end is too.
func StripReasoning(s string) (answer string, unclosed bool) {
	if !strings.Contains(s, "<") {
		return s, false
	}
	var f ReasoningFilter
	answer = f.Write(s)
	rest, unclosed := f.Close()
	answer += rest
	if f.Stripped() {
		answer = strings.TrimSpace(answer)
	}
	return answer, unclosed
}
