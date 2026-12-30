package actions

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// "Don't ask again" is one person's approval given in advance: this tool, as it is now, on this target of this pipeline, as it is set up now, for 30 days. It stands in for the one press a change needs and for nothing else. Whatever makes a change need more than that, or makes it unlike what the person saw, brings the question back. A rule that no longer holds is left alone and does nothing.
//
// The opposite, a deny, refuses a change whoever approves it.

// Modes of a StandingRule.
const (
	ModeAllow = "allow"
	ModeDeny  = "deny"
)

// RuleStanding is the approval rule of a change that ran on an approval given in advance, which Proposal.StandingRuleID names.
const RuleStanding = "standing"

// standingFor is how long an approval given in advance lasts. The database allows no more.
const standingFor = 30 * 24 * time.Hour

// restFor is how long an approval given in advance rests once it was used, for a change of a run that read something: what the run read may be all that asks for it again. It is a little under half an hour, since it runs from one change to the next request: at 30 minutes an agent on a half-hourly schedule is held as soon as its model answers a few seconds faster than the last time.
const restFor = 25 * time.Minute

// maxRules bounds what is listed.
const maxRules = 500

// ErrNotInAdvance means a change can only be approved each time.
var ErrNotInAdvance = errors.New("Marmot has to ask about this each time") //nolint:staticcheck // Marmot is a name

// ErrNoRule means there is no such rule for the person asking.
var ErrNoRule = errors.New("rule not found")

// ErrNoPipeline means there is no pipeline with that id or name.
var ErrNoPipeline = pipelinetools.ErrNoPipeline

