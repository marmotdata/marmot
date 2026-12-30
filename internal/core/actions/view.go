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

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// Filter narrows a list.
type Filter struct {
	Status []string
	TaskID string
	// RunID keeps the changes one run of a task asked for, and the undoing of them.
	RunID string
	// Agents keeps what agents asked for.
	Agents bool
	// PipelineID keeps the changes of one pipeline, whatever it was called when they were asked for.
	PipelineID string
	// Search looks in the summary and the target.
	Search string
	// Waiting keeps only what the person looking may still approve.
	Waiting bool
	// Ready keeps of those only what they may approve now, which leaves out a change on hold. How many there are is then found by asking of each, since no query can say.
	Ready bool
	// FollowUp keeps only what somebody still has to follow up on.
	FollowUp bool
	Limit    int
	Offset   int

	// id keeps one change only.
	id string
}

// viewer is who is looking: an admin sees every change and anyone else the ones they asked for or may approve.
type viewer struct {
	kind  string
	id    string
	admin bool
	// task limits what is seen to one task's changes, for a caller that is nobody in particular.
	task string
	// shared is set for someone who asks where others read the answer. They then see only what was asked for in conversation, and what agents asked for where those others may read all that agents do.
	shared       bool
	conversation string
	agents       bool
	// assets is whether they may view assets, without which nothing the catalog said of a change is shown.
	assets bool
}

type conversationKey struct{}

// InConversation says which conversation with the assistant ctx is about. Someone who asks where others read the answer sees the changes of that conversation, and not those they asked for elsewhere.
func InConversation(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, conversationKey{}, id)
}

func (s *Service) viewerOf(ctx context.Context, by auth.Principal) (viewer, error) {
	if by == nil || !by.HasPermission("tool", "use") {
		return viewer{}, denied("You need permission to use tools.")
	}
	v := viewer{kind: string(by.Type()), id: by.ID(), admin: s.deps.People.SeesAll(by), assets: by.HasPermission("assets", "view")}
	if auth.IsNarrowed(by) {
		v.shared, v.agents = true, by.HasPermission("tasks", "read")
		v.conversation, _ = ctx.Value(conversationKey{}).(string)
	}
	return v, nil
}

func (v viewer) isPerson() bool { return v.kind == string(auth.PrincipalTypeUser) }

