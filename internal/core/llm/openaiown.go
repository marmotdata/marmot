package llm

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// openAIModels are models of OpenAI's with the context window its documentation gives, which its list leaves out. The first with suggest that an account has is suggested: the middle of the range leads, and the dearest are left to be picked. A name goes stale harmlessly, since only what the service lists is suggested.
var openAIModels = []struct {
	id      string
	context int
	suggest bool
}{
	{"gpt-6.1-terra", 1_050_000, true},
	{"gpt-5.6-terra", 1_050_000, true},
	{"gpt-6-luna", 1_050_000, true},
	{"gpt-5.4-mini", 400_000, true},
	{"gpt-6.2-sol", 1_050_000, false},
	{"gpt-6.1-sol", 1_050_000, false},
	{"gpt-6.3-astra", 1_050_000, false},
}

// openAIReplyTokens bounds a reply at OpenAI when nobody set a bound. Reasoning counts towards it there, so it is more than elsewhere, and no more than the older models take, which refuse a higher one.
const openAIReplyTokens = 16_000

// DefaultReplyTokens is how many tokens a reply from the model at base may take when nobody set it.
func DefaultReplyTokens(base string) int {
	if ownOpenAI(base) {
		return openAIReplyTokens
	}
	return DefaultMaxOutputTokens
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
	// The zone of an IPv6 address can end in anything
	return host == "api.openai.com" || strings.HasSuffix(host, ".api.openai.com") && !strings.ContainsAny(host, ":%")
}

// ownDeepSeek reports whether base is DeepSeek's own API.
func ownDeepSeek(base string) bool {
	u, err := url.Parse(base)
	return err == nil && strings.EqualFold(u.Hostname(), "api.deepseek.com")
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
