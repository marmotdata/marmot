package tasks

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

const (
	// maxBindings bounds the actions one task may be bound to.
	maxBindings = 20
	// maxNarrowValues bounds the values one parameter may be narrowed to.
	maxNarrowValues = 50
)

var actionNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// servedAction is one action as the runner reports it now: its manifest entry, the manifest's digest and what the runner's policy says about it.
type servedAction struct {
	spec   pluginsdk.ToolSpec
	digest string
	policy pluginserve.ToolSummary
}

// lookupServed finds an action to run in what the source's runner reports. The report is informative, and the runner enforces its own policy whatever it says, but Marmot refuses early anything the report already rules out.
func (s *Service) lookupServed(ctx context.Context, source, action string) (*servedAction, error) {
	if s.triggers == nil {
		return nil, ErrActionsUnavailable
	}
	served, _, err := s.triggers.ServedTools(ctx, source)
	if errors.Is(err, pluginserve.ErrNotConnected) {
		return nil, s.notServed(ctx, source)
	}
	if err != nil {
		return nil, fmt.Errorf("%w %q serves: %w", errReportUnknown, source, err)
	}
	return pickServed(served, source, action)
}

// errReportUnknown is a runner's report that could not be read, which says nothing about what it serves.
var errReportUnknown = errors.New("reading the actions source")

