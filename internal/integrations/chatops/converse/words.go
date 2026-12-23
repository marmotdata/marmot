package converse

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
)

// What the bot says itself, in the markup of package chat.
const (
	tryLater      = "Something went wrong. Try again in a minute."
	interrupted   = "This answer was interrupted. Ask again."
	secretRefused = "That message looks like it holds a password, key or token, so I did not save it or send it to a model. Please delete it here and change the secret."
	mentionAgain  = "_To go on, mention me again in this thread._"
)

// notLinked is what an account Marmot answers nothing is told, and what to do about it.
func (s *Service) notLinked(ctx context.Context, connectionID, provider string, err error) chat.Outgoing {
	link, unlink := chatops.LinkCommands(provider)
	switch {
	case errors.Is(err, chatops.ErrLinkedApart):
		return chat.Outgoing{Text: "This account is linked to different Marmot users in different places, so I cannot tell who is asking. Send " + chat.CodeSpan(unlink) + " here, then link it again."}
	case errors.Is(err, chatops.ErrMayNotChat):
		return chat.Outgoing{Text: "Your Marmot user may not ask Marmot in chat. Ask a Marmot administrator to allow it, or link another user with " + chat.CodeSpan(link) + "."}
	}
	return chatops.HowToLink(provider, s.deps.Bots.URL(ctx, connectionID, chatops.LinkPath(provider)))
}

func help(provider string) string {
	where := "Send me a direct message, or mention me in a channel where Marmot answers."
	if provider == chat.ProviderSlack {
		where += " In a channel, mention me each time: I do not hear other messages in the thread."
	}
	return "Ask me about your data, who owns it or what it feeds. " + where
}

// refusal is what the person reads when the assistant did not take their message or their decision.
func refusal(err error) string {
	var r *assistant.Refusal
	if errors.As(err, &r) {
		return chat.Escape(r.Message)
	}
	for _, w := range []struct {
		err  error
		text string
	}{
		{assistant.ErrBusy, "Marmot is still answering in this conversation. Ask again when it is done."},
		{assistant.ErrRateLimited, "You are sending messages quickly. Wait a moment and try again."},
		{assistant.ErrLimitExceeded, "Marmot has reached this instance's limit for now. Try again later."},
		{assistant.ErrNoModel, "No model is connected, so Marmot cannot answer. Ask a Marmot administrator to connect one."},
		{assistant.ErrNoDefault, "No model is chosen for chat, so Marmot cannot answer. Ask a Marmot administrator to choose one."},
		{assistant.ErrContextTooSmall, "The connected model does not have room for Marmot's instructions. Ask a Marmot administrator to choose a larger one."},
		{assistant.ErrSecretRefused, secretRefused},
		{assistant.ErrInvalid, "I could not take that message. It may be too long, so try a shorter one."},
		{assistant.ErrActionClosed, "That change was already decided or has expired."},
		{assistant.ErrNotFound, "That is no longer there."},
		{assistant.ErrReauthRequired, "Open this change in Marmot to decide it: it needs a recent sign-in."},
		{errNotNow, "Marmot cannot answer you here now. Sign in to Marmot to see what is wrong with your account, or ask an administrator."},
	} {
		if errors.Is(err, w.err) {
			return w.text
		}
	}
	return tryLater
}

// sentence is what another package says is in the way, which may read as the end of a longer sentence.
func sentence(s string) string {
	first, size := utf8.DecodeRuneInString(s)
	return chat.Escape(string(unicode.ToUpper(first))+strings.TrimSuffix(s[size:], ".")) + "."
}

// wentWrong is an error the assistant shows in a conversation, as the web's panel words it. Some come with words of their own.
func wentWrong(body json.RawMessage) string {
	var e struct {
		Code string `json:"code"`
		Text string `json:"text"`
	}
	if json.Unmarshal(body, &e) != nil {
		return tryLater
	}
	if e.Text != "" {
		return chat.Escape(e.Text)
	}
	switch e.Code {
	case "too_long":
		return "That took too many steps, so Marmot stopped. Try a narrower question."
	case "cut_off":
		return "The model reached the most it can write at once before it finished. Ask for one thing at a time."
	case "refused":
		return "Marmot cannot help with that."
	case "model_busy":
		return "Marmot is busy. Try again in a minute."
	case "stopped":
		return interrupted
	case "no_model":
		return refusal(assistant.ErrNoModel)
	case "no_default":
		return refusal(assistant.ErrNoDefault)
	case "context_too_small":
		return refusal(assistant.ErrContextTooSmall)
	}
	return "Marmot could not finish that answer. Try again."
}
