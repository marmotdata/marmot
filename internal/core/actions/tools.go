package actions

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// servedTool is one tool as the runner of its pipeline reported it.
type servedTool struct {
	spec      pluginsdk.ToolSpec
	digest    string
	policy    pluginserve.ToolSummary
	soleAdmin bool
	// standing is whether the runner takes an approval given in advance.
	standing bool
	// maxAge is the longest the runner lets an approval run.
	maxAge    time.Duration
	connected bool
}

// window is how long approvals are collected for: approvalWindow, or less when the runner's policy says so, with a little to spare so a runner whose clock is behind does not find it too long.
func (sa *servedTool) window() time.Duration {
	age := approvalWindow
	if sa.maxAge > 0 && sa.maxAge < age {
		age = sa.maxAge
	}
	return age - min(30*time.Second, age/10)
}

// report reads what the runner of a pipeline last said it serves and checks it, since it is read back from the database.
func (s *Service) report(ctx context.Context, pipeline string) (*pluginserve.ServedTools, bool, error) {
	if s.deps.Hub == nil {
		return nil, false, ErrUnavailable
	}
	var (
		served    *pluginserve.ServedTools
		connected bool
		err, why  error
	)
	pipelinetools.Started(ctx, func() (bool, string) {
		why = nil
		served, connected, err = s.deps.Hub.ServedTools(ctx, pipeline)
		if connected || err != nil && !errors.Is(err, pluginserve.ErrNotConnected) {
			return false, ""
		}
		away := s.notServed(ctx, pipeline)
		// Without an error this is what the runner before it served, which a call can't use until the new one is connected
		if err != nil {
			why = away
		}
		var r *Refusal
		if !errors.As(away, &r) || !r.Starting {
			return false, ""
		}
		return true, r.starts
	})
	if why != nil {
		return nil, false, why
	}
	if err != nil && !errors.Is(err, pluginserve.ErrNoToolsAllowed) {
		return nil, false, fmt.Errorf("reading the tools pipeline %q serves: %w", pipeline, err)
	}
	if why := pipelinetools.RunsNone(pipeline, served); why != nil {
		return nil, false, why
	}
	return served, connected, nil
}

// explain finds why a pipeline's tool, or without one any tool, cannot be used.
func (s *Service) explain(ctx context.Context, pipeline, tool string) (*pipelinetools.Why, error) {
	return pipelinetools.Explain(ctx, s.db, pipelinetools.Asked{Pipeline: pipeline, Tool: tool, Starting: s.deps.Starting, Eligible: func(ctx context.Context, id string) error {
		_, _, err := s.pipelineNow(ctx, id)
		if why := new(*pipelinetools.Why); errors.As(err, why) {
			return (*why).Err
		}
		return err
	}})
}

// mayReadSomething fails with a *pipelinetools.Why for a read that could see nothing: whatever it asks for, or in the repository it names. Beside no error, less is what it will see nothing of.
func (s *Service) mayReadSomething(ctx context.Context, p *Proposal) (less *pipelinetools.Why, err error) {
	if p.PipelineID == "" {
		return nil, nil
	}
	if s.deps.ReadGap != nil {
		gap, err := s.deps.ReadGap(ctx, p.PipelineID, p.Action)
		if err != nil {
			// The plugin still says it, only less well
			log.Warn().Err(err).Str("pipeline", p.Source).Msg("Could not read what a pipeline's tools may read")
		} else if gap != (plugin.ReadGap{}) {
			return nil, &pipelinetools.Why{Cause: pipelinetools.CauseEmptyList, Pipeline: p.Source, ID: p.PipelineID, Tool: p.Action, ReadGap: gap}
		}
	}
	if s.deps.MayConnect == nil {
		return nil, nil
	}
	less, err = s.deps.MayConnect(ctx, p.PipelineID, p.Action, p.Params)
	var refused *githubconnect.Error
	switch {
	case err == nil, errors.As(err, new(*pipelinetools.Why)):
		return less, err
	case errors.As(err, &refused):
		return nil, &Refusal{Message: "Nothing was read from pipeline " + fmt.Sprintf("%q", p.Source) + ": " + refused.Message + "."}
	}
	// The runner asks again for the call itself, and gets no token if it still fails
	log.Warn().Err(err).Str("pipeline", p.Source).Msg("Could not check a pipeline's connection")
	return nil, nil
}

// notServed says why nothing serves a pipeline's tools, as far as that can be told.
func (s *Service) notServed(ctx context.Context, pipeline string) error {
	why, err := s.explain(ctx, pipeline, "")
	if err != nil {
		return err
	}
	switch why.Cause {
	case pipelinetools.CauseStarting:
		return &Refusal{Starting: true, Message: why.Error(), starts: cmp.Or(why.Plugin, pipeline)}
	case pipelinetools.CauseNotRunning:
		return refused("%s", why.Error())
	}
	return why
}