// notServed says why nothing serves a source's tools, as far as that can be told.
func (s *Service) notServed(ctx context.Context, source string) error {
	if s.starting != nil {
		on, starting, err := s.starting(ctx, source)
		if err != nil {
			return fmt.Errorf("%w %q serves: %w", errReportUnknown, source, err)
		}
		if on {
			cause := pipelinetools.CauseNotRunning
			if starting {
				cause = pipelinetools.CauseStarting
			}
			return &notServedError{&pipelinetools.Why{Cause: cause, Pipeline: source}}
		}
	}
	why, err := pipelinetools.Explain(ctx, s.store.db, pipelinetools.Asked{Pipeline: source, Eligible: func(ctx context.Context, _ string) error {
		if s.pipelines == nil {
			return nil
		}
		schedule, err := s.pipelines.GetScheduleByName(ctx, source)
		if errors.Is(err, runs.ErrScheduleNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		_, _, err = pipelinetools.Eligible(schedule)
		return err
	}})
	if err != nil {
		return fmt.Errorf("%w %q serves: %w", errReportUnknown, source, err)
	}
	return &notServedError{why}
}

// notServedError is a source nothing serves now.
type notServedError struct{ why *pipelinetools.Why }

func (e *notServedError) Error() string { return strings.TrimSuffix(e.why.Error(), ".") }

func (e *notServedError) Unwrap() error { return e.why }

// pickServed finds an action in a report, or says why it cannot be used.
func pickServed(served *pluginserve.ServedTools, source, action string) (*servedAction, error) {
	if served.ManifestDigest == "" || len(served.Manifest) == 0 {
		return nil, fmt.Errorf("the runner for source %q reported no action manifest", source)
	}
	// The report was checked at enrolment, but it is read back from the database, so the digest is checked again before anything relies on it.
	if pluginsdk.ManifestDigest(served.Manifest) != served.ManifestDigest {
		return nil, fmt.Errorf("the action manifest reported for source %q does not match its digest", source)
	}
	i := slices.IndexFunc(served.Manifest, func(a pluginsdk.ToolSpec) bool { return a.Name == action })
	if i < 0 {
		return nil, fmt.Errorf("source %q has no action %q", source, action)
	}
	if !served.Policy.ToolsAllowed {
		return nil, fmt.Errorf("the runner for source %q does not allow actions", source)
	}
	j := slices.IndexFunc(served.Policy.Tools, func(a pluginserve.ToolSummary) bool { return a.Name == action })
	if j < 0 {
		return nil, fmt.Errorf("the runner's policy for source %q does not allow %s", source, action)
	}
	spec := served.Manifest[i]
	policy := served.Policy.Tools[j]
	if policy.Read != spec.ReadOnly() {
		return nil, fmt.Errorf("the runner's policy and manifest disagree on whether %s only reads", action)
	}
	return &servedAction{spec: spec, digest: served.ManifestDigest, policy: policy}, nil
}

// checkBindings validates a task's bindings against what their sources offer now, switched on or not, and fills in what the manifest says. Nothing is bound that the runner rules out, and no narrowing is wider than the manifest.
func (s *Service) checkBindings(ctx context.Context, actor Actor, in []ActionBinding) ([]ActionBinding, error) {
	if len(in) == 0 {
		return []ActionBinding{}, nil
	}
	if len(in) > maxBindings {
		return nil, invalid("actions", fmt.Sprintf("must have at most %d entries", maxBindings))
	}
	if s.triggers == nil || s.actions == nil {
		return nil, invalid("actions", ErrActionsUnavailable.Error())
	}
	out := make([]ActionBinding, 0, len(in))
	for i, b := range in {
		field := fmt.Sprintf("actions[%d]", i)
		b.Source = strings.TrimSpace(b.Source)
		b.Action = strings.TrimSpace(b.Action)
		if err := checkText(field+".source", b.Source, 1, 255, false); err != nil {
			return nil, err
		}
		if !actionNamePattern.MatchString(b.Action) {
			return nil, invalid(field+".action", "is not an action name")
		}
		if slices.ContainsFunc(out, func(o ActionBinding) bool { return o.Source == b.Source && o.Action == b.Action }) {
			return nil, invalid(field, "binds the same action twice")
		}
		sa, err := s.lookupOffered(ctx, b.Source, b.Action)
		var nobody *notServedError
		if errors.As(err, &nobody) {
			err = &notServedError{nobody.why.For(actor.Principal)}
		}
		if err != nil {
			return nil, invalid(field, err.Error())
		}
		spec := sa.spec
		b.Risk, b.Reversibility, b.Title, b.ManifestDigest = int(spec.Risk), string(spec.Reversibility), spec.Title, sa.digest
		if spec.ReadOnly() {
			if b.Approvals != 0 {
				return nil, invalid(field+".approvals", "a read needs no approval")
			}
			if len(b.Approvers) != 0 {
				return nil, invalid(field+".approvers", "a read needs no approvers")
			}
			b.Approvers = []ApproverRef{}
		} else {
			if b.Approvers, err = normaliseApprovers(field+".approvers", b.Approvers); err != nil {
				return nil, err
			}
			least := minApprovals(int(spec.Risk), string(spec.Reversibility), sa.policy.Approvals)
			if b.Approvals == 0 && least > 0 {
				// Zero is "no approval" only where that is allowed; anywhere else it means the least the write needs, as it always has.
				b.Approvals = least
			}
			if b.Approvals < least {
				return nil, invalid(field+".approvals", fmt.Sprintf("must be at least %d for %s", least, b.Action))
			}
			if b.Approvals > maxApprovals {
				return nil, invalid(field+".approvals", fmt.Sprintf("must be at most %d", maxApprovals))
			}
		}
		if b.Params, err = checkNarrowing(field+".params", spec, b.Params); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Source != out[j].Source {
			return out[i].Source < out[j].Source
		}
		return out[i].Action < out[j].Action
	})
	return out, nil
}

