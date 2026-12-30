package llm

import (
	"encoding/json"
	"errors"
	"regexp"
)

// ErrContextOverflow marks a server's refusal of a request that is too long, whatever words the server used. Not every server refuses one: Ollama drops the oldest messages instead and answers, so a caller that must not lose any compares EstimateTokens with the window before it sends.
var ErrContextOverflow = errors.New("the request does not fit the model's context window")

// overflowWords are the ways servers say so. In order: OpenAI's code and llama.cpp's type, which gateways repeat inside their own message; Anthropic; Anthropic's older models, for input and reply together; Bedrock; OpenAI, Mistral and older vLLM; vLLM; llama.cpp and Ollama; LM Studio; Gemini.
var overflowWords = regexp.MustCompile(`(?i)context_length_exceeded|exceed_context_size` +
	`|prompt is too long` +
	`|exceeds? (?:the )?context limit` +
	`|input is too long for` +
	`|maximum context length` +
	`|longer than the (?:maximum model length|model's context length)` +
	`|exceeds? the (?:available |model's )?context (?:size|length|window)` +
	`|greater than the context length` +
	`|input token count.{0,40} exceeds the maximum`)

// overflowCodes are the codes and types that say so on their own.
var overflowCodes = map[string]bool{"context_length_exceeded": true, "exceed_context_size_error": true}

// contextOverflow reports whether an error answer refuses a request for being too long. body is the answer and detail its message (see errorDetail). Words are looked for in the message alone, which is cut short, because a server may repeat the request further on in its answer.
func contextOverflow(body []byte, detail string) bool {
	if overflowWords.MatchString(detail) {
		return true
	}
	type codes struct {
		Code any `json:"code"`
		Type any `json:"type"`
	}
	says := func(c codes) bool {
		code, _ := c.Code.(string)
		kind, _ := c.Type.(string)
		return overflowCodes[code] || overflowCodes[kind]
	}
	var top struct {
		codes
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &top) != nil {
		return false
	}
	var inner codes
	return says(top.codes) || (json.Unmarshal(top.Error, &inner) == nil && says(inner))
}
