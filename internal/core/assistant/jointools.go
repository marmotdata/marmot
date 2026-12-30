package assistant

import (
	"context"
	"slices"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
)

// ToolSet is ExtraTools with a name, which leads the refs of its actions once joined with others. The name is stored with every action, so keep it as it is.
type ToolSet struct {
	Name  string
	Tools ExtraTools
}

// JoinTools offers several sets of tools as one. A tool named by two sets is the first's, and an action goes back to the set that asked for it by its ref, which becomes name:ref. A set may be added or taken away later: the actions of one that is gone can no longer be decided. It panics on a name that is empty, repeated or has a colon.
func JoinTools(sets ...ToolSet) ExtraTools {
	seen := map[string]bool{}
	for _, set := range sets {
		if set.Name == "" || set.Tools == nil || strings.Contains(set.Name, ":") || seen[set.Name] {
			panic("assistant: a tool set needs tools and a name of its own without a colon, got " + set.Name)
		}
		seen[set.Name] = true
	}
	return joinedTools(slices.Clone(sets))
}

type joinedTools []ToolSet

func (j joinedTools) Defs(ctx context.Context, c Caller) []llm.ToolDef {
	var out []llm.ToolDef
	seen := map[string]bool{}
	for _, set := range j {
		for _, def := range set.Tools.Defs(ctx, c) {
			if seen[def.Name] {
				log.Warn().Str("tool", def.Name).Str("set", set.Name).Msg("Left out a tool whose name another set already uses")
				continue
			}
			seen[def.Name] = true
			out = append(out, def)
		}
	}
	return out
}

func (j joinedTools) Call(ctx context.Context, c Caller, turnID string, call llm.ToolCall) (modelconn.Result, *Action) {
	for _, set := range j {
		if slices.ContainsFunc(set.Tools.Defs(ctx, c), func(d llm.ToolDef) bool { return d.Name == call.Name }) {
			r, a := set.Tools.Call(ctx, c, turnID, call)
			return r, set.own(a)
		}
	}
	return toolResult(call, "", told("this tool is not available to you now"), true, byMarmot), nil
}

// Meant is the call the first set that knows one for the message would have made.
func (j joinedTools) Meant(ctx context.Context, c Caller, text string) (llm.ToolCall, bool) {
	for _, set := range j {
		if m, ok := set.Tools.(Meaner); ok {
			if call, ok := m.Meant(ctx, c, text); ok {
				return call, true
			}
		}
	}
	return llm.ToolCall{}, false
}

// own is an action of the set's under its joined ref.
func (t ToolSet) own(a *Action) *Action {
	if a == nil || a.Ref == "" {
		return a
	}
	out := *a
	out.Ref = t.Name + ":" + a.Ref
	return &out
}

// of finds the set a joined ref belongs to and the ref it has there.
func (j joinedTools) of(ref string) (ToolSet, string, bool) {
	name, own, ok := strings.Cut(ref, ":")
	i := slices.IndexFunc(j, func(t ToolSet) bool { return t.Name == name })
	if !ok || i < 0 {
		return ToolSet{}, "", false
	}
	return j[i], own, true
}

func (j joinedTools) Decide(ctx context.Context, c Caller, ref string, d Decision) (*ActionState, error) {
	set, own, ok := j.of(ref)
	if !ok {
		return nil, ErrUnavailable
	}
	return set.Tools.Decide(ctx, c, own, d)
}

func (j joinedTools) Undo(ctx context.Context, c Caller, ref string) (*Action, error) {
	set, own, ok := j.of(ref)
	if !ok {
		return nil, ErrUnavailable
	}
	a, err := set.Tools.Undo(ctx, c, own)
	return set.own(a), err
}

func (j joinedTools) State(ctx context.Context, c Caller, refs []string) map[string]*ActionState {
	out := map[string]*ActionState{}
	for _, set := range j {
		var own []string
		for _, ref := range refs {
			if s, r, ok := j.of(ref); ok && s.Name == set.Name {
				own = append(own, r)
			}
		}
		if len(own) == 0 {
			continue
		}
		for ref, st := range set.Tools.State(ctx, c, own) {
			out[set.Name+":"+ref] = st
		}
	}
	return out
}