// checkNarrowing checks that every narrowing names a parameter of the action and allows only values the manifest allows.
func checkNarrowing(field string, spec pluginsdk.ToolSpec, in map[string]ParamNarrowing) (map[string]ParamNarrowing, error) {
	out := map[string]ParamNarrowing{}
	for name, n := range in {
		f := field + "." + name
		i := slices.IndexFunc(spec.Params, func(p pluginsdk.ToolParam) bool { return p.Name == name })
		if i < 0 {
			return nil, invalid(f, "is not a parameter of "+spec.Name)
		}
		p := spec.Params[i]
		if len(n.Values) == 0 && n.Min == nil && n.Max == nil {
			continue
		}
		if len(n.Values) > maxNarrowValues {
			return nil, invalid(f+".values", fmt.Sprintf("must have at most %d entries", maxNarrowValues))
		}
		if (n.Min != nil || n.Max != nil) && p.Type != pluginsdk.ParamInt {
			return nil, invalid(f, "min and max apply to whole numbers only")
		}
		var values []string
		for _, raw := range n.Values {
			v, err := paramValue(p, raw)
			if err != nil {
				return nil, invalid(f+".values", err.Error())
			}
			// The manifest's own check, so a value is never wider than it.
			if err := checkOneParam(spec, p, v); err != nil {
				return nil, invalid(f+".values", fmt.Sprintf("%q: %v", raw, err))
			}
			if !slices.Contains(values, raw) {
				values = append(values, raw)
			}
		}
		if p.Type == pluginsdk.ParamInt {
			if n.Min != nil && (*n.Min < p.Min || *n.Min > p.Max) {
				return nil, invalid(f+".min", fmt.Sprintf("must be between %d and %d", p.Min, p.Max))
			}
			if n.Max != nil && (*n.Max < p.Min || *n.Max > p.Max) {
				return nil, invalid(f+".max", fmt.Sprintf("must be between %d and %d", p.Min, p.Max))
			}
			if n.Min != nil && n.Max != nil && *n.Min > *n.Max {
				return nil, invalid(f, "min is above max")
			}
		}
		out[name] = ParamNarrowing{Values: values, Min: n.Min, Max: n.Max}
	}
	return out, nil
}

// paramValue reads a narrowing value as the parameter's type.
func paramValue(p pluginsdk.ToolParam, raw string) (any, error) {
	switch p.Type {
	case pluginsdk.ParamInt:
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%q is not a whole number", raw)
		}
		return n, nil
	case pluginsdk.ParamBool:
		switch raw {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
		return nil, fmt.Errorf("%q is not true or false", raw)
	default:
		return raw, nil
	}
}

// checkOneParam runs the SDK's parameter check on one value alone.
func checkOneParam(spec pluginsdk.ToolSpec, p pluginsdk.ToolParam, v any) error {
	p.Required = false
	return pluginsdk.ValidateParams(pluginsdk.ToolSpec{Name: spec.Name, Params: []pluginsdk.ToolParam{p}}, map[string]any{p.Name: v})
}

// paramString is a parameter value as a narrowing lists it.
func paramString(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case bool:
		return strconv.FormatBool(x), true
	case int64:
		return strconv.FormatInt(x, 10), true
	case int:
		return strconv.Itoa(x), true
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10), true
		}
	}
	return "", false
}

// checkCallParams checks parameters the model gave against the manifest and the binding, and returns them normalised. A narrowed parameter must be given: left out, the plugin's default would apply, and nobody checked that default against the narrowing.
func checkCallParams(spec pluginsdk.ToolSpec, b ActionBinding, params map[string]any) (map[string]any, error) {
	norm := make(map[string]any, len(params))
	for k, v := range params {
		if f, ok := v.(float64); ok && f == float64(int64(f)) {
			v = int64(f)
		}
		if n, ok := v.(int); ok {
			v = int64(n)
		}
		norm[k] = v
	}
	if err := pluginsdk.ValidateParams(spec, norm); err != nil {
		return nil, err
	}
	return norm, withinBinding(b, norm)
}

// withinBinding checks parameters, whole numbers as int64, against what the binding narrows them to.
func withinBinding(b ActionBinding, params map[string]any) error {
	for name, n := range b.Params {
		v, ok := params[name]
		if !ok {
			return fmt.Errorf("%s must be given: this task's binding narrows it", name)
		}
		str, _ := paramString(v)
		if len(n.Values) > 0 && !slices.Contains(n.Values, str) {
			return fmt.Errorf("%s must be one of %s for this task", name, strings.Join(n.Values, ", "))
		}
		if n.Min != nil || n.Max != nil {
			i, ok := v.(int64)
			if !ok {
				return fmt.Errorf("%s must be a whole number", name)
			}
			if n.Min != nil && i < *n.Min {
				return fmt.Errorf("%s must be at least %d for this task", name, *n.Min)
			}
			if n.Max != nil && i > *n.Max {
				return fmt.Errorf("%s must be at most %d for this task", name, *n.Max)
			}
		}
	}
	return nil
}

