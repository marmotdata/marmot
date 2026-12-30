package llm

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Some providers put more on a reply than its text and calls, and need or want it back: Gemini signs its tool calls, Mistral's content is a list with the thinking in it, and OpenRouter has reasoning_details. It is kept with the message it came on, goes back as it came to the connection it came from and to no other (openAIHistory.From), and is never shown.

// maxCarried bounds what a conversation keeps of it, in bytes. The oldest goes first, and a message's goes whole, since a part of it is refused.
const maxCarried = 256 << 10

// maxPieces bounds what is held of a streamed reply until it is whole. Its pieces say more around each word than the whole does, so this is well above maxCarried.
const maxPieces = 8 << 20

// openAIContent is what a reply says: one text, or a list of parts of which only those of text are the answer.
type openAIContent struct {
	text string
	// parts is the whole list, set only when it holds more than text.
	parts []json.RawMessage
}

func (c *openAIContent) UnmarshalJSON(raw []byte) error {
	*c = openAIContent{}
	if raw = bytes.TrimSpace(raw); len(raw) == 0 || raw[0] != '[' {
		return json.Unmarshal(raw, &c.text)
	}
	var parts []json.RawMessage
	if err := json.Unmarshal(raw, &parts); err != nil {
		return err
	}
	more := false
	for _, raw := range parts {
		var plain string
		if json.Unmarshal(raw, &plain) == nil {
			c.text += plain
			continue
		}
		var part struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Refusal string `json:"refusal"`
		}
		if json.Unmarshal(raw, &part) != nil {
			more = true
			continue
		}
		switch part.Type {
		case "text", "output_text", "":
			c.text += part.Text
		case "refusal":
			c.text += part.Refusal
		default:
			more = true
		}
	}
	if more {
		c.parts = parts
	}
	return nil
}

func textPart(s string) json.RawMessage {
	raw, _ := json.Marshal(map[string]string{"type": "text", "text": s}) //nolint:errcheck // strings always marshal
	return raw
}

// carried is what a message holds for the connection it came from.
type carried struct {
	// Parts is the content as it came, in place of the text.
	Parts []json.RawMessage `json:"content_parts,omitempty"`
	// ExtraContent is where Gemini signs an answer without a call.
	ExtraContent json.RawMessage `json:"extra_content,omitempty"`
	// ReasoningDetails is OpenRouter's, for models whose reasoning has to come back.
	ReasoningDetails json.RawMessage `json:"reasoning_details,omitempty"`
}

func (c carried) size() int {
	n := len(c.ExtraContent) + len(c.ReasoningDetails)
	for _, p := range c.Parts {
		n += len(p)
	}
	return n
}

// given is raw, or nothing when it says nothing.
func given(raw json.RawMessage) json.RawMessage {
	switch string(bytes.TrimSpace(raw)) {
	case "", "null", "[]", "{}", `""`:
		return nil
	}
	return raw
}

// carriedSize is how many bytes m holds for the connection it came from.
func (m openAIMessage) carriedSize() int {
	n := m.size()
	for _, call := range m.ToolCalls {
		for key, value := range call.Extra {
			n += len(key) + len(value)
		}
	}
	return n
}

// unkeepable reports something in what m holds for its connection that the database does not take, with which the whole conversation would not be saved.
func (m openAIMessage) unkeepable() bool {
	values := append([]json.RawMessage{m.ExtraContent, m.ReasoningDetails}, m.Parts...)
	for _, call := range m.ToolCalls {
		if len(call.Extra) > 0 {
			raw, _ := json.Marshal(call.Extra) //nolint:errcheck // it was read as JSON
			values = append(values, raw)
		}
	}
	return slices.ContainsFunc(values, func(raw json.RawMessage) bool { return len(raw) > 0 && !keepable(raw) })
}

var (
	surrogatePair = regexp.MustCompile(`\\u[dD][89abAB][0-9a-fA-F]{2}\\u[dD][c-fC-F][0-9a-fA-F]{2}`)
	surrogate     = regexp.MustCompile(`\\u[dD][89a-fA-F]`)
	longExponent  = regexp.MustCompile(`[eE][-+]?[0-9]{4}`)
)

// keepable reports whether PostgreSQL takes raw, which is JSON, as jsonb: it refuses a NUL, half a surrogate pair, what is not UTF-8 and numbers beyond its own.
func keepable(raw json.RawMessage) bool {
	// An escaped backslash starts no escape of its own
	escapes := bytes.ReplaceAll(raw, []byte(`\\`), []byte("  "))
	if !utf8.Valid(raw) || bytes.Contains(escapes, []byte(`\u0000`)) || surrogate.Match(surrogatePair.ReplaceAll(escapes, nil)) {
		return false
	}
	for d := numbered(raw); ; {
		token, err := d.Token()
		if err != nil {
			return errors.Is(err, io.EOF)
		}
		if n, ok := token.(json.Number); ok && (len(n) > 1000 || longExponent.MatchString(n.String())) {
			return false
		}
	}
}