func pick(served *pluginserve.ServedTools, connected bool, pipeline, tool string) (*servedTool, error) {
	i := slices.IndexFunc(served.Manifest, func(a pluginsdk.ToolSpec) bool { return a.Name == tool })
	if i < 0 {
		return nil, denied("Pipeline %q has no tool %q.", pipeline, tool)
	}
	j := slices.IndexFunc(served.Policy.Tools, func(a pluginserve.ToolSummary) bool { return a.Name == tool })
	if j < 0 {
		return nil, denied("The runner's policy for pipeline %q does not allow %s.", pipeline, tool)
	}
	spec, policy := served.Manifest[i], served.Policy.Tools[j]
	if policy.Read != spec.ReadOnly() {
		return nil, denied("The runner's policy and the plugin disagree on whether %s only reads.", tool)
	}
	if !spec.ReadOnly() && policy.Approvals > 0 && served.Policy.ApprovalTrust == "" {
		return nil, denied("The runner's policy for pipeline %q has no approvals section, so it refuses every change that needs one.", pipeline)
	}
	maxAge, err := time.ParseDuration(served.Policy.ApprovalMaxAge)
	if err != nil {
		maxAge = 0
	}
	return &servedTool{spec: spec, digest: served.ManifestDigest, policy: policy, soleAdmin: served.Policy.SoleAdmin, standing: served.Policy.Standing, maxAge: maxAge, connected: connected}, nil
}

func (s *Service) lookup(ctx context.Context, pipeline, tool string) (*servedTool, error) {
	served, connected, err := s.report(ctx, pipeline)
	if err != nil {
		return nil, err
	}
	return pick(served, connected, pipeline, tool)
}

// Tool is a tool a person or a model may ask for.
type Tool struct {
	Pipeline      string   `json:"pipeline"`
	Name          string   `json:"name"`
	Title         string   `json:"title"`
	Description   string   `json:"description"`
	Targets       []string `json:"targets"`
	ReadOnly      bool     `json:"read_only"`
	Risk          int      `json:"risk"`
	Reversibility string   `json:"reversibility"`
	// Approvals is how many people must approve it, before anything a task's rule adds. For a destructive tool one admin alone may do when nobody else can.
	Approvals int                   `json:"approvals"`
	Params    []pluginsdk.ToolParam `json:"params"`
	// Connected is whether the runner is connected now.
	Connected bool `json:"connected"`
}

func toolOf(pipeline string, sa *servedTool) Tool {
	t := Tool{
		Pipeline: pipeline, Name: sa.spec.Name, Title: cleanLine(sa.spec.Title, 200), Description: cleanText(sa.spec.Description, 4000),
		Targets: []string{}, ReadOnly: sa.spec.ReadOnly(), Risk: int(sa.spec.Risk), Reversibility: string(sa.spec.Reversibility),
		Params: slices.Clone(sa.spec.Params), Connected: sa.connected,
	}
	for _, k := range sa.spec.Targets {
		t.Targets = append(t.Targets, string(k))
	}
	if t.Params == nil {
		t.Params = []pluginsdk.ToolParam{}
	}
	if !t.ReadOnly {
		t.Approvals = minApprovals(sa.spec, sa.policy.Approvals)
	}
	return t
}

// mayUse checks that by may use tools at all.
func mayUse(by auth.Principal) error {
	if by == nil || !by.HasPermission("tool", "use") || !by.HasPermission("assets", "view") {
		return denied("You need permission to use tools and to view assets.")
	}
	return nil
}

// ForPipeline lists the tools of a pipeline that are switched on and that its runner allows.
func (s *Service) ForPipeline(ctx context.Context, by auth.Principal, pipeline string) ([]Tool, error) {
	if err := mayUse(by); err != nil {
		return nil, err
	}
	if err := s.allowed(ctx); err != nil {
		return nil, err
	}
	served, connected, err := s.report(ctx, pipeline)
	if err != nil {
		return nil, pipelinetools.ToldTo(err, by)
	}
	out := []Tool{}
	for _, spec := range served.Manifest {
		on, err := s.deps.Switches.ToolOn(ctx, pipeline, spec.Name)
		if err != nil {
			return nil, fmt.Errorf("reading which tools are switched on: %w", err)
		}
		if !on {
			continue
		}
		if sa, err := pick(served, connected, pipeline, spec.Name); err == nil {
			out = append(out, toolOf(pipeline, sa))
		}
	}
	return out, nil
}

