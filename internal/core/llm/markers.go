package llm

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// A chat template marks where a turn starts and ends with tokens such as <|im_end|>. Many local servers render the whole conversation to text and tokenise it at once, so the same characters inside data are read as the token itself. The names below come from the published templates and tokenizer configurations of ChatML and Qwen, gpt-oss (harmony), Llama 2, 3 and 4, Gemma 2 to 4, Mistral, DeepSeek and Phi.
var (
	// markerNames are names between <| and |> that are found however they are spaced. Any other name is found only as a token is written, with no space in it.
	markerNames = squashedSet("im_start im_end im_sep start_header_id end_header_id header_start header_end eot_id eom_id begin_of_text end_of_text startoftext endoftext endofprompt python_tag " +
		"tool_call tool_response tool_calls_begin tool_calls_end tool_call_begin tool_call_end tool_outputs_begin tool_outputs_end tool_output_begin tool_output_end tool_sep begin_of_sentence end_of_sentence")
	// markerWords are such names that are also ordinary words. A table can hold | < | end | > |, so these are found with spaces around the name but not between < and |.
	markerWords = squashedSet("start end message channel constrain return call user assistant system developer tool eot eom")
	// halfMarkers are Gemma 4's, which open as <|turn> and close as <turn|>.
	halfMarkers = squashedSet("turn channel think tool tool_call tool_response")
	// tagMarkers are written as an XML tag is, and none is a tag people write.
	tagMarkers = squashedSet("start_of_turn end_of_turn start_of_image end_of_image bos eos tool_call tool_response think")
	// bracketMarkers are Mistral's, and Llama 2's [INST].
	bracketMarkers = squashedSet("INST SYSTEM_PROMPT AVAILABLE_TOOLS TOOL_CALLS TOOL_RESULTS TOOL_CONTENT THINK MODEL_SETTINGS")
)

const (
	// markerGap is what may stand between the parts of a marker: space, and a mark that shows as nothing much, such as the one variation selector Scrub keeps.
	markerGap = `[\s\p{Z}\p{M}]*`
	// markerName is a name with its own spaces, bounded so that a match stays a name. ▁ is what DeepSeek writes for a space.
	markerName = `/?[a-zA-Z](?:[a-zA-Z0-9_▁\-\s\p{Z}\p{M}]{0,60}[a-zA-Z0-9_▁\p{M}])?`
)

var (
	// The fullwidth forms are DeepSeek's bar, and brackets that a tokenizer which normalises its input reads as the plain ones
	exactMarker   = regexp.MustCompile(`[<＜][|｜](?:/?[a-zA-Z][a-zA-Z0-9_▁/:.\-]+|")[|｜][>＞]`)
	pipedMarker   = regexp.MustCompile(`[<＜]` + markerGap + `[|｜]` + markerGap + `(` + markerName + `)` + markerGap + `[|｜]` + markerGap + `[>＞]`)
	halfMarker    = regexp.MustCompile(`[<＜](?:[|｜]` + markerGap + `(` + markerName + `)|` + markerGap + `(` + markerName + `)` + markerGap + `[|｜])` + markerGap + `[>＞]`)
	tagMarker     = regexp.MustCompile(`[<＜]` + markerGap + `/?` + markerGap + `(` + markerName + `)` + markerGap + `[>＞]`)
	bracketMarker = regexp.MustCompile(`[\[［]` + markerGap + `/?` + markerGap + `(` + markerName + `)` + markerGap + `[\]］]`)
	sysMarker     = regexp.MustCompile(`(?i)[<＜]` + markerGap + `[<＜]` + markerGap + `/?` + markerGap + `SYS` + markerGap + `[>＞]` + markerGap + `[>＞]`)
	// struck is text struck through in HTML or Markdown, whose tags are also how Llama 2 and Mistral begin and end a sequence
	struck = regexp.MustCompile(`(?i)<s>[^<>‹\n]*[^<>‹\s][^<>‹\n]*</s>|</?s>`)
	// tightBars is a marker whose bars touch its brackets, and joinedTo what a word or an index ends in
	tightBars    = regexp.MustCompile(`^.[|｜][\s\S]*[|｜].$`)
	joinedTo     = regexp.MustCompile(`[A-Za-z0-9_\]]`)
	bareSequence = regexp.MustCompile(`(?i)^</?s>$`)
)