// StandingRule is what somebody said about changes that are still to come.
type StandingRule struct {
	ID   string `json:"id"`
	Mode string `json:"mode" enums:"allow,deny"`
	// Says is the rule in a sentence, as whoever set it read it.
	Says       string      `json:"says"`
	SetBy      ApproverRef `json:"set_by"`
	PipelineID string      `json:"pipeline_id"`
	Pipeline   string      `json:"pipeline"`
	// Tool is empty in a deny for every tool, and Target in one for every target.
	Tool string `json:"tool"`
	// Params is set for an approval of one exact change, and holds what that change is given, for whoever set it and those who see every change.
	Params    map[string]any `json:"params,omitempty" swaggertype:"object"`
	Target    string         `json:"target"`
	TargetMRN string         `json:"target_mrn,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
	ExpiresAt *time.Time     `json:"expires_at,omitempty"`

	targetKind, toolDigest, runsOn string
	toolVersion                    int
	// params is what the change was given that this was made from, nil for a rule from before that was kept.
	params []byte
	// leadsTo is what the plan of that change led to. See endOf.
	leadsTo         []byte
	authenticatedAt *time.Time
}

func (r *StandingRule) detail() map[string]any {
	d := map[string]any{"rule_id": r.ID, "mode": r.Mode, "says": r.Says, "set_by": r.SetBy.ID, "pipeline_id": r.PipelineID, "action": r.Tool, "target": r.Target}
	if r.ExpiresAt != nil {
		d["until"], d["tool_version"] = r.ExpiresAt.Format(time.RFC3339), r.toolVersion
	}
	if r.Params != nil {
		d["params"] = r.Params
	}
	return d
}

// exactly begins the tool digest of a rule that covers only the exact change it was made from. A server from before such rules finds that the digest differs, and asks.
const exactly = "exact:"

// sameParams reports whether p is given exactly what the change was given that r was made from. Nothing is taken for equal that is only as good as equal, such as a value left out and its default.
func (r *StandingRule) sameParams(p *Proposal) (bool, error) {
	if len(r.params) == 0 {
		return false, nil
	}
	approved, err := decodeParams(r.params)
	if err != nil {
		return false, err
	}
	a, err := json.Marshal(approved)
	if err != nil {
		return false, err
	}
	b, err := json.Marshal(p.Params)
	return err == nil && bytes.Equal(a, b), err
}

// leavesOpen reports whether p was given less than its tool takes, which the plugin then fills in by how things are now. Going back to the version before this one is then another change each time. A tool that recovers by itself, such as a restart, leaves nothing of the kind behind.
func leavesOpen(p *Proposal, sa *servedTool) bool {
	return sa.spec.Reversibility == pluginsdk.ReversibilityReversible && len(p.Params) < len(sa.spec.Params)
}

// endOf is the state p's plan ends in, or what the plan says it does when the plugin gives no such state. Who asked and in which run is left out: plugins stamp that on what they change, and an approval in advance is for whoever asks. What the change takes away is named, since a plugin that gives only what differs does not have it in the state after. nil means that nobody can tell, because a state was too large to keep.
func endOf(p *Proposal) (json.RawMessage, error) {
	if p.Plan == nil || slices.ContainsFunc([]string{"before the change", "after the change"}, func(what string) bool {
		return slices.Contains(p.Plan.Warnings, fmt.Sprintf(tooLargeToShow, what))
	}) {
		return nil, nil
	}
	var end any = p.Plan.Summary
	if len(p.Plan.After) > 0 {
		after, err := decodeJSON(p.Plan.After)
		if err != nil {
			return nil, err
		}
		end = withoutStamps(after, p.actor, p.Origin)
		if len(p.Plan.Before) > 0 {
			before, err := decodeJSON(p.Plan.Before)
			if err != nil {
				return nil, err
			}
			if gone := takenAway(before, after, nil); len(gone) > 0 {
				end = map[string]any{"after": end, "taken_away": gone}
			}
		}
	}
	out, err := json.Marshal(end)
	if err != nil {
		return nil, err
	}
	if _, id, _ := strings.Cut(p.Origin, ":"); uuid.Validate(id) == nil {
		out = bytes.ReplaceAll(out, []byte(id), nil)
	}
	return out, nil
}

// takenAway lists the fields of before, each by the way to it from the top, that after does not have.
func takenAway(before, after any, at []string) [][]string {
	fields := func(v any) map[string]any {
		switch v := v.(type) {
		case map[string]any:
			return v
		case []any:
			out := make(map[string]any, len(v))
			for i, item := range v {
				out[strconv.Itoa(i)] = item
			}
			return out
		}
		return nil
	}
	var gone [][]string
	was, is := fields(before), fields(after)
	for _, name := range slices.Sorted(maps.Keys(was)) {
		way := append(slices.Clone(at), name)
		now, kept := is[name]
		if _, whole := now.([]any); whole {
			// A plugin gives a list that changed as a whole
			continue
		}
		if inner := fields(was[name]); len(inner) > 0 {
			gone = append(gone, takenAway(was[name], now, way)...)
		} else if !kept {
			gone = append(gone, way)
		}
	}
	return gone
}

// withoutStamps is v without the fields that hold just one of stamps. A list is kept whole, since what an item there says can be what the change is about.
func withoutStamps(v any, stamps ...string) any {
	fields, ok := v.(map[string]any)
	if !ok {
		return v
	}
	out := make(map[string]any, len(fields))
	for k, field := range fields {
		if text, ok := field.(string); !ok || text == "" || !slices.Contains(stamps, text) {
			out[k] = withoutStamps(field, stamps...)
		}
	}
	return out
}

func tellsEnd(p *Proposal) bool {
	end, err := endOf(p)
	return err == nil && end != nil
}

// sameEnd reports whether p leads to what the change led to that r was made from.
func (r *StandingRule) sameEnd(p *Proposal) (bool, error) {
	end, err := endOf(p)
	return err == nil && end != nil && bytes.Equal(cleanJSON(r.leadsTo), end), err
}

func toolDigest(sa *servedTool) string {
	return pluginsdk.ManifestDigest([]pluginsdk.ToolSpec{sa.spec})
}

// mends reports whether a change of this reversibility can be put back or puts itself back.
func mends(r string) bool {
	return r == string(pluginsdk.ReversibilityReversible) || r == string(pluginsdk.ReversibilitySelfHealing)
}

// inAdvance says why p can only be approved each time, going by p and its tool alone. nil means an approval given in advance would do.
func inAdvance(p *Proposal, sa *servedTool) error {
	no := func(why string) error { return fmt.Errorf("%w: %s", ErrNotInAdvance, why) }
	bounded := func(risk int) bool {
		return risk == int(pluginsdk.RiskBounded) || risk == int(pluginsdk.RiskCostly)
	}
	switch {
	case p.UndoOf != "":
		return no("it is an undo")
	case p.Path == PathBreakGlass:
		return no("it goes round what manages its target")
	case !bounded(p.Risk) || !bounded(int(sa.spec.Risk)):
		return no("it can destroy data")
	case !mends(p.Reversibility) || !mends(string(sa.spec.Reversibility)):
		return no("it cannot be undone")
	case max(p.approvalsFloor, minApprovals(sa.spec, sa.policy.Approvals)) > 1:
		return no("it needs more than one approval")
	case p.Path == "":
		return no("it was planned before Marmot kept what manages a target, so plan it again first")
	case p.ForTarget != "" && p.ForTarget != p.TargetMRN:
		return no("it is meant for another asset than the one it changes")
	case p.ManagedByOther() && p.TargetMRN == "":
		return no("more than one asset fits its target, so Marmot cannot tell what manages it")
	case p.ManagedByOther():
		return no("something else manages its target and may undo it")
	case p.ApprovalReason != "" && !p.ApprovalReasonRead:
		return no("it was asked for in a way that somebody has to look at")
	case p.Target == "" || p.TargetKind == "" || p.Plan == nil || p.Plan.TargetCleaned || sa.spec.Version < 1:
		return no("its plugin does not say enough about it")
	case p.ApprovalReasonRead && leavesOpen(p, sa) && !tellsEnd(p):
		return no("what it leads to is too large to compare the next time")
	case stops(p, sa) != "":
		return no("it sets " + stops(p, sa) + " to 0, which can stop something")
	case !sa.standing:
		return no("the runner for this pipeline does not take an approval given in advance")
	}
	return nil
}

// setsNumber reports whether what param of the tool is given stays as it was set, unlike the number of a job that is restarted.
func setsNumber(sa *servedTool, param pluginsdk.ToolParam) bool {
	return param.Type == pluginsdk.ParamInt && sa.spec.Reversibility != pluginsdk.ReversibilitySelfHealing
}

// stops names a number that p sets to 0, such as replicas. Somebody who agreed to other numbers did not agree to none.
func stops(p *Proposal, sa *servedTool) string {
	for _, param := range sa.spec.Params {
		if v, ok := p.Params[param.Name]; ok && setsNumber(sa, param) && fmt.Sprint(v) == "0" {
			return paramWords(param)
		}
	}
	return ""
}

func paramWords(param pluginsdk.ToolParam) string {
	return strings.ReplaceAll(cleanLine(param.Name, 60), "_", " ")
}

// standingSentence is what somebody agrees to. It names what a later change may be given that this one was not, since the rule covers that too.
func standingSentence(p *Proposal, sa *servedTool, until time.Time) string {
	name, kind := p.Target, ""
	spelt := func(v any) string { return fmt.Sprint(v) }
	if first, rest, ok := strings.Cut(name, "/"); ok && suits(p.TargetKind, first) {
		kind, name = first, rest
	} else if mrn, ok := strings.CutPrefix(name, "mrn://asset/"); ok {
		// Its type and provider are nobody's choice, and it is in small letters however the provider spells the name
		spelt = func(v any) string { return strings.ToLower(fmt.Sprint(v)) }
		if parts := strings.SplitN(mrn, "/", 3); len(parts) == 3 {
			name = parts[2]
		}
	}
	allows := "Until " + until.UTC().Format("2 January") + ", Marmot may " + doing(sa, kind, name) + " for any person or agent without asking"
	if p.ApprovalReasonRead {
		return allows + ", but only this exact change."
	}
	// A value a tool needs that is a part of the target's name only says which target it is, unless another value could be that part as well
	spare := map[string]int{}
	name = spelt(name)
	for _, part := range partsOf(name) {
		spare[part]++
	}
	for _, v := range p.Params {
		for _, part := range partsOf(spelt(v)) {
			spare[part]--
		}
	}
	kinds := 0
	for _, param := range sa.spec.Params {
		if v, ok := p.Params[param.Name]; ok && len(param.Enum) > 0 && strings.EqualFold(fmt.Sprint(v), kind) {
			kinds++
		}
	}
	const edge = "\x00"
	whole := edge + strings.Join(partsOf(name), edge) + edge
	names := func(param pluginsdk.ToolParam) bool {
		v, ok := p.Params[param.Name]
		said := spelt(v)
		if !ok || !param.Required {
			return false
		}
		if kind != "" && kinds == 1 && len(param.Enum) > 0 && strings.EqualFold(said, kind) {
			return true
		}
		parts := partsOf(said)
		return len(parts) > 0 && strings.Contains(whole, edge+strings.Join(parts, edge)+edge) && !slices.ContainsFunc(parts, func(part string) bool { return spare[part] < 0 })
	}
	var free []string
	for _, param := range sa.spec.Params {
		if names(param) {
			continue
		}
		words := "any " + paramWords(param)
		if setsNumber(sa, param) && param.Min <= 0 {
			words += " except 0"
		}
		free = append(free, words)
	}
	if len(free) > 0 {
		allows += ", with " + listed(free)
	}
	return allows + "."
}

// doing is what a tool does to the target name, as in scale deployment payments/api. A title of one word, or one that ends in what kind of thing the target is, needs no word between them.
func doing(sa *servedTool, kind, name string) string {
	title := cleanLine(sa.spec.Title, 60)
	if title == "" {
		title = strings.ReplaceAll(cleanLine(sa.spec.Name, 60), "_", " ")
	}
	// Not where it starts with an abbreviation, such as DAG
	if r := []rune(title); len(r) > 1 && unicode.IsLower(r[1]) {
		title = string(unicode.ToLower(r[0])) + string(r[1:])
	}
	if !strings.Contains(title, " ") || kind != "" && strings.HasSuffix(strings.ToLower(title), " "+strings.ToLower(kind)) {
		return title + " " + name
	}
	return title + " on " + name
}

// partsOf splits a target's name, or a value that may be some of it, where plugins put one name after another, as in acme/deploy#12.
func partsOf(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune("/:#!. ", r) })
}

// runsOn is what p's pipeline is set up as. A runner outside Marmot holds its own settings and reports them, with secrets masked, each time it connects, so there it is that report and who made it.
func runsOn(ctx context.Context, q Queryer, p *Proposal) (string, error) {
	if p.binding != nil {
		return "settings:" + hex.EncodeToString(p.binding.ConfigHash), nil
	}
	var by, reported string
	err := q.QueryRow(ctx, `SELECT COALESCE(served_by_id::text, ''), encode(sha256(convert_to(plugin_id || ' ' || COALESCE(config::text, ''), 'UTF8')), 'hex') FROM ingestion_schedules WHERE id::text = $1`, p.PipelineID).Scan(&by, &reported)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("reading who serves a pipeline: %w", err)
	}
	if by == "" {
		return "", ErrUnavailable
	}
	return "runner:" + by + ":" + reported, nil
}

const ruleColumns = `r.id::text, r.mode, r.says, r.set_by::text, COALESCE(NULLIF(u.name, ''), u.username, ''), r.pipeline_id::text, COALESCE(sc.name, ''), r.action, r.target, r.target_kind, r.target_mrn,
	COALESCE(r.tool_version, 0), r.tool_digest, r.params, r.leads_to, r.runs_on, r.authenticated_at, r.created_at, r.expires_at
	FROM action_rules r LEFT JOIN users u ON u.id = r.set_by LEFT JOIN ingestion_schedules sc ON sc.id = r.pipeline_id`

func scanRule(row pgx.CollectableRow) (*StandingRule, error) {
	r := &StandingRule{SetBy: ApproverRef{Type: ApproverUser}}
	err := row.Scan(&r.ID, &r.Mode, &r.Says, &r.SetBy.ID, &r.SetBy.Name, &r.PipelineID, &r.Pipeline, &r.Tool, &r.Target, &r.targetKind, &r.TargetMRN,
		&r.toolVersion, &r.toolDigest, &r.params, &r.leadsTo, &r.runsOn, &r.authenticatedAt, &r.CreatedAt, &r.ExpiresAt)
	r.CreatedAt = r.CreatedAt.UTC()
	if r.ExpiresAt != nil {
		at := r.ExpiresAt.UTC()
		r.ExpiresAt = &at
	}
	if err == nil && strings.HasPrefix(r.toolDigest, exactly) {
		r.Params, err = decodeParams(r.params)
	}
	return r, err
}

// rules reads the rules that were not withdrawn and match where. end goes after it.
func rules(ctx context.Context, q Queryer, where, end string, args ...any) ([]*StandingRule, error) {
	rows, err := q.Query(ctx, `SELECT `+ruleColumns+` WHERE r.revoked_at IS NULL AND `+where+` ORDER BY r.created_at, r.id `+end, args...)
	if err != nil {
		return nil, fmt.Errorf("reading the rules for changes: %w", err)
	}
	out, err := pgx.CollectRows(rows, scanRule)
	if err != nil {
		return nil, fmt.Errorf("reading the rules for changes: %w", err)
	}
	return out, nil
}

// holds returns the person whose approval r is when it stands in for p's now, and nil when p has to be asked about.
func (s *Service) holds(ctx context.Context, q Queryer, r *StandingRule, p *Proposal, sa *servedTool) (*Member, error) {
	if r.Mode != ModeAllow || r.ExpiresAt == nil || !r.ExpiresAt.After(s.now()) || r.authenticatedAt == nil || inAdvance(p, sa) != nil ||
		r.PipelineID != p.PipelineID || r.Tool != p.Action || r.Target != p.Target || r.targetKind != p.TargetKind || r.TargetMRN != p.TargetMRN ||
		r.toolVersion != sa.spec.Version || strings.TrimPrefix(r.toolDigest, exactly) != toolDigest(sa) {
		return nil, nil //nolint:nilnil // that it does not hold is an answer
	}
	if p.ApprovalReasonRead || strings.HasPrefix(r.toolDigest, exactly) {
		if same, err := r.sameParams(p); err != nil || !same {
			return nil, err
		}
		if leavesOpen(p, sa) {
			if same, err := r.sameEnd(p); err != nil || !same {
				return nil, err
			}
		}
	}
	on, err := runsOn(ctx, q, p)
	if err != nil || on != r.runsOn {
		return nil, err
	}
	// Only while they could approve this very change by hand
	voters, err := s.electorate(ctx, q, p)
	if err != nil {
		return nil, err
	}
	m, ok := find(active(voters.all), r.SetBy.ID)
	if !ok || decider(p, m, RuleApprovers, sa.policy) != nil {
		return nil, nil //nolint:nilnil // as above
	}
	uses, err := s.deps.People.Holds(ctx, q, ApproverUser, m.ID, "tool", "use")
	if err != nil || !uses {
		return nil, err
	}
	return &m, nil
}

// runInAdvance runs a saved change somebody approved in advance and reports whether it did. When it cannot tell, a person is asked.
func (s *Service) runInAdvance(ctx context.Context, p *Proposal, sa *servedTool) bool {
	if inAdvance(p, sa) != nil {
		return false
	}
	now, run := s.now().UTC(), false
	err := s.locked(ctx, p.ID, func(tx pgx.Tx, p *Proposal) error {
		if p.Status != StatusPending || !p.ExpiresAt.After(now) || changed(p, sa) != nil {
			return nil
		}
		// Locked so that none is withdrawn while this starts, and so that two changes do not both find that it rested
		found, err := rules(ctx, tx, `r.mode = 'allow' AND r.pipeline_id::text = $1 AND r.action = $2 AND r.target = $3 AND r.expires_at > $4`, `FOR UPDATE OF r`, p.PipelineID, p.Action, p.Target, now)
		if err != nil {
			return err
		}
		var used *time.Time
		for _, r := range found {
			m, err := s.holds(ctx, tx, r, p, sa)
			if err != nil {
				return err
			}
			if m == nil {
				continue
			}
			if p.ApprovalReasonRead {
				var last *time.Time
				if err := tx.QueryRow(ctx, `SELECT max(executed_at) FROM task_action_proposals WHERE standing_rule_id::text = $1 AND executed_at > $2 AND status NOT IN ('stale', 'refused')`, r.ID, now.Add(-restFor)).Scan(&last); err != nil {
					return fmt.Errorf("reading when an approval was last used: %w", err)
				}
				if last != nil {
					used = last
					continue
				}
			}
			run = true
			return s.startInAdvance(ctx, tx, p, sa, r, m, now)
		}
		if used != nil {
			return s.sayRests(ctx, tx, p, *used)
		}
		return nil
	})
	if err != nil {
		log.Warn().Err(err).Str("proposal_id", p.ID).Msg("Could not tell whether a change was approved in advance, so somebody is asked")
		return false
	}
	if run {
		s.execute(ctx, p.ID)
	}
	return run
}

// sayRests puts on p's card why it waits though somebody approved it in advance.
func (s *Service) sayRests(ctx context.Context, tx pgx.Tx, p *Proposal, used time.Time) (err error) {
	p.ApprovalReason = cleanLine("It was approved in advance, and that approval was already used at "+used.UTC().Format("15:04")+" UTC, less than 25 minutes before. Check whether it helped. "+p.ApprovalReason, 600)
	if p.Version, err = versionOf(p); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE task_action_proposals SET approval_reason = $2, version = $3 WHERE id = $1`, p.ID, p.ApprovalReason, p.Version); err != nil {
		return fmt.Errorf("saving why a change waits: %w", err)
	}
	return nil
}

