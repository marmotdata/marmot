package tasks

import (
	"context"
	"errors"
	"maps"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// What a run is told of the event that started it. An event from a plugin, a pipeline or the catalog says what happened to which thing, and may carry words others wrote: a message, a title, a pipeline's error. Those words must not decide a change nobody is asked about. So a run that may change something without asking is told the event without them, and one whose changes all wait for a person is told everything.

const (
	// maxToldName bounds a name, state or code, and maxToldLink an MRN or a web address.
	maxToldName = 128
	maxToldLink = 300
)

// saysNoMore reports whether s can be a name, a state or a code and not a sentence: printable, short and in one piece.
func saysNoMore(s string, limit int) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= limit && !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsGraphic(r) })
}

// isLink reports whether s is a web address that says no more than where something is.
func isLink(s string) bool {
	if !saysNoMore(s, maxToldLink) {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}

// bare is the event without the text others wrote in it, and whether there was any. Its source and trigger are named by an administrator and the plugin.
func (e *AlertEvent) bare() (*AlertEvent, bool) {
	out := *e
	out.Detail, out.Labels, out.Payload, out.PayloadCut = "", nil, "", false
	left := e.Detail != "" || len(e.Labels) > 0 || e.Payload != ""
	if t := e.Target; t != nil && !namesOnly(t) {
		out.Target, left = nil, true
	}
	out.Facts = nil
	for k, v := range e.Facts {
		if !plainFact(v) {
			left = true
			continue
		}
		if out.Facts == nil {
			out.Facts = map[string]any{}
		}
		out.Facts[k] = v
	}
	return &out, left
}

// plainFact reports whether a fact is a name, a state, a link, a number or a yes or no, and not a sentence.
func plainFact(v any) bool {
	switch v := v.(type) {
	case string:
		return saysNoMore(v, maxToldName) || isLink(v)
	case bool, int, int32, int64, uint64, float64:
		return true
	}
	return false
}

// doubtful are the parts of the event's target and facts that others may have written, or that hold an email address, which is one word and still somebody's. See agent.AlertContext.
func (e *AlertEvent) doubtful() (facts, target []string) {
	if t := e.Target; t != nil {
		for _, part := range [][2]string{{"kind", t.Kind}, {"namespace", t.Namespace}, {"name", t.Name}} {
			if !saysNoMore(part[1], maxToldName) || sensitivity.HoldsAddress(part[1]) {
				target = append(target, part[0])
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(e.Facts)) {
		if v := e.Facts[k]; !saysNoMore(k, maxToldName) || !plainFact(v) || sensitivity.HoldsAddress([]any{k, v}) {
			facts = append(facts, k)
		}
	}
	return facts, target
}

func namesOnly(t *agent.AlertTarget) bool {
	return saysNoMore(t.Kind, maxToldName) && saysNoMore(t.Namespace, maxToldName) && saysNoMore(t.Name, maxToldName)
}

// bare is the event without the text others wrote in it, and whether there was any. What changed about an asset is in Marmot's own words, and why a pipeline failed is not.
func (e CatalogEvent) bare() (CatalogEvent, bool) {
	left := false
	drop := func(s *string, limit int) {
		if !saysNoMore(*s, limit) {
			*s, left = "", true
		}
	}
	drop(&e.MRN, maxToldLink)
	drop(&e.SourceMRN, maxToldLink)
	drop(&e.Name, maxToldName)
	drop(&e.Pipeline, maxToldName)
	if e.Detail != "" && isPipelineEvent(e.Type) {
		e.Detail, left = "", true
	}
	return e, left
}

func isPipelineEvent(event string) bool {
	return event == EventIngestionFinished || strings.HasPrefix(event, "ingestion.")
}

// bare is d without the text others wrote in its events, and whether there was any.
func (d *triggerDetail) bare() (*triggerDetail, bool) {
	out, left := *d, false
	out.Events, out.Alerts, out.Alert = make([]CatalogEvent, 0, len(d.Events)), nil, nil
	for _, e := range d.Events {
		b, had := e.bare()
		out.Events, left = append(out.Events, b), left || had
	}
	for _, a := range d.Alerts {
		if a == nil {
			continue
		}
		b, had := a.bare()
		out.Alerts, left = append(out.Alerts, b), left || had
	}
	return &out, left
}

// any reports whether anything started the run other than its schedule or a person.
func (d *triggerDetail) any() bool {
	return d != nil && len(d.Events)+len(d.Alerts)+d.Dropped > 0
}

// mayActUnasked reports whether a run of t could change something with nobody asked. A tool it cannot find out about counts when the task asks for no approval of it.
func (s *Service) mayActUnasked(ctx context.Context, t *Task) (bool, error) {
	if s.actions == nil {
		return false, nil
	}
	for _, b := range t.Actions {
		if b.Risk <= 0 || b.Approvals > 0 {
			continue
		}
		sa, err := s.lookupServed(ctx, b.Source, b.Action)
		if errors.Is(err, errReportUnknown) {
			return false, err
		}
		if err != nil || approvalsNeeded(sa, b) == 0 {
			return true, nil
		}
	}
	return false, nil
}

// tell decides what the run is told of visible, what started it, and whether text in it makes every change wait. withheld is whether some was left out.
func (g *governed) tell(ctx context.Context, t *Task, visible *triggerDetail) (told *triggerDetail, withheld bool, err error) {
	if visible == nil {
		return nil, false, nil
	}
	bare, had := visible.bare()
	if !had || g.mustWait() != "" {
		return visible, false, nil
	}
	unasked, err := g.svc.mayActUnasked(ctx, t)
	if err != nil {
		return nil, false, err
	}
	if unasked {
		return bare, true, nil
	}
	// Should the task's tools or their policy change while it runs, it has still read this
	g.outsideText = true
	return visible, false, nil
}