// ForAsset lists the tools that suit an asset: those of the pipelines that catalogue it with a target of the asset's own type. ForPipeline has the rest.
func (s *Service) ForAsset(ctx context.Context, by auth.Principal, assetID string) ([]Tool, error) {
	if err := mayUse(by); err != nil {
		return nil, err
	}
	if err := s.allowed(ctx); err != nil {
		return nil, err
	}
	var kind string
	err := s.db.QueryRow(ctx, `SELECT type FROM assets WHERE id = $1`, assetID).Scan(&kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrMissingAsset
	}
	if err != nil {
		return nil, fmt.Errorf("reading the asset: %w", err)
	}
	pipelines, err := s.pipelinesOf(ctx, assetID)
	if err != nil {
		return nil, err
	}
	out := []Tool{}
	for _, name := range pipelines {
		tools, err := s.ForPipeline(ctx, by, name)
		if err != nil {
			// One pipeline without a runner does not hide the others' tools.
			if !errors.As(err, new(*Refusal)) && !errors.As(err, new(*pipelinetools.Why)) {
				log.Warn().Err(err).Str("pipeline", name).Msg("Could not read a pipeline's tools")
			}
			continue
		}
		for _, t := range tools {
			if slices.ContainsFunc(t.Targets, func(target string) bool { return suits(target, kind) }) {
				out = append(out, t)
			}
		}
	}
	return out, nil
}

func (s *Service) pipelinesOf(ctx context.Context, assetID string) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT sc.name FROM asset_schedules l JOIN ingestion_schedules sc ON sc.id = l.schedule_id WHERE l.asset_id = $1 ORDER BY sc.name`, assetID)
	if err != nil {
		return nil, fmt.Errorf("reading the asset's pipelines: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("reading the asset's pipelines: %w", err)
	}
	return names, nil
}

// WhyNone is why the pipelines of an asset ForAsset has no tools for run none, in words by may hear: the first reason there is, or nil when they run tools and none is made for the asset. It is nil for someone who may not see pipelines, who gave no name that a reason could repeat.
func (s *Service) WhyNone(ctx context.Context, by auth.Principal, assetID string) error {
	if err := mayUse(by); err != nil {
		return err
	}
	if !by.HasPermission("ingestion", "view") {
		return nil
	}
	pipelines, err := s.pipelinesOf(ctx, assetID)
	if err != nil {
		return err
	}
	for _, name := range pipelines {
		_, _, err := s.report(ctx, name)
		var why *pipelinetools.Why
		if errors.As(err, &why) {
			return why.For(by)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// suits reports whether a tool's target kind, such as kubernetes/deployment, is an asset's type, such as Deployment.
func suits(target, assetType string) bool {
	plain := func(s string) string {
		return strings.NewReplacer(" ", "", "_", "", "-", "").Replace(strings.ToLower(s))
	}
	return plain(target[strings.LastIndex(target, "/")+1:]) == plain(assetType)
}

// ManagedBy returns what the catalog says manages an asset, so that whoever wants to change it knows what may undo that.
func (s *Service) ManagedBy(ctx context.Context, by auth.Principal, assetID string) ([]Evidence, error) {
	if err := mayUse(by); err != nil {
		return nil, err
	}
	var mrn string
	err := s.db.QueryRow(ctx, `SELECT mrn FROM assets WHERE id = $1`, assetID).Scan(&mrn)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrMissingAsset
	}
	if err != nil {
		return nil, fmt.Errorf("reading the asset: %w", err)
	}
	a, err := assetByMRN(ctx, s.db, mrn)
	if err != nil || a == nil {
		return []Evidence{}, err
	}
	evidence, _, err := managers(ctx, s.db, a)
	return evidence, err
}

// Describe returns one tool that is switched on, with its parameters and their bounds.
func (s *Service) Describe(ctx context.Context, by auth.Principal, pipeline, tool string) (*Tool, error) {
	if err := mayUse(by); err != nil {
		return nil, err
	}
	if err := s.allowed(ctx); err != nil {
		return nil, err
	}
	on, err := s.deps.Switches.ToolOn(ctx, pipeline, tool)
	if err != nil {
		return nil, fmt.Errorf("reading which tools are switched on: %w", err)
	}
	if !on {
		return nil, pipelinetools.ToldTo(s.facts().whyOff(ctx, &Proposal{Source: pipeline, Action: tool}), by)
	}
	sa, err := s.lookup(ctx, pipeline, tool)
	if err != nil {
		return nil, pipelinetools.ToldTo(err, by)
	}
	t := toolOf(pipeline, sa)
	return &t, nil
}
