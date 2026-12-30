package llm

import (
	"slices"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

// Every provider refuses a history in which a call has no result, and then refuses every message after it, so its conversation could never go on. A turn that ended before its last results were kept left such calls. Each is answered with noResult when the history is next sent, wherever in it the call is.

// owed is the calls that no result answers, each result taken once.
func owed(calls, results []string) []string {
	var out []string
	results = slices.Clone(results)
	for _, id := range calls {
		if i := slices.Index(results, id); i >= 0 {
			results = slices.Delete(results, i, i+1)
			continue
		}
		out = append(out, id)
	}
	return out
}

func anthropicAnswered(messages []anthropic.MessageParam) []anthropic.MessageParam {
	for i := 0; i < len(messages)-1; i++ {
		reply, next := messages[i].OfAssistant, messages[i+1].OfUser
		if reply == nil {
			continue
		}
		var calls, results []string
		for _, b := range reply.Content {
			if b.OfToolUse != nil {
				calls = append(calls, b.OfToolUse.ID)
			}
		}
		if next != nil {
			for _, b := range next.Content {
				if b.OfToolResult != nil {
					results = append(results, b.OfToolResult.ToolUseID)
				}
			}
		}
		var blocks []anthropic.ContentBlockParamUnion
		for _, id := range owed(calls, results) {
			blocks = append(blocks, anthropic.NewToolResultBlock(id, noResult, true))
		}
		if blocks == nil {
			continue
		}
		if next == nil {
			messages = slices.Insert(messages, i+1, anthropic.NewUserMessage(blocks...))
		} else {
			messages[i+1] = anthropic.NewUserMessage(append(blocks, next.Content...)...)
		}
		// Thinking is bound to what came before it, which has changed
		messages = withoutThinking(messages, i+2, len(messages))
	}
	return messages
}

func openAIAnswered(messages []openAIMessage) []openAIMessage {
	for i := 0; i < len(messages); i++ {
		if len(messages[i].ToolCalls) == 0 {
			continue
		}
		var calls, results []string
		for _, c := range messages[i].ToolCalls {
			calls = append(calls, c.ID)
		}
		end := i + 1
		for ; end < len(messages) && messages[end].Role == "tool"; end++ {
			results = append(results, messages[end].ToolCallID)
		}
		for _, id := range owed(calls, results) {
			said := noResult
			messages = slices.Insert(messages, end, openAIMessage{Role: "tool", Content: &said, ToolCallID: id, IsError: true})
			end++
		}
	}
	return messages
}

func responsesAnswered(items []responsesItem) []responsesItem {
	out := make([]responsesItem, 0, len(items))
	var calls, results []string
	// settle answers what the last reply's calls are owed, once what comes next is no part of that reply or its results
	settle := func() {
		for _, id := range owed(calls, results) {
			said := noResult
			out = append(out, responsesItem{Type: itemCallOutput, CallID: id, Output: &said, IsError: true})
		}
		calls, results = nil, nil
	}
	for _, item := range items {
		switch {
		case item.Type == itemCallOutput:
			results = append(results, item.CallID)
		case item.Type == itemMessage && item.Role == "user", len(results) > 0:
			settle()
		}
		if item.Type == itemCall {
			calls = append(calls, item.CallID)
		}
		out = append(out, item)
	}
	settle()
	return out
}
