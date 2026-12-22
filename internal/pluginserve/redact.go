package pluginserve

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/plugin"
)

// A plugin can repeat the credentials it was given, as when a client library puts its connection string in an error. Everything it says is therefore redacted here, in the only process that knows its settings, before it is signed, sent, logged or audited. The rows of a query are left as they are: they are the data someone asked for.

// Redactor returns a function that takes the credentials in the sources' settings out of a text their plugins may have written: the fields a plugin marks as sensitive and the password in any URL, each also as a URL and as JSON write it.
func Redactor(sources ...LocalSource) func(string) string {
	var all []string
	seen := map[string]bool{}
	for _, src := range sources {
		secrets := plugin.SecretValuesForPlugin(src.PluginID, src.Config)
		for _, v := range plugin.StringLeaves(src.Config) {
			secrets = append(secrets, urlPassword(v)...)
		}
		for _, v := range secrets {
			for _, form := range []string{v, url.QueryEscape(v), url.PathEscape(v), strings.TrimPrefix(url.UserPassword("", v).String(), ":"), jsonForm(v, true), jsonForm(v, false)} {
				if !seen[form] {
					seen[form] = true
					all = append(all, form)
				}
			}
		}
	}
	return plugin.SecretRedactor(all)
}

// urlPassword returns the password in v as it is written there and as it reads, or nothing when v is not a URL with one. It does not use url.Parse, which refuses a password that should have been escaped.
func urlPassword(v string) []string {
	_, rest, ok := strings.Cut(v, "://")
	if !ok {
		return nil
	}
	at := strings.LastIndexByte(rest, '@')
	if at < 0 {
		return nil
	}
	_, password, _ := strings.Cut(rest[:at], ":")
	if password == "" {
		return nil
	}
	out := []string{password}
	if plain, err := url.PathUnescape(password); err == nil && plain != password {
		out = append(out, plain)
	}
	return out
}

// clean redacts a text of the source's plugin.
func (src LocalSource) clean(s string) string {
	if s == "" {
		return s
	}
	if src.redact == nil {
		return Redactor(src)(s)
	}
	return src.redact(s)
}

// jsonForm is v as it stands between the quotes of a JSON string.
func jsonForm(v string, escapeHTML bool) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(escapeHTML)
	if err := enc.Encode(v); err != nil {
		return v
	}
	return strings.TrimSuffix(strings.TrimPrefix(b.String(), `"`), "\"\n")
}

// redactError is err with its message redacted, keeping its code. An error with nothing to take out is returned as it is.
func (src LocalSource) redactError(err error) error {
	if err == nil {
		return nil
	}
	st, ok := status.FromError(err)
	if !ok {
		st = status.FromContextError(err)
	}
	msg := src.clean(st.Message())
	// Details are never read, and cannot be redacted without knowing what they are.
	if msg == st.Message() && len(st.Details()) == 0 {
		return err
	}
	return status.Error(st.Code(), msg)
}

// redactJSON redacts every string in raw, names included. What is not JSON is left for its encoder to refuse.
func (src LocalSource) redactJSON(raw json.RawMessage) json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return raw
	}
	changed := false
	v = src.redactValue(v, &changed)
	if !changed {
		return raw
	}
	out, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return out
}

func (src LocalSource) redactValue(v any, changed *bool) any {
	switch t := v.(type) {
	case string:
		s := src.clean(t)
		*changed = *changed || s != t
		return s
	case []any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = src.redactValue(t[i], changed)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			name := src.clean(k)
			*changed = *changed || name != k
			out[name] = src.redactValue(e, changed)
		}
		return out
	}
	return v
}

func (src LocalSource) redactAll(in []string) []string {
	var out []string
	for _, s := range in {
		out = append(out, src.clean(s))
	}
	return out
}

// errPlanHoldsSecret refuses a plan that cannot be shown as it would run.
var errPlanHoldsSecret = status.Error(codes.FailedPrecondition, "its target or the state it was planned against holds a credential from the pipeline's settings, so it cannot be shown to whoever approves it")

const undoDroppedForSecret = "The undo the plugin returned holds a credential from the pipeline's settings, so it was dropped and this change cannot be undone here."

// redactPlan redacts a plan. What an approval covers must be what runs, so a plan whose target or precondition would change is refused.
func (src LocalSource) redactPlan(p *pluginsdk.ToolPlan) (*pluginsdk.ToolPlan, error) {
	if src.clean(p.Target) != p.Target || src.clean(string(p.TargetKind)) != string(p.TargetKind) || src.clean(p.Precondition) != p.Precondition {
		return nil, errPlanHoldsSecret
	}
	out := *p
	out.Summary, out.Diff, out.Warnings = src.clean(p.Summary), src.clean(p.Diff), src.redactAll(p.Warnings)
	out.Before, out.After = src.redactJSON(p.Before), src.redactJSON(p.After)
	return &out, nil
}

// redactResult redacts what a tool that has run answered. An undo that would change is dropped, since it would put back something else.
func (src LocalSource) redactResult(r *pluginsdk.ToolResult) *pluginsdk.ToolResult {
	out := *r
	out.Target, out.TargetKind, out.Summary = src.clean(r.Target), pluginsdk.TargetKind(src.clean(string(r.TargetKind))), src.clean(r.Summary)
	out.Warnings = src.redactAll(r.Warnings)
	out.Before, out.After, out.Output = src.redactJSON(r.Before), src.redactJSON(r.After), src.redactJSON(r.Output)
	if r.Undo != nil {
		changed := false
		src.redactValue(jsonParams(r.Undo.Params), &changed)
		if changed || src.clean(r.Undo.Tool) != r.Undo.Tool {
			out.Undo = nil
			out.Warnings = append(out.Warnings, undoDroppedForSecret)
		} else {
			// The rest of an undo is for whoever asks for it to fill in.
			out.Undo = &pluginsdk.ToolRequest{Tool: r.Undo.Tool, Params: r.Undo.Params}
		}
	}
	return &out
}

// jsonParams is params with the types JSON has, so that a list of strings is looked through like any other.
func jsonParams(params map[string]any) any {
	data, err := json.Marshal(params)
	if err != nil {
		return params
	}
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return params
	}
	return v
}

// redactEvent redacts a trigger event. Its target and fingerprint say which thing it is about, so an event that holds a credential there is refused.
func (src LocalSource) redactEvent(ev pluginsdk.TriggerEvent) (pluginsdk.TriggerEvent, error) {
	for _, s := range []string{string(ev.Target.Kind), ev.Target.Namespace, ev.Target.Name, ev.Fingerprint} {
		if src.clean(s) != s {
			return ev, errors.New("its target or fingerprint holds a credential from the pipeline's settings")
		}
	}
	ev.Detail = src.clean(ev.Detail)
	ev.Facts = maps.Clone(ev.Facts)
	for k, v := range ev.Facts {
		if s, ok := v.(string); ok {
			ev.Facts[k] = src.clean(s)
		}
	}
	return ev, nil
}

// withRedactors returns sources with what each one's credentials are worked out once.
func withRedactors(sources []LocalSource) []LocalSource {
	out := make([]LocalSource, len(sources))
	for i, src := range sources {
		src.redact = Redactor(src)
		out[i] = src
	}
	return out
}