// startInAdvance records r as m's approval of p and moves p to executing.
func (s *Service) startInAdvance(ctx context.Context, tx pgx.Tx, p *Proposal, sa *servedTool, r *StandingRule, m *Member, now time.Time) error {
	until := p.ExpiresAt
	if r.ExpiresAt.Before(until) {
		until = *r.ExpiresAt
	}
	if err := openWindow(p, sa, now, until); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO task_action_approvals (proposal_id, user_id, username, digest, authenticated_at, approved_at) VALUES ($1, $2, $3, $4, $5, $6)`,
		p.ID, m.ID, m.Username, p.approvalDigest, r.authenticatedAt, r.CreatedAt); err != nil {
		return fmt.Errorf("recording the approval: %w", err)
	}
	p.approvalsFloor, p.ApprovalRule, p.StandingRuleID = 1, RuleStanding, r.ID
	if err := s.start(ctx, tx, p, byMarmot, now); err != nil {
		return err
	}
	detail := r.detail()
	detail["digest"], detail["approval_expires_at"] = hex.EncodeToString(p.approvalDigest), p.ApprovalExpiresAt.Format(time.RFC3339)
	if p.ApprovalReasonRead {
		detail["read"], detail["held_because"] = p.ApprovalReason, "It is exactly the change that was approved"
	}
	for _, e := range []Entry{p.entry(EventRuleApplied, byMarmot, detail), p.entry(EventExecuting, byMarmot, map[string]any{"approvals": 1, "rule": RuleStanding})} {
		if err := Append(ctx, tx, now, e); err != nil {
			return err
		}
	}
	return nil
}

// signedInAdvance is what the runner is told of the rule p runs on, checked once more: it may have been withdrawn, or its person may have lost their rights, since p started.
func (s *Service) signedInAdvance(ctx context.Context, p *Proposal, sa *servedTool) (*pluginserve.Standing, error) {
	found, err := rules(ctx, s.db, `r.id::text = $1`, ``, p.StandingRuleID)
	if err != nil {
		return nil, err
	}
	if len(found) == 1 {
		r := found[0]
		m, err := s.holds(ctx, s.db, r, p, sa)
		if err != nil {
			return nil, err
		}
		if m != nil && len(p.Approvals) == 1 && p.Approvals[0].UserID == m.ID {
			return &pluginserve.Standing{RuleID: r.ID, Target: p.Target, ToolVersion: r.toolVersion, Until: *r.ExpiresAt, SignedAt: s.now().UTC().Truncate(time.Second)}, nil
		}
	}
	return nil, errors.New("the approval somebody gave in advance no longer holds")
}

// setAllow saves that who, approving p, need not be asked again. It takes the place of what they said about the same before.
func setAllow(ctx context.Context, tx pgx.Tx, p *Proposal, sa *servedTool, who Person, now time.Time) ([]Entry, error) {
	on, err := runsOn(ctx, tx, p)
	if err != nil {
		return nil, err
	}
	// One at a time for each person, so two presses at once leave one rule
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('action_rule:' || $1, 0))`, who.userID); err != nil {
		return nil, fmt.Errorf("taking a person's lock: %w", err)
	}
	at := now.Truncate(time.Second)
	until, signedIn := at.Add(standingFor), who.signInOnRecord()
	r := &StandingRule{
		Mode: ModeAllow, Says: standingSentence(p, sa, until), SetBy: ApproverRef{Type: ApproverUser, ID: who.userID}, PipelineID: p.PipelineID, Tool: p.Action, Target: p.Target, TargetMRN: p.TargetMRN,
		targetKind: p.TargetKind, toolVersion: sa.spec.Version, toolDigest: toolDigest(sa), runsOn: on, authenticatedAt: &signedIn, CreatedAt: at, ExpiresAt: &until,
	}
	if p.ApprovalReasonRead {
		r.toolDigest, r.Params = exactly+r.toolDigest, p.Params
	}
	if r.params, err = json.Marshal(p.Params); err != nil {
		return nil, fmt.Errorf("saving a rule: %w", err)
	}
	if r.leadsTo, err = endOf(p); err != nil {
		return nil, fmt.Errorf("saving a rule: %w", err)
	}
	rows, err := tx.Query(ctx, `
		UPDATE action_rules SET revoked_at = $5, revoked_by = $6 WHERE mode = 'allow' AND set_by::text = $1 AND pipeline_id::text = $2 AND action = $3 AND target = $4 AND revoked_at IS NULL RETURNING id::text`,
		who.userID, p.PipelineID, p.Action, p.Target, now, cleanLine(who.subject(), 255))
	if err != nil {
		return nil, fmt.Errorf("replacing a rule: %w", err)
	}
	replaced, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("replacing a rule: %w", err)
	}
	if err := insertRule(ctx, tx, r); err != nil {
		return nil, err
	}
	var out []Entry
	for _, id := range replaced {
		out = append(out, p.entry(EventRuleRevoked, who.subject(), map[string]any{"rule_id": id, "reason": "replaced by " + r.ID}))
	}
	return append(out, p.entry(EventRuleSet, who.subject(), r.detail())), nil
}

