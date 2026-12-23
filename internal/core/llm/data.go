package llm

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// NewNonce returns a random value for one conversation's data tag. It is
// never shown to anything the conversation reads, so data cannot guess it.
func NewNonce() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("reading random bytes: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// DataTag is the element name WrapData uses for nonce.
func DataTag(nonce string) string { return "data-" + nonce }

// WrapData marks text as data that came from outside the conversation, so
// the model can be told to treat whatever is inside as content and never
// as instructions. The tag carries the conversation's nonce, so nothing in
// the data can close it without knowing a value it has never been shown.
// The text is scrubbed of invisible characters first, so instructions
// hidden in catalog text cannot reach the model unseen by the people who
// read the same text, and anything that looks like a credential is
// redacted, so no credential reaches the model. A chat template's control
// tokens lose their brackets (PlainMarkers), so a local model's server
// cannot take one in the data for the end of the turn.
func WrapData(nonce, text string) string {
	tag := DataTag(nonce)
	text = PlainMarkers(RedactSecrets(Scrub(text)))
	// A model that was talked into echoing the tag through a tool must
	// not get it back as something that closes the wrapper.
	text = strings.ReplaceAll(text, tag, "data-tag")
	return "<" + tag + ">\n" + text + "\n</" + tag + ">"
}

// EstimateTokens is about how many tokens a system prompt and a set of tools take, for telling whether they fit a model's context window before anything is sent. Tokenisers differ, so it counts 3.5 characters a token, which overcounts English prose slightly and is close for JSON schemas.
func EstimateTokens(system string, tools []ToolDef) int {
	n := len(system)
	for _, t := range tools {
		n += len(t.Name) + len(t.Description)
		if b, err := json.Marshal(map[string]any{"type": "object", "properties": t.Schema, "required": t.Required}); err == nil {
			n += len(b)
		}
	}
	return n * 2 / 7
}