func numbered(raw json.RawMessage) *json.Decoder {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return d
}

// bare is m with only what any server takes.
func (m openAIMessage) bare() openAIMessage {
	m.carried = carried{}
	m.ToolCalls = slices.Clone(m.ToolCalls)
	for i := range m.ToolCalls {
		m.ToolCalls[i].Extra = nil
	}
	return m
}

// forgetThoughts leaves out of messages all their provider put on them and what the model thought. DeepSeek goes on from that without thinking.
func forgetThoughts(messages []openAIMessage) {
	for i := range messages {
		messages[i] = messages[i].bare()
		messages[i].Reasoned, messages[i].thought = "", thought{}
	}
}

// bareMessages is messages with only what any server takes, and whether there was more.
func bareMessages(messages []openAIMessage) ([]openAIMessage, bool) {
	out, more := slices.Clone(messages), false
	for i, m := range messages {
		if m.carriedSize() > 0 {
			out[i], more = m.bare(), true
		}
	}
	return out, more
}

// bounded is messages with no more than maxCarried held for their connection.
func bounded(messages []openAIMessage) []openAIMessage {
	left := maxCarried
	for i := len(messages) - 1; i >= 0; i-- {
		n := messages[i].carriedSize()
		if n == 0 {
			continue
		}
		if left -= n; left < 0 || messages[i].unkeepable() {
			messages[i] = messages[i].bare()
		}
	}
	return messages
}

// origin names the connection, server and model a history came from, without telling what they are.
func (m *openAIModel) origin() string {
	sum := sha256.Sum256([]byte(strings.Join([]string{m.cfg.Connection, m.endpoint, m.cfg.Model}, "\x00")))
	return hex.EncodeToString(sum[:8])
}

type plainToolCall openAIToolCall

// UnmarshalJSON reads a call and keeps the fields that are not the API's own.
func (c *openAIToolCall) UnmarshalJSON(raw []byte) error {
	var known plainToolCall
	if err := json.Unmarshal(raw, &known); err != nil {
		return err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		return err
	}
	maps.DeleteFunc(all, func(key string, value json.RawMessage) bool {
		return given(value) == nil || slices.Contains([]string{"index", "id", "type", "function"}, strings.ToLower(key))
	})
	if len(all) > 0 {
		known.Extra = all
	}
	*c = openAIToolCall(known)
	return nil
}

func (c openAIToolCall) MarshalJSON() ([]byte, error) {
	raw, err := json.Marshal(plainToolCall(c))
	if err != nil || len(c.Extra) == 0 {
		return raw, err
	}
	all := maps.Clone(c.Extra)
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	return json.Marshal(all)
}

// joinBlocks is the blocks of a streamed reply as they would have come whole: text sent in pieces is put together, and nothing else changes.
func joinBlocks(pieces []json.RawMessage) []json.RawMessage {
	return join(pieces, "text", "thinking", "reasoning.text", "reasoning.summary")
}

// join puts pieces of these kinds together. What a thinking block lists is text, so in there only text is, and it goes no deeper.
func join(pieces []json.RawMessage, kinds ...string) []json.RawMessage {
	lists := slices.Contains(kinds, "thinking")
	type block struct {
		raw    json.RawMessage
		fields map[string]json.RawMessage
		// texts and inner grow with each piece
		texts  map[string]*strings.Builder
		inner  []json.RawMessage
		joined bool
	}
	var blocks []*block
	for _, raw := range pieces {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil || fields == nil {
			blocks = append(blocks, &block{raw: raw})
			continue
		}
		var into *block
		if len(blocks) > 0 && goesOn(blocks[len(blocks)-1].fields, fields, kinds) {
			into = blocks[len(blocks)-1]
			into.joined = true
		} else {
			into = &block{raw: raw, fields: map[string]json.RawMessage{}, texts: map[string]*strings.Builder{}}
			blocks = append(blocks, into)
		}
		for key, value := range fields {
			var s string
			var inner []json.RawMessage
			switch {
			case slices.Contains([]string{"text", "summary", "thinking"}, key) && json.Unmarshal(value, &s) == nil:
				if into.texts[key] == nil {
					into.texts[key] = &strings.Builder{}
				}
				into.texts[key].WriteString(s)
			case lists && key == "thinking" && json.Unmarshal(value, &inner) == nil:
				into.inner = append(into.inner, inner...)
			case into.fields[key] == nil || given(value) != nil:
				into.fields[key] = value
			}
		}
	}
	out := make([]json.RawMessage, 0, len(blocks))
	for _, b := range blocks {
		if !b.joined {
			out = append(out, b.raw)
			continue
		}
		for key, text := range b.texts {
			b.fields[key], _ = json.Marshal(text.String()) //nolint:errcheck // a string always marshals
		}
		if b.inner != nil {
			b.fields["thinking"], _ = json.Marshal(join(b.inner, "text")) //nolint:errcheck // it was read as JSON
		}
		raw, _ := json.Marshal(b.fields) //nolint:errcheck // it was read as JSON
		out = append(out, raw)
	}
	return out
}