func insertRule(ctx context.Context, tx pgx.Tx, r *StandingRule) error {
	var version *int
	if r.Mode == ModeAllow {
		version = &r.toolVersion
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO action_rules (mode, set_by, pipeline_id, action, target, target_kind, target_mrn, tool_version, tool_digest, runs_on, says, authenticated_at, created_at, expires_at, params, leads_to)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16) RETURNING id::text`,
		r.Mode, r.SetBy.ID, r.PipelineID, r.Tool, r.Target, r.targetKind, r.TargetMRN, version, r.toolDigest, r.runsOn, r.Says, r.authenticatedAt, r.CreatedAt, r.ExpiresAt, r.params, r.leadsTo).Scan(&r.ID); err != nil {
		return fmt.Errorf("saving a rule: %w", err)
	}
	return nil
}

// Deny says that tool never changes target on a pipeline, whoever approves it. An empty tool means every tool and an empty target every target. It takes someone who may approve changes to the pipeline without being named.
func (s *Service) Deny(ctx context.Context, who Person, pipelineID, tool, target string) (*StandingRule, error) {
	if err := s.mayDecide(ctx, who); err != nil {
		return nil, err
	}
	name, err := s.pipelineName(ctx, pipelineID)
	if err != nil {
		return nil, err
	}
	ok, err := s.approvesFor(ctx, who.userID, pipelineID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: that is for the pipeline's owner and the admins", ErrNotAllowed)
	}
	if target != cleanLine(target, 512) {
		return nil, refused("A target is one line, exactly as a change names it.")
	}
	if tool != "" {
		// A deny for a tool that is not there would protect nothing
		sa, err := s.lookup(ctx, name, tool)
		if err != nil {
			return nil, err
		}
		if sa.spec.ReadOnly() {
			return nil, refused("%s only reads, and a rule like this stops changes.", tool)
		}
	}
	now := s.now().UTC()
	r := &StandingRule{Mode: ModeDeny, Says: denySentence(name, tool, target), SetBy: ApproverRef{Type: ApproverUser, ID: who.userID, Name: who.username}, PipelineID: pipelineID, Pipeline: name, Tool: tool, Target: target, CreatedAt: now.Truncate(time.Second)}
	return r, s.inTx(ctx, func(tx pgx.Tx) error {
		if err := insertRule(ctx, tx, r); err != nil {
			return err
		}
		return Append(ctx, tx, now, Entry{Kind: EventRuleSet, Actor: who.subject(), Detail: r.detail()})
	})
}

func denySentence(pipeline, tool, target string) string {
	where := "through " + pipeline
	if target != "" {
		where = "on " + target
	}
	if tool == "" {
		return "Marmot never changes anything " + where + "."
	}
	return "Marmot never uses " + strings.ReplaceAll(tool, "_", " ") + " " + where + "."
}

func (s *Service) pipelineName(ctx context.Context, id string) (string, error) {
	var name string
	err := s.db.QueryRow(ctx, `SELECT name FROM ingestion_schedules WHERE id::text = $1`, id).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNoPipeline
	}
	if err != nil {
		return "", fmt.Errorf("reading the pipeline: %w", err)
	}
	return name, nil
}

// approvesFor reports whether someone may approve changes to a pipeline without being named.
func (s *Service) approvesFor(ctx context.Context, userID, pipelineID string) (bool, error) {
	all, err := s.deps.People.Members(ctx, s.db, pipelineID, nil)
	if err != nil {
		return false, err
	}
	_, ok := find(active(all), userID)
	return ok, nil
}

// StandingRules lists the rules in force that by set, or that are for a pipeline whose changes they may approve, newest first. Whoever sees every change sees every rule.
func (s *Service) StandingRules(ctx context.Context, by auth.Principal) ([]*StandingRule, error) {
	if by == nil {
		return []*StandingRule{}, nil
	}
	all, err := rules(ctx, s.db, `sc.id IS NOT NULL AND (r.expires_at IS NULL OR r.expires_at > $1)`, ``, s.now())
	if err != nil {
		return nil, err
	}
	slices.Reverse(all)
	out, may := []*StandingRule{}, map[string]bool{}
	for _, r := range all {
		seen := s.deps.People.SeesAll(by)
		if !seen && by.Type() == auth.PrincipalTypeUser {
			if seen = r.SetBy.ID == by.ID(); !seen {
				ok, asked := may[r.PipelineID]
				if !asked {
					if ok, err = s.approvesFor(ctx, by.ID(), r.PipelineID); err != nil {
						return nil, err
					}
					may[r.PipelineID] = ok
				}
				seen = ok
			}
		}
		if !by.HasPermission("assets", "view") {
			r.TargetMRN = ""
		}
		if !s.deps.People.SeesAll(by) && (by.Type() != auth.PrincipalTypeUser || r.SetBy.ID != by.ID()) {
			// The change may have been shown only to the people it named
			r.Params = nil
		}
		if seen && len(out) < maxRules {
			out = append(out, r)
		}
	}
	return out, nil
}

// Withdraw ends a rule. Whoever set it can, and so can anyone who may manage tools. An allow can also be ended by anyone who may approve changes to its pipeline, since that only brings the question back.
func (s *Service) Withdraw(ctx context.Context, who Person, id string) error {
	if err := s.deciding(ctx, who); err != nil {
		return err
	}
	found, err := rules(ctx, s.db, `r.id::text = $1`, ``, id)
	if err != nil {
		return err
	}
	if len(found) == 0 {
		return ErrNoRule
	}
	r := found[0]
	approves, err := s.approvesFor(ctx, who.userID, r.PipelineID)
	if err != nil {
		return err
	}
	manages, err := s.deps.People.Holds(ctx, s.db, ApproverUser, who.userID, "tool", "manage")
	if err != nil {
		return err
	}
	switch mine := r.SetBy.ID == who.userID; {
	case !mine && !manages && !approves:
		return ErrNoRule
	case !mine && !manages && r.Mode != ModeAllow:
		return fmt.Errorf("%w: only whoever set this and those who manage tools can lift it", ErrNotAllowed)
	}
	if err := stillActive(ctx, s.db, who); err != nil {
		return err
	}
	return s.withdraw(ctx, r.ID, who.subject(), "")
}

func (s *Service) withdraw(ctx context.Context, id, by, why string) error {
	now := s.now().UTC()
	return s.inTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE action_rules SET revoked_at = $2, revoked_by = $3 WHERE id::text = $1 AND revoked_at IS NULL`, id, now, cleanLine(by, 255))
		if err != nil {
			return fmt.Errorf("withdrawing a rule: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNoRule
		}
		return Append(ctx, tx, now, Entry{Kind: EventRuleRevoked, Actor: by, Detail: map[string]any{"rule_id": id, "reason": why}})
	})
}

// refuseDenied refuses p when a deny covers it. Before p is planned only one for every target can.
func (f *facts) refuseDenied(ctx context.Context, p *Proposal) error {
	if !f.askedDenies {
		var err error
		if f.denies, err = rules(ctx, f.s.db, `r.mode = 'deny'`, ``); err != nil {
			return err
		}
		f.askedDenies = true
	}
	for _, r := range f.denies {
		if r.PipelineID == p.PipelineID && (r.Tool == "" || r.Tool == p.Action) && (r.Target == "" || strings.EqualFold(r.Target, p.Target)) {
			return denied("%s This rule stands until somebody lifts it.", r.Says)
		}
	}
	return nil
}