// PlainMarkers rewrites a chat template's control tokens in text that did not come from Marmot, so that no server reads one as the start or end of a turn: <|im_end|> becomes ‹|im_end|› and [INST] becomes ‹INST›. Only the brackets change, so the text still reads as it did, and text with no marker in it is returned as it is. Odd case, spaces and fullwidth characters are seen through; characters that do not show are Scrub's, which comes first.
//
// WrapData calls it, and so do both clients for all they send (plainTurn, plainTools), since a person's message, an error or the description of a plugin's tool reaches a model outside WrapData. What a person is shown does not need it.
func PlainMarkers(s string) string {
	if !strings.ContainsAny(s, "<＜[［") {
		return s
	}
	s = sysMarker.ReplaceAllStringFunc(s, plainBrackets)
	s = exactMarker.ReplaceAllStringFunc(s, plainBrackets)
	s = replaceNamed(s, pipedMarker, func(f found) bool {
		return markerNames[f.name] || (markerWords[f.name] && tightBars.MatchString(f.marker))
	})
	s = replaceNamed(s, halfMarker, func(f found) bool { return halfMarkers[f.name] })
	s = replaceNamed(s, tagMarker, func(f found) bool {
		// Written another way, one can be a type's parameter, as in List<Think>
		return tagMarkers[f.name] && (f.marker == strings.ToLower(f.marker) || !f.joined)
	})
	s = replaceNamed(s, bracketMarker, func(f found) bool {
		// Written another way, one can be an index or a link, as in rows[inst] and [inst](url)
		exact := f.marker == strings.ToUpper(f.marker) && !strings.ContainsFunc(f.marker, unicode.IsSpace)
		return bracketMarkers[f.name] && (exact || (!f.joined && !strings.ContainsAny(f.next, "([:")))
	})
	return struck.ReplaceAllStringFunc(s, func(m string) string {
		if bareSequence.MatchString(m) {
			return plainBrackets(m)
		}
		return m
	})
}

// plainTurn is a turn without a chat template's control tokens.
func plainTurn(turn Turn) Turn {
	turn.Text = PlainMarkers(turn.Text)
	turn.Results = slices.Clone(turn.Results)
	for i := range turn.Results {
		turn.Results[i].Content = PlainMarkers(turn.Results[i].Content)
	}
	return turn
}

// plainTools is tools without a chat template's control tokens in their descriptions and schemas, which can come from a plugin.
func plainTools(tools []ToolDef) []ToolDef {
	tools = slices.Clone(tools)
	for i := range tools {
		tools[i].Description = PlainMarkers(tools[i].Description)
		schema, err := json.Marshal(tools[i].Schema)
		if err != nil {
			continue
		}
		var plain map[string]any
		if out := plainJSON(schema); !bytes.Equal(out, schema) && json.Unmarshal(out, &plain) == nil {
			tools[i].Schema = plain
		}
	}
	return tools
}

// plainJSON is a JSON value without a chat template's control tokens in its strings, or the value as it is when it has none. It reads the value, since a string can spell < as \u003c.
func plainJSON(raw json.RawMessage) json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return raw
	}
	changed := false
	plain := func(s string) string {
		out := PlainMarkers(s)
		changed = changed || out != s
		return out
	}
	var walk func(any) any
	walk = func(v any) any {
		switch v := v.(type) {
		case string:
			return plain(v)
		case []any:
			for i := range v {
				v[i] = walk(v[i])
			}
		case map[string]any:
			out := make(map[string]any, len(v))
			for k, x := range v {
				out[plain(k)] = walk(x)
			}
			return out
		}
		return v
	}
	v = walk(v)
	if !changed {
		return raw
	}
	out, err := json.Marshal(v)
	if err != nil {
		return raw
	}
	return out
}

// PlainTags takes the brackets off every tag of those names in s, opening or closing, as PlainMarkers does off a marker. A person's or a model's words need it before they go into or beside a tag that marks them, so that they cannot close it or open another.
func PlainTags(s string, names ...string) string {
	if !strings.ContainsAny(s, "<＜") {
		return s
	}
	names = slices.Clone(names)
	for i := range names {
		names[i] = regexp.QuoteMeta(names[i])
	}
	return regexp.MustCompile(`(?i)[<＜]\s*/?\s*(?:`+strings.Join(names, "|")+`)(?:\s[^<>＜＞]*)?[>＞]`).ReplaceAllStringFunc(s, plainBrackets)
}

// found is text shaped like a marker.
type found struct {
	marker string
	// name is what is between its brackets, squashed.
	name string
	// joined is set when a letter, a digit, _ or ] stands right before it, and next is the character right after it.
	joined bool
	next   string
}

// replaceNamed takes the brackets off each match of re that is a marker. The name is the group of re that matched.
func replaceNamed(s string, re *regexp.Regexp, is func(found) bool) string {
	var b strings.Builder
	at := 0
	for _, m := range re.FindAllStringSubmatchIndex(s, -1) {
		f := found{marker: s[m[0]:m[1]], joined: joinedTo.MatchString(s[max(0, m[0]-1):m[0]]), next: s[m[1]:min(len(s), m[1]+1)]}
		for g := 2; g < len(m); g += 2 {
			if m[g] >= 0 {
				f.name = squashed(s[m[g]:m[g+1]])
			}
		}
		if is(f) {
			b.WriteString(s[at:m[0]])
			b.WriteString(plainBrackets(f.marker))
			at = m[1]
		}
	}
	b.WriteString(s[at:])
	return b.String()
}

var plainer = strings.NewReplacer("<", "‹", "＜", "‹", "[", "‹", "［", "‹", ">", "›", "＞", "›", "]", "›", "］", "›")

func plainBrackets(marker string) string { return plainer.Replace(marker) }

// squashed is a marker's name without case, spaces or what stands for them.
func squashed(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '_' || r == '▁' || r == '-' || r == '/' || unicode.IsSpace(r) || unicode.In(r, unicode.Z, unicode.M) {
			return -1
		}
		return unicode.ToLower(r)
	}, name)
}

func squashedSet(names string) map[string]bool {
	out := map[string]bool{}
	for _, n := range strings.Fields(names) {
		out[squashed(n)] = true
	}
	return out
}
