package agent

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
)

// Credentials. llm.WrapData takes them out of what the model is shown, and the functions here take them out of what the run keeps, where text first enters it: a query's cells, a tool's output, an error and the model's own words. So the model, a citation and the run's record hold the same text, and a number inside a redacted value is not one the answer may repeat.

// clean is text without hidden characters or credentials, as llm.WrapData shows it to the model.
func clean(s string) string { return llm.RedactSecrets(llm.Scrub(s)) }

// cleanCell is one cell's text, bounded. The column's name counts, so a value under "password" is redacted as password=value would be. Credentials go before the text is cut, since half of one is no longer recognised, and again after, so that a marker the cut left open reads the same wherever the cell is shown.
func cleanCell(column, s string) string {
	s = clean(s)
	if label := column + "="; column != "" {
		if rest, ok := strings.CutPrefix(llm.RedactSecrets(label+s), label); ok {
			s = rest
		}
	}
	return clean(truncateRunes(s, maxCellRunes))
}

// jsonString is one string in valid JSON, quotes included.
var jsonString = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

// cleanJSON is valid JSON as text with each string in it cleaned. Working on the strings themselves finds a credential whose quotes or line breaks the encoding has escaped, and keeps the order of the fields.
func cleanJSON(raw []byte) string {
	out := jsonString.ReplaceAllFunc(raw, func(quoted []byte) []byte {
		var s string
		if json.Unmarshal(quoted, &s) != nil {
			return quoted
		}
		cleaned := clean(s)
		if cleaned == s {
			return quoted
		}
		return mustJSON(cleaned)
	})
	return clean(string(out))
}

// cleanStep is a step as it may be stored.
func cleanStep(s Step) Step {
	s.Summary, s.Output = clean(s.Summary), clean(s.Output)
	if len(s.Input) > 0 {
		if in := json.RawMessage(cleanJSON(s.Input)); json.Valid(in) {
			s.Input = in
		} else {
			s.Input = json.RawMessage(`{"note":"input held a credential and was not recorded"}`)
		}
	}
	return s
}

// cleanProse is text the model wrote for the result. Markup goes first, since removing it can join the halves of a credential, and again last, since what replaces a credential must not become the text of a link.
func cleanProse(s string) string { return sanitizeText(clean(sanitizeText(s))) }

// cleanTemplate is cleanProse for a summary, leaving its placeholders alone: "token: {{count}}" is a figure's place and not a credential.
func cleanTemplate(s string) string {
	s = sanitizeText(s)
	var b strings.Builder
	at := 0
	for _, m := range placeholderPattern.FindAllStringIndex(s, -1) {
		b.WriteString(clean(s[at:m[0]]))
		b.WriteString(s[m[0]:m[1]])
		at = m[1]
	}
	b.WriteString(clean(s[at:]))
	return sanitizeText(b.String())
}

// turnTokens is about how many tokens a turn adds to the conversation.
func turnTokens(t modelconn.Turn) int64 {
	n := llm.EstimateTokens(pieces(t.Text).String(), nil)
	for _, res := range t.Results {
		n += llm.EstimateTokens(res.Content, nil)
	}
	return int64(n)
}

// count adds what a call used to the run's.
func (r *run) count(ctx context.Context, u llm.TokenUsage) {
	r.usage.InputTokens += u.Input
	r.usage.CacheWriteTokens += u.CacheWrite
	r.usage.OutputTokens += u.Output
	r.reportUsage(ctx)
}

// usageOf is what a model call used, and whether the server said. A server that reports nothing would leave the run without a token limit, so the call is counted from what was sent and what came back.
func (r *run) usageOf(ctx context.Context, reply *llm.Reply) (llm.TokenUsage, bool) {
	answer := llm.EstimateTokens(reply.Text, nil)
	for _, c := range reply.Calls {
		answer += llm.EstimateTokens(c.Name, nil) + llm.EstimateTokens(string(c.Input), nil)
	}
	asked := r.sent
	r.sent += int64(answer)
	if reply.Usage.Input > 0 || reply.Usage.Output > 0 {
		return reply.Usage, true
	}
	if !r.unreported {
		r.unreported = true
		r.note(ctx, StepOK, "The model's server does not report the tokens it uses, so this run counts an estimate")
	}
	return llm.TokenUsage{Input: asked, Output: int64(answer)}, false
}
