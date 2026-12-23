package pluginserve

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"gopkg.in/yaml.v3"
)

// DefaultLocalPolicy is the policy file Marmot writes for the local runner when there is none.
const DefaultLocalPolicy = `# What the local runner may do. The local runner is the process Marmot starts to run plugin tools.
# Marmot wrote this file once and never changes it. Edit it to narrow what runs; a change is picked
# up within seconds. A mistake here stops every tool until it is fixed.
#
# Which tools are on is chosen on each pipeline in Marmot. Nothing here switches a tool on.

approvals:
  trust: marmot        # approvals are given in Marmot and signed by it
  max_age: 15m         # how long an approval lasts, at most 1h
  sole_admin: true     # a tool of the highest risk needs two people. With true, one admin is
                       # enough when nobody else in Marmot may approve it. Remove it to always need two
  standing: true       # with true, somebody can approve one tool on one target until a date, and Marmot
                       # then runs it there without asking. Never a tool of the highest risk, one that
                       # cannot be undone or one that needs two people. Remove it to be asked every time

defaults:
  approvals: 1         # people who must approve each change, 0 to 2
                       # 0 only ever applies to a risk 1 tool that can be undone: a tool that
                       # cannot be undone or has the highest risk always asks

# Never run these, whatever is switched on in Marmot, as pipeline/tool. * matches anything.
deny: []
#  - "*/delete_*"
#  - "prod-cluster/*"

# Narrower rules for one pipeline's tools, by pipeline name.
sources: {}
#  prod-cluster:
#    tools:
#      scale:
#        approvals: 2
#        params:
#          replicas: {min: 1, max: 10}
`

// DefaultTier3Approvals is how many people must approve a tool of the highest risk unless the caller says otherwise.
const DefaultTier3Approvals = 2

// ErrLocalPolicy is wrapped by every fault in the local runner's policy file, which only its operator can fix.
var ErrLocalPolicy = errors.New("the local runner's policy file needs fixing")

// LocalPolicy is the local runner's policy file. It is smaller than Policy because Marmot already says which tools are on: the file sets defaults, refuses tools and narrows single ones. On the server's own machine it guards against mistakes and against what a model asks for, not against a server someone else controls, nor against a core plugin that has been taken over: those run unsandboxed as Marmot's own user, who can replace this file.
type LocalPolicy struct {
	Approvals *ApprovalsPolicy `yaml:"approvals"`
	Defaults  struct {
		Approvals *int `yaml:"approvals"`
	} `yaml:"defaults"`
	Deny    []string                     `yaml:"deny"`
	Sources map[string]LocalSourcePolicy `yaml:"sources"`
	name    string
}

// LocalSourcePolicy narrows one pipeline. Its fields mean what they do in SourcePolicy.
type LocalSourcePolicy struct {
	Actors   []string              `yaml:"actors"`
	Origins  []string              `yaml:"origins"`
	Manifest string                `yaml:"manifest"`
	Tools    map[string]ToolPolicy `yaml:"tools"`
}

// LocalPolicySource is one pipeline with what Marmot has switched on for it and what its plugin offers.
type LocalPolicySource struct {
	Name string
	// FormerNames are the other names the pipeline has had since its tools were switched on. The file's rules for every one of them apply, so renaming a pipeline loosens nothing.
	FormerNames []string
	Tools       []string
	Triggers    map[string]TriggerPolicy
	Specs       []pluginsdk.ToolSpec
}

// LoadLocalPolicy reads the local runner's policy file, refusing keys it does not know.
func LoadLocalPolicy(path string) (*LocalPolicy, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: a path Marmot chose
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrLocalPolicy, err)
	}
	lp := &LocalPolicy{name: filepath.Base(path)}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(lp); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: %v", ErrLocalPolicy, err)
	}
	if lp.Approvals == nil {
		lp.Approvals = &ApprovalsPolicy{Trust: ApprovalTrustMarmot}
	}
	if n := lp.Defaults.Approvals; n != nil && (*n < 0 || *n > maxRequiredApprovals) {
		return nil, fmt.Errorf("%w: defaults: approvals must be 0, 1 or 2", ErrLocalPolicy)
	}
	for _, d := range lp.Deny {
		if source, tool, ok := strings.Cut(d, "/"); !ok || source == "" || tool == "" {
			return nil, fmt.Errorf("%w: deny: %q must be pipeline/tool, where * matches anything", ErrLocalPolicy, d)
		}
	}
	return lp, nil
}