// checkParamsTarget refuses parameters that do not name the alert's target. Before anything is planned the action's own parameters must say the same object: name, and namespace and kind where the action takes them. An action whose parameters cannot name an object cannot be held to a target, so it is refused rather than trusted.
func checkParamsTarget(spec pluginsdk.ToolSpec, params map[string]any, target *agent.AlertTarget) error {
	has := func(name string) bool {
		return slices.ContainsFunc(spec.Params, func(p pluginsdk.ToolParam) bool { return p.Name == name })
	}
	str := func(name string) string { s, _ := params[name].(string); return s }
	if !has("name") {
		return fmt.Errorf("%s does not name the object it acts on, so it cannot be held to the alert's target", spec.Name)
	}
	if str("name") != target.Name {
		return fmt.Errorf("this run was started by an alert about %s and may act only on it", describeTarget(target))
	}
	if has("namespace") && str("namespace") != target.Namespace {
		return fmt.Errorf("this run was started by an alert about %s and may act only on it", describeTarget(target))
	}
	if has("kind") {
		if k := str("kind"); k != "" && k != kindName(target.Kind) {
			return fmt.Errorf("this run was started by an alert about %s and may act only on it", describeTarget(target))
		}
	}
	return nil
}

// checkPlanTarget refuses a plan for any object but the alert's, whatever the parameters said: the runner names what it would change, and that is the last word on it.
func checkPlanTarget(plan *actions.Plan, target *agent.AlertTarget) error {
	if plan.TargetKind == "" || plan.TargetKind != target.Kind {
		return fmt.Errorf("the plan acts on a %s, not the alert's %s", plan.TargetKind, target.Kind)
	}
	parts := strings.Split(plan.Target, "/")
	if len(parts) == 0 || parts[len(parts)-1] != target.Name {
		return fmt.Errorf("the plan acts on %s, not the alert's %s", plan.Target, describeTarget(target))
	}
	if target.Namespace != "" && (len(parts) < 2 || parts[len(parts)-2] != target.Namespace) {
		return fmt.Errorf("the plan acts on %s, not the alert's %s", plan.Target, describeTarget(target))
	}
	return nil
}

// kindName is the last part of a target kind: deployment for kubernetes/deployment.
func kindName(kind string) string {
	if i := strings.LastIndex(kind, "/"); i >= 0 {
		return kind[i+1:]
	}
	return kind
}

// describeTarget names an object in a line people and models read, unless its name is more than a name or holds an email address.
func describeTarget(t *agent.AlertTarget) string {
	if !namesOnly(t) || sensitivity.HoldsAddress(t) {
		return "something whose name is not shown"
	}
	if t.Namespace != "" {
		return fmt.Sprintf("%s %s/%s", kindName(t.Kind), t.Namespace, t.Name)
	}
	return fmt.Sprintf("%s %s", kindName(t.Kind), t.Name)
}

// targetKey is the key cooldown and the circuit breaker work per target on.
func targetKey(t *agent.AlertTarget) string {
	if t == nil {
		return ""
	}
	return t.Kind + "|" + t.Namespace + "|" + t.Name
}

// toolFor describes a binding to the model, with the narrowing folded into each parameter so the model is only offered what may be used.
func toolFor(b ActionBinding, spec pluginsdk.ToolSpec) agent.ActionTool {
	t := agent.ActionTool{
		Source: b.Source, Action: b.Action, Title: spec.Title, Description: spec.Description,
		Risk: int(spec.Risk), Approvals: b.Approvals, Reversible: spec.Reversibility == pluginsdk.ReversibilityReversible,
	}
	for _, p := range spec.Params {
		tp := agent.ToolParam{Name: p.Name, Type: string(p.Type), Description: p.Description, Required: p.Required, Values: p.Enum}
		if p.Type == pluginsdk.ParamInt {
			lo, hi := p.Min, p.Max
			tp.Min, tp.Max = &lo, &hi
		}
		if n, ok := b.Params[p.Name]; ok {
			tp.Required = true
			if len(n.Values) > 0 {
				tp.Values = n.Values
			}
			if n.Min != nil {
				lo := max(*n.Min, *tp.Min)
				tp.Min = &lo
			}
			if n.Max != nil {
				hi := min(*n.Max, *tp.Max)
				tp.Max = &hi
			}
		}
		t.Params = append(t.Params, tp)
	}
	return t
}