func (s *Service) where(ctx context.Context, v viewer, f Filter) (string, []any, error) {
	args := []any{v.id, v.kind}
	arg := func(a any) string {
		args = append(args, a)
		return fmt.Sprintf("$%d", len(args))
	}
	conds := []string{`($1 <> '' AND $2 <> '')`}
	if v.task != "" {
		// Whoever asked has checked access to the task already. $1 and $2 are named so that Postgres knows their type.
		conds = []string{`$1 = '' AND $2 = ''`, `p.task_id::text = ` + arg(v.task)}
	}
	approvable := "false"
	if v.isPerson() && (!v.admin || f.Waiting) {
		pool, err := s.deps.People.Approvable(ctx, v.id, arg)
		if err != nil {
			return "", nil, fmt.Errorf("working out which changes someone may approve: %w", err)
		}
		named, err := s.namedFor(ctx, v.id, f)
		if err != nil {
			return "", nil, err
		}
		approvable = `(jsonb_array_length(p.approvers) = 0 AND (` + pool + `)) OR p.id = ANY(` + arg(named) + `::uuid[])`
	}
	if !v.admin && v.task == "" {
		conds = append(conds, `((p.run_as_type = $2 AND p.run_as_id = $1) OR (`+approvable+`))`)
	}
	if v.shared && !v.admin {
		here := `p.origin IN (SELECT 'chat_turn:' || t.id FROM assistant_turns t WHERE t.conversation_id::text = ` + arg(v.conversation) + `)`
		if v.agents {
			here += ` OR p.origin LIKE 'task\_run:%'`
		}
		conds = append(conds, `(`+here+`)`)
	}
	if f.id != "" {
		conds = append(conds, `p.id::text = `+arg(f.id))
	}
	if f.TaskID != "" {
		conds = append(conds, `p.task_id::text = `+arg(f.TaskID))
	}
	if f.RunID != "" {
		conds = append(conds, `p.run_id::text = `+arg(f.RunID))
	}
	if f.Agents {
		conds = append(conds, `p.origin LIKE 'task\_run:%'`)
	}
	if f.PipelineID != "" {
		conds = append(conds, `p.pipeline_id::text = `+arg(f.PipelineID))
	}
	if f.FollowUp {
		conds = append(conds, `p.follow_up = 'open'`)
	}
	if len(f.Status) > 0 {
		conds = append(conds, `p.status = ANY(`+arg(f.Status)+`)`)
	}
	if search := strings.TrimSpace(f.Search); search != "" {
		n := arg("%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(search) + "%")
		conds = append(conds, `(p.plan->>'summary' ILIKE `+n+` OR p.target ILIKE `+n+`)`)
	}
	if f.Waiting {
		conds = append(conds, `$2 = 'user' AND p.status IN ('pending', 'approving') AND p.expires_at > NOW()
			AND NOT EXISTS (SELECT 1 FROM task_action_approvals ap WHERE ap.proposal_id = p.id AND ap.user_id::text = $1)
			AND NOT (p.approval_rule = 'two_people' AND p.origin LIKE 'task\_run:%' AND p.run_as_type = 'user' AND p.run_as_id = $1)
			AND (`+approvable+`)`)
	}
	return `WHERE ` + strings.Join(conds, ` AND `), args, nil
}

// mayReadTask reports whether by may read everything a task did.
func (s *Service) mayReadTask(ctx context.Context, by auth.Principal, taskID string) (bool, error) {
	if auth.IsNarrowed(by) && !by.HasPermission("tasks", "read") {
		return false, nil
	}
	s.guardMu.RLock()
	r, ok := s.guards[OriginTaskRun].(TaskReader)
	s.guardMu.RUnlock()
	if !ok || taskID == "" {
		return false, nil
	}
	may, err := r.MayReadTask(ctx, by, taskID)
	if err != nil {
		return false, fmt.Errorf("working out who may read what an agent did: %w", err)
	}
	return may, nil
}

// Get returns a change to someone who asked for it, may approve it, may read the task that asked for it or is an admin, and ErrNotFound to anyone else.
func (s *Service) Get(ctx context.Context, by auth.Principal, id string) (*Proposal, error) {
	v, err := s.viewerOf(ctx, by)
	if err != nil {
		return nil, err
	}
	p, err := s.get(ctx, v, id)
	if !errors.Is(err, ErrNotFound) {
		return p, err
	}
	var task string
	if err := s.db.QueryRow(ctx, `SELECT COALESCE(task_id::text, '') FROM task_action_proposals WHERE id::text = $1`, id).Scan(&task); errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, fmt.Errorf("reading a change: %w", err)
	}
	may, err := s.mayReadTask(ctx, by, task)
	if err != nil {
		return nil, err
	}
	if !may {
		return nil, ErrNotFound
	}
	return s.get(ctx, viewer{task: task, assets: v.assets}, id)
}

func (s *Service) get(ctx context.Context, v viewer, id string) (*Proposal, error) {
	where, args, err := s.where(ctx, v, Filter{id: id})
	if err != nil {
		return nil, err
	}
	p, err := scanProposal(s.db.QueryRow(ctx, `SELECT `+proposalColumns+` FROM task_action_proposals p `+where, args...))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading a change: %w", err)
	}
	return p, s.present(ctx, v, []*Proposal{p})
}

// viewed returns a change to a person who has just acted on it.
func (s *Service) viewed(ctx context.Context, who Person, id string) (*Proposal, error) {
	p, err := s.load(ctx, id)
	if err != nil {
		return nil, err
	}
	return p, s.present(ctx, viewer{kind: string(auth.PrincipalTypeUser), id: who.userID, assets: who.views}, []*Proposal{p})
}

// List returns the changes someone may see, newest first or for f.Ready the most urgent, and how many there are.
func (s *Service) List(ctx context.Context, by auth.Principal, f Filter) ([]*Proposal, int, error) {
	v, err := s.viewerOf(ctx, by)
	if err != nil {
		return nil, 0, err
	}
	return s.list(ctx, v, f)
}

// ListForTask returns a task's changes, newest first, and how many there are. It does no check of its own: call it only for someone already found to have access to the task. Nothing in it says what a person may approve, so CanApprove is never set and f.Waiting is refused; List with Filter.TaskID answers that.
func (s *Service) ListForTask(ctx context.Context, taskID string, f Filter) ([]*Proposal, int, error) {
	if taskID == "" {
		return nil, 0, errors.New("a task's changes need the task's id")
	}
	if f.Waiting || f.Ready {
		return nil, 0, errors.New("what waits for someone needs to know who is looking")
	}
	return s.list(ctx, viewer{task: taskID}, f)
}