// goesOn reports whether next is more of the block last: text of the same one of kinds, and last not yet signed.
func goesOn(last, next map[string]json.RawMessage, kinds []string) bool {
	var kind string
	if json.Unmarshal(last["type"], &kind) != nil || !slices.Contains(kinds, kind) {
		return false
	}
	if !bytes.Equal(last["type"], next["type"]) || given(last["signature"]) != nil {
		return false
	}
	for _, key := range []string{"index", "id"} {
		if a, b := given(last[key]), given(next[key]); a != nil && b != nil && !bytes.Equal(a, b) {
			return false
		}
	}
	return true
}

// streamedParts collects what a streamed reply holds besides its text and calls.
type streamedParts struct {
	content []json.RawMessage
	more    bool
	details []json.RawMessage
	extra   json.RawMessage
	// size is what all of it takes. Past maxPieces nothing is held any more.
	size int
}

func (s *streamedParts) add(delta openAIChoiceMessage) error {
	s.size += carried{Parts: delta.Content.parts, ExtraContent: delta.ExtraContent, ReasoningDetails: delta.ReasoningDetails}.size() + len(delta.Content.text)
	if s.size > maxPieces {
		*s = streamedParts{size: s.size}
		return nil
	}
	if delta.Content.parts != nil {
		s.more = true
		s.content = append(s.content, delta.Content.parts...)
	} else if delta.Content.text != "" {
		s.content = append(s.content, textPart(delta.Content.text))
	}
	if raw := given(delta.ExtraContent); raw != nil {
		s.extra = raw
	}
	if raw := given(delta.ReasoningDetails); raw != nil {
		var details []json.RawMessage
		if err := json.Unmarshal(raw, &details); err != nil {
			return errors.New("reasoning_details is not a list")
		}
		s.details = append(s.details, details...)
	}
	return nil
}

func (s *streamedParts) carried() carried {
	c := carried{ExtraContent: s.extra}
	if s.more {
		c.Parts = joinBlocks(s.content)
	}
	if len(s.details) > 0 {
		c.ReasoningDetails, _ = json.Marshal(joinBlocks(s.details)) //nolint:errcheck // it was read as JSON
	}
	return c
}

// ownHost reports whether base is at host, a provider's own.
func ownHost(base, host string) bool {
	u, err := url.Parse(base)
	return err == nil && strings.EqualFold(u.Hostname(), host)
}

const (
	geminiHost  = "generativelanguage.googleapis.com"
	mistralHost = "api.mistral.ai"
)

// unsignedCall is what Google documents for a call that Gemini did not make, or whose signature is lost.
var unsignedCall = map[string]json.RawMessage{"extra_content": json.RawMessage(`{"google":{"thought_signature":"skip_thought_signature_validator"}}`)}

// asDocumented is messages as the server they go to takes them, where its documentation asks for more than the API it is compatible with.
func (m *openAIModel) asDocumented(messages []openAIWireMessage) []openAIWireMessage {
	switch {
	case ownHost(m.endpoint, geminiHost):
		// Since the last message of a user, the first call of each reply has to be signed
		for i := len(messages) - 1; i >= 0 && messages[i].Role != "user"; i-- {
			if calls := messages[i].ToolCalls; len(calls) > 0 && len(calls[0].Extra) == 0 {
				messages[i].ToolCalls = slices.Clone(calls)
				messages[i].ToolCalls[0].Extra = unsignedCall
			}
		}
	case ownHost(m.endpoint, mistralHost):
		// Every order its guide shows has a reply between a tool's result and what a user says next
		for i := len(messages) - 1; i > 0; i-- {
			if messages[i].Role == "user" && messages[i-1].Role == "tool" {
				said := noReply
				messages = slices.Insert(messages, i, openAIMessage{Role: "assistant", Content: &said}.wire())
			}
		}
	}
	return messages
}
