package chatops

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

const maxTokenLength = 4096

// tokens are a bot's credentials in clear, held only for as long as it takes to use them.
type tokens struct {
	bot string
	// app is Slack's app-level token.
	app string
}

// key tells one set of tokens from another without holding them. A token is far too long to be guessed from its hash.
func (t tokens) key(provider string) string {
	sum := sha256.Sum256([]byte(provider + "\x00" + t.bot + "\x00" + t.app))
	return hex.EncodeToString(sum[:])
}

// String and GoString keep the tokens out of anything printed.
func (tokens) String() string   { return "[tokens]" }
func (tokens) GoString() string { return "[tokens]" }

// platforms are the adapters this instance has, by provider.
type platforms map[string]chat.Platform

func newPlatforms(list []chat.Platform) platforms {
	out := platforms{}
	for _, p := range list {
		out[p.Provider()] = p
	}
	return out
}

func (p platforms) providers() []string { return slices.Sorted(maps.Keys(p)) }

// unknown is the error for a provider with no adapter.
func (p platforms) unknown() error {
	names := p.providers()
	if len(names) == 0 {
		return invalid("provider", "there are no chat platforms here")
	}
	return invalid("provider", "choose one of "+strings.Join(names, ", "))
}

// title is a platform's name for people.
func title(provider string) string {
	if provider == "" {
		return ""
	}
	return strings.ToUpper(provider[:1]) + provider[1:]
}

// check refuses tokens that cannot be right, without repeating them.
func (p platforms) check(provider string, t tokens) error {
	platform, ok := p[provider]
	if !ok {
		return p.unknown()
	}
	for _, f := range []struct{ field, value string }{{"bot_token", t.bot}, {"app_token", t.app}} {
		if len(f.value) > maxTokenLength || strings.ContainsFunc(f.value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return invalid(f.field, "that does not look like a token")
		}
	}
	if t.bot == "" {
		return invalid("bot_token", "give the bot's token")
	}
	alone := platform.ListenKey(&chat.Credentials{Workspace: chat.Workspace{Provider: provider}, BotToken: t.bot}) != ""
	switch {
	case alone && t.app != "":
		return invalid("app_token", title(provider)+" has no app-level token, so leave it out")
	case !alone && t.app == "":
		return invalid("app_token", "give the app-level token as well: "+title(provider)+" needs it for Marmot to hear messages")
	}
	return nil
}

// cleanError is an error whose text has had a bot's tokens taken out.
type cleanError struct {
	text string
	err  error
}

func (e *cleanError) Error() string { return e.text }

// Is and As find what the error is, while its own text stays out of reach of anything that prints a chain of errors.
func (e *cleanError) Is(target error) bool { return errors.Is(e.err, target) }
func (e *cleanError) As(target any) bool   { return errors.As(e.err, target) }

// clean takes the tokens out of an error from a platform: some put a token in the address they are called at, which an error about the call repeats.
func (t tokens) clean(err error) error {
	if err == nil {
		return nil
	}
	return &cleanError{text: t.scrub(err.Error()), err: err}
}

func (t tokens) scrub(text string) string {
	for _, token := range []string{t.bot, t.app} {
		if token == "" {
			continue
		}
		for _, form := range []string{token, url.QueryEscape(token), url.PathEscape(token)} {
			text = strings.ReplaceAll(text, form, "[token]")
		}
	}
	return text
}