func (s *Service) list(ctx context.Context, v viewer, f Filter) ([]*Proposal, int, error) {
	for _, st := range f.Status {
		if !slices.Contains(Statuses, st) {
			return nil, 0, refused("The status must be one of %s.", strings.Join(Statuses, ", "))
		}
	}
	if f.Limit <= 0 || f.Limit > 100 {
		f.Limit = 25
	}
	if f.Ready {
		return s.ready(ctx, v, f)
	}
	where, args, err := s.where(ctx, v, f)
	if err != nil {
		return nil, 0, err
	}
	var total int
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM task_action_proposals p `+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("counting changes: %w", err)
	}
	n := len(args)
	rows, err := s.db.Query(ctx, `SELECT `+proposalColumns+` FROM task_action_proposals p `+where+fmt.Sprintf(` ORDER BY p.proposed_at DESC, p.id LIMIT $%d OFFSET $%d`, n+1, n+2), append(args, f.Limit, max(f.Offset, 0))...)
	if err != nil {
		return nil, 0, fmt.Errorf("listing changes: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (*Proposal, error) { return scanProposal(r) })
	if err != nil {
		return nil, 0, fmt.Errorf("listing changes: %w", err)
	}
	return out, total, s.present(ctx, v, out)
}

// ready lists what someone may approve now. All that waits for them is read, which is few: a change waits a day at most.
func (s *Service) ready(ctx context.Context, v viewer, f Filter) ([]*Proposal, int, error) {
	f.Waiting = true
	where, args, err := s.where(ctx, v, f)
	if err != nil {
		return nil, 0, err
	}
	rows, err := s.db.Query(ctx, `SELECT `+proposalColumns+` FROM task_action_proposals p `+where+` ORDER BY p.proposed_at DESC, p.id`, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("listing changes: %w", err)
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (*Proposal, error) { return scanProposal(r) })
	if err != nil {
		return nil, 0, fmt.Errorf("listing changes: %w", err)
	}
	if err := loadApprovals(ctx, s.db, all); err != nil {
		return nil, 0, err
	}
	facts, out := s.listFacts(ctx, all), []*Proposal{}
	for _, p := range all {
		st, err := s.couldApprove(ctx, facts, v, p)
		if err != nil {
			return nil, 0, err
		}
		if st != nil {
			out = append(out, p)
		}
	}
	if err := s.mostUrgentFirst(ctx, facts, v, out); err != nil {
		return nil, 0, err
	}
	from := min(max(f.Offset, 0), len(out))
	page := out[from:min(from+f.Limit, len(out))]
	return page, len(out), s.presentWith(ctx, facts, v, page)
}

// mostUrgentFirst puts what names the viewer before what names a team of theirs and what anyone may approve last, and of each what runs out first.
func (s *Service) mostUrgentFirst(ctx context.Context, f *facts, v viewer, ps []*Proposal) error {
	rank := make(map[string]int, len(ps))
	for _, p := range ps {
		voters, err := f.electorate(ctx, p)
		if err != nil {
			return err
		}
		switch {
		case len(voters.named) == 0:
			rank[p.ID] = 2
		case !slices.ContainsFunc(voters.named, func(a ApproverRef) bool { return a.Type == ApproverUser && a.ID == v.id }):
			rank[p.ID] = 1
		}
	}
	ends := func(p *Proposal) time.Time {
		if p.ApprovalExpiresAt != nil {
			return *p.ApprovalExpiresAt
		}
		return p.ExpiresAt
	}
	slices.SortStableFunc(ps, func(a, b *Proposal) int { return cmp.Or(cmp.Compare(rank[a.ID], rank[b.ID]), ends(a).Compare(ends(b))) })
	return nil
}

// couldApprove is where v's approval of p would leave it, nil when v may not give one now. What cannot be told now cannot be approved now.
func (s *Service) couldApprove(ctx context.Context, f *facts, v viewer, p *Proposal) (*standing, error) {
	voters, err := f.electorate(ctx, p)
	if err != nil {
		return nil, err
	}
	if !v.isPerson() || p.Version == "" {
		return nil, nil //nolint:nilnil // nobody to approve it is an answer
	}
	sa, err := f.couldRun(ctx, p)
	if err != nil {
		return nil, nil //nolint:nilnil,nilerr // what stops it is told by Can
	}
	st, err := standingOf(p, voters, sa, Person{userID: v.id}, s.now().UTC())
	if err != nil {
		return nil, nil //nolint:nilnil,nilerr // as above
	}
	return st, nil
}

// Counts returns how many of the changes someone may see are in each status, whatever f's own status.
func (s *Service) Counts(ctx context.Context, by auth.Principal, f Filter) (map[string]int, error) {
	v, err := s.viewerOf(ctx, by)
	if err != nil {
		return nil, err
	}
	return s.counts(ctx, v, f)
}

// CountsForTask returns how many of a task's changes are in each status, whatever f's own status. Like ListForTask it does no check of its own.
func (s *Service) CountsForTask(ctx context.Context, taskID string, f Filter) (map[string]int, error) {
	if taskID == "" {
		return nil, errors.New("a task's changes need the task's id")
	}
	if f.Waiting || f.Ready {
		return nil, errors.New("what waits for someone needs to know who is looking")
	}
	return s.counts(ctx, viewer{task: taskID}, f)
}

func (s *Service) counts(ctx context.Context, v viewer, f Filter) (map[string]int, error) {
	if f.Ready {
		return nil, errors.New("what someone may approve now is listed, not counted by status")
	}
	f.Status = nil
	where, args, err := s.where(ctx, v, f)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `SELECT p.status, COUNT(*) FROM task_action_proposals p `+where+` GROUP BY p.status`, args...)
	if err != nil {
		return nil, fmt.Errorf("counting changes: %w", err)
	}
	out := map[string]int{}
	var (
		st string
		n  int
	)
	if _, err := pgx.ForEachRow(rows, []any{&st, &n}, func() error { out[st] = n; return nil }); err != nil {
		return nil, fmt.Errorf("counting changes: %w", err)
	}
	return out, nil
}

// present fills in what depends on who is looking and on how things are now. It only advises: Approve works everything out again.
func (s *Service) present(ctx context.Context, v viewer, ps []*Proposal) error {
	if err := loadApprovals(ctx, s.db, ps); err != nil {
		return err
	}
	return s.presentWith(ctx, s.listFacts(ctx, ps), v, ps)
}

// presentWith is present for changes whose approvals are loaded.
func (s *Service) presentWith(ctx context.Context, f *facts, v viewer, ps []*Proposal) error {
	if !v.assets {
		defer func() {
			for _, p := range ps {
				p.PathEvidence, p.TargetMRN, p.ForTarget = []Evidence{}, "", ""
			}
		}()
	}
	voters := make([]*electorate, len(ps))
	for i, p := range ps {
		p.Undoable = undoable(p) == nil
		p.NeedsRecentSignIn = NeedsRecentSignIn(p.Risk, p.Reversibility)
		if !isOpen(p.Status) || !p.ExpiresAt.After(s.now()) {
			continue
		}
		var err error
		if voters[i], err = f.electorate(ctx, p); err != nil {
			return err
		}
		// Asked while p is as it was saved
		st, err := s.couldApprove(ctx, f, v, p)
		if err != nil {
			return err
		}
		if st != nil {
			p.CanApprove = true
			if st.rule == RuleSoleAdmin {
				p.ConfirmName = confirmName(p)
			}
		}
	}
	for i, p := range ps {
		if voters[i] != nil {
			p.Approvers = slices.Clone(voters[i].named)
		}
	}
	if err := nameApprovers(ctx, s.db, ps); err != nil {
		return err
	}
	for i, p := range ps {
		if voters[i] == nil {
			continue
		}
		all := voters[i].all
		if p.Risk >= int(pluginsdk.RiskDestructive) {
			var err error
			if p.ApproverRecord, err = f.approverRecord(ctx, p, all); err != nil {
				return err
			}
		}
		// More people than when it was planned means two of them. Fewer changes nothing until it is planned again.
		if p.ApprovalRule == RuleSoleAdmin && len(active(all)) >= 2 {
			p.ApprovalRule = RuleTwoPeople
		}
		p.ApprovalsRequired = needed(p.ApprovalRule, p.approvalsFloor)
		p.WaitsFor = f.waitsFor(ctx, p, all)
	}
	return nil
}

// waitsFor names who of all could still approve p. Only its runner's policy can narrow that further, so without its report everyone else is named.
func (f *facts) waitsFor(ctx context.Context, p *Proposal, all []Member) []string {
	var policy pluginserve.ToolSummary
	if sa, err := f.tool(ctx, p.Source, p.Action); err == nil {
		policy = sa.policy
	}
	out := []string{}
	for _, m := range active(all) {
		if decider(p, m, p.ApprovalRule, policy) != nil || slices.ContainsFunc(p.Approvals, func(a Approval) bool { return a.UserID == m.ID }) {
			continue
		}
		out = append(out, cmp.Or(m.Name, m.Username))
	}
	return out
}
