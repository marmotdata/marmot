package assistant

import (
	"encoding/json"
	"strings"
)

// bareTag is a call that adds a tag, less the word tag that the model took from the request into the name: asked to "put the tag workshop on repairs", gpt-oss asked to add "tag workshop". It is put right only when the message holds those words as they are and not in quotes, as someone who means the word to be part of the name writes it so.
func bareTag(call apiCall, asked string) apiCall {
	if call.Operation != "postAssetsTagsID" {
		return call
	}
	var body map[string]any
	if json.Unmarshal(call.Body, &body) != nil {
		return call
	}
	tag, ok := body["tag"].(string)
	if !ok || len(tag) < 5 || !strings.EqualFold(tag[:4], "tag ") {
		return call
	}
	lower, name := strings.ToLower(asked), strings.ToLower(tag)
	at := strings.Index(lower, name)
	if at < 0 || strings.Contains(lower, "tag "+name) || at > 0 && strings.ContainsAny(lower[at-1:at], "\"'`") || strings.HasSuffix(lower[:at], "“") || strings.HasSuffix(lower[:at], "‘") {
		return call
	}
	body["tag"] = strings.TrimSpace(tag[4:])
	if raw, err := json.Marshal(body); err == nil {
		call.Body = raw
	}
	return call
}
