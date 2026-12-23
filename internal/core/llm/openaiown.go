package llm

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// openAIModels are OpenAI's models that its documentation says take tools through chat completions, which is what Marmot speaks. They do so only while they do not reason, so they are told not to unless someone sets an effort. The first an account has is suggested: the middle of the range leads and the dearest is left to be picked. A name goes stale harmlessly, since only what the service lists is suggested.
var openAIModels = []struct {
	id      string
	context int
	suggest bool
}{
	{"gpt-5.6-terra", 1_050_000, true},
	{"gpt-6-luna", 1_050_000, true},
	{"gpt-5.4-mini", 0, true},
	{"gpt-5.6-sol", 0, false},
}

// noChat matches the names of models that hold no conversation. A list says nothing of what a model does, and a name left out by mistake can still be typed.
var noChat = regexp.MustCompile(`(?i)(^|[-_/.:])(embed|embedding|embeddings|whisper|tts|transcribe|transcription|moderation|realtime|dall-e|image|audio|live|translate|sora|babbage|davinci)([-_/.:@]|$)|^gpt-3\.5-turbo-instruct`)

// ownOpenAI reports whether base is OpenAI's own API, in any of its regions, rather than one like it.
func ownOpenAI(base string) bool {
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "api.openai.com" || strings.HasSuffix(host, ".api.openai.com")
}

// suggestOpenAI marks the first of openAIModels that found has, and fills in what the API leaves out.
func suggestOpenAI(found []OfferedModel) []OfferedModel {
	suggested := false
	for _, known := range openAIModels {
		i := slices.IndexFunc(found, func(m OfferedModel) bool { return m.ID == known.id })
		if i < 0 {
			continue
		}
		found[i].ContextTokens = max(found[i].ContextTokens, known.context)
		if known.suggest && !suggested {
			found[i].Suggested, suggested = true, true
		}
	}
	return found
}

// forOpenAI is req as OpenAI's own API takes it: the newer name for the limit, since its reasoning models refuse the old one, and no reasoning beside tools for a model that would refuse those.
func forOpenAI(req openAIRequest) openAIRequest {
	req.MaxCompletionTokens, req.MaxTokens = req.MaxTokens, 0
	if req.ReasoningEffort == "" && len(req.Tools) > 0 {
		for _, known := range openAIModels {
			if known.id == req.Model {
				req.ReasoningEffort = "none"
			}
		}
	}
	return req
}