func reachOf(bindings []ActionBinding) Reach {
	r := Reach{On: []string{}}
	for _, b := range bindings {
		if b.Risk > 0 {
			r.Acts = true
		} else {
			r.Observes = true
		}
		if !slices.Contains(r.On, b.Source) {
			r.On = append(r.On, b.Source)
		}
	}
	sort.Strings(r.On)
	return r
}

// SourceActions is what a source has for a task to name: what its runner reports and, for a pipeline Marmot's own runner serves or could, what is switched off. It is informative: the runner enforces its own policy whatever it says.
type SourceActions struct {
	Source string `json:"source"`
	// Connected is whether the runner is connected to Marmot now.
	Connected bool           `json:"connected"`
	Report    *ServedActions `json:"report"`
} // @name TaskSourceActions

// ServedActions is what a source has with, for each tool and trigger, whether it is switched on.
type ServedActions struct {
	Manifest       []ActionSpec              `json:"manifest,omitempty"`
	ManifestDigest string                    `json:"manifest_digest,omitempty"`
	Triggers       []TriggerSpec             `json:"triggers,omitempty"`
	TriggersDigest string                    `json:"triggers_digest,omitempty"`
	Policy         pluginserve.PolicySummary `json:"policy"`
} // @name TaskServedActions

// ActionSpec is one tool of a manifest.
type ActionSpec struct {
	pluginsdk.ToolSpec
	// SwitchedOn is false while the tool is switched off for the pipeline. A task may still name it, and waits until someone switches it on.
	SwitchedOn bool `json:"switched_on"`
	// Allowed is false when the runner's policy leaves the tool out, so no task may name it.
	Allowed bool `json:"allowed"`
	// Approvals is the fewest approvals a task may ask for, none for a tool that only reads and for a change that may run without one.
	Approvals int `json:"approvals"`
} // @name TaskActionSpec

// TriggerSpec is one trigger of a manifest.
type TriggerSpec struct {
	pluginsdk.TriggerSpec
	// SwitchedOn is false while the trigger is switched off for the pipeline.
	SwitchedOn bool `json:"switched_on"`
	// Allowed is false when the runner's policy leaves the trigger out.
	Allowed bool `json:"allowed"`
} // @name TaskTriggerSpec

// SourceActions returns what source has for a task to name.
func (s *Service) SourceActions(ctx context.Context, source string) (*SourceActions, error) {
	if s.triggers == nil {
		return nil, ErrActionsUnavailable
	}
	o, err := s.offered(ctx, source)
	if err != nil {
		return nil, err
	}
	served := &ServedActions{ManifestDigest: o.served.ManifestDigest, TriggersDigest: o.served.TriggersDigest, Policy: o.served.Policy}
	for _, t := range o.served.Manifest {
		spec := ActionSpec{ToolSpec: t, SwitchedOn: o.on(SwitchTool, t.Name)}
		if sa, err := pickServed(o.served, source, t.Name); err == nil {
			spec.Allowed = true
			if !t.ReadOnly() {
				spec.Approvals = minApprovals(int(t.Risk), string(t.Reversibility), sa.policy.Approvals)
			}
		}
		served.Manifest = append(served.Manifest, spec)
	}
	for _, t := range o.served.Triggers {
		served.Triggers = append(served.Triggers, TriggerSpec{TriggerSpec: t, SwitchedOn: o.on(SwitchTrigger, t.Name), Allowed: policyTrigger(o.served, t.Name) != nil})
	}
	return &SourceActions{Source: source, Connected: o.connected, Report: served}, nil
}