// Effective is the policy the local runner enforces: the tools and triggers Marmot switched on, less what the file denies, each with its approvals. tier3 is how many people a tool of the highest risk needs. Queries are always off, since the local runner is only for tools.
//
// A tool that cannot be undone or has the highest risk always needs approval: a file that says fewer is refused, so editing it can never take the approval away.
func (lp *LocalPolicy) Effective(tier3 int, sources []LocalPolicySource) (*Policy, error) {
	if tier3 < 1 || tier3 > maxRequiredApprovals {
		return nil, fmt.Errorf("tools of the highest risk need 1 or 2 approvals, not %d", tier3)
	}
	off := false
	approvals := *lp.Approvals
	p := Policy{Approvals: &approvals, Sources: map[string]SourcePolicy{}}
	for _, src := range sources {
		own := lp.Sources[src.Name]
		for name := range own.Tools {
			if !slices.ContainsFunc(src.Specs, func(s pluginsdk.ToolSpec) bool { return s.Name == name }) {
				return nil, fmt.Errorf("%w: source %q: tool %q is not one its plugin has", ErrLocalPolicy, src.Name, name)
			}
		}
		sp := SourcePolicy{Query: &off, Actors: own.Actors, Origins: own.Origins, Manifest: own.Manifest, Tools: map[string]ToolPolicy{}, Triggers: map[string]TriggerPolicy{}}
		for _, spec := range src.Specs {
			tp := own.Tools[spec.Name]
			if !spec.ReadOnly() {
				n, err := lp.approvalsFor(spec, tp, tier3)
				if err != nil {
					return nil, fmt.Errorf("%w: source %q: tool %q: %v", ErrLocalPolicy, src.Name, spec.Name, err)
				}
				tp.Approvals = &n
			}
			if slices.Contains(src.Tools, spec.Name) && !lp.denies(src, spec.Name) {
				sp.Tools[spec.Name] = tp
			}
		}
		for name, tp := range src.Triggers {
			if !lp.denies(src, name) {
				sp.Triggers[name] = tp
			}
		}
		for _, name := range src.FormerNames {
			if former := lp.former(name, src, tier3); former != nil {
				sp.Former = append(sp.Former, *former)
			}
		}
		p.Sources[src.Name] = sp
	}
	effective, err := NewPolicy(lp.name, p)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrLocalPolicy, err)
	}
	for _, src := range sources {
		if err := effective.CheckManifest(src.Name, src.Specs); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrLocalPolicy, err)
		}
	}
	return effective, nil
}

// approvalsFor is how many approvals a write needs: what the file says for the tool, else the file's default, never below what the tool itself calls for.
func (lp *LocalPolicy) approvalsFor(spec pluginsdk.ToolSpec, tp ToolPolicy, tier3 int) (int, error) {
	floor := 1
	switch {
	case spec.Risk > pluginsdk.RiskCostly:
		floor = tier3
	case spec.Risk == pluginsdk.RiskBounded && spec.Reversibility == pluginsdk.ReversibilityReversible:
		floor = 0
	}
	if tp.Approvals != nil {
		if *tp.Approvals < floor {
			return 0, fmt.Errorf("it is risk %d, %s, so it needs at least %d approvals, and the file says %d", spec.Risk, spec.Reversibility, floor, *tp.Approvals)
		}
		return *tp.Approvals, nil
	}
	n := 1
	if lp.Defaults.Approvals != nil {
		n = *lp.Defaults.Approvals
	}
	return max(n, floor), nil
}

func (lp *LocalPolicy) denies(src LocalPolicySource, tool string) bool {
	return matchesAny(lp.Deny, src.Name+"/"+tool) || slices.ContainsFunc(src.FormerNames, func(name string) bool { return matchesAny(lp.Deny, name+"/"+tool) })
}

// former is the file's rules for a name src had before, or nil. They may by now be meant for another pipeline with another plugin, so what does not fit this one's tools is left out or raised to what the tool calls for, rather than being a mistake in the file.
func (lp *LocalPolicy) former(name string, src LocalPolicySource, tier3 int) *SourcePolicy {
	own, ok := lp.Sources[name]
	if !ok || name == src.Name {
		return nil
	}
	sp := &SourcePolicy{Actors: own.Actors, Origins: own.Origins, Manifest: own.Manifest, Tools: map[string]ToolPolicy{}}
	for _, spec := range src.Specs {
		tp := own.Tools[spec.Name]
		if spec.ReadOnly() {
			tp.Approvals, tp.Approvers = nil, nil
		} else {
			n, err := lp.approvalsFor(spec, tp, tier3)
			if err != nil {
				tp.Approvals = nil
				n, _ = lp.approvalsFor(spec, tp, tier3)
			}
			tp.Approvals = &n
		}
		sp.Tools[spec.Name] = tp
	}
	return sp
}
