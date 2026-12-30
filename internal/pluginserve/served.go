package pluginserve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/fault"
	pb "github.com/marmotdata/marmot/internal/pluginserve/proto"
)

// ServedTools is what a serving process reports at enrolment about one source's tools and triggers: the manifests its plugin process gave it, their digests as it computed them, and a summary of what its own policy allows. It is informative only. Marmot uses it to offer tools and show what they need, but the serving process enforces its own copy of the policy on every request, so a summary that is stale, wrong or forged can make Marmot ask for something that is refused, never make the process run it.
type ServedTools struct {
	Manifest       []pluginsdk.ToolSpec    `json:"manifest,omitempty"`
	ManifestDigest string                  `json:"manifest_digest,omitempty"`
	Triggers       []pluginsdk.TriggerSpec `json:"triggers,omitempty"`
	TriggersDigest string                  `json:"triggers_digest,omitempty"`
	Policy         PolicySummary           `json:"policy"`
	// NoQueries is set by Marmot when the process said that the source's plugin answers no data queries.
	NoQueries bool `json:"no_queries,omitempty"`
}

// PolicySummary is what the serving process's policy allows for one source, without the approvers' keys.
type PolicySummary struct {
	// ToolsAllowed is --allow-tools: without it nothing below runs.
	ToolsAllowed bool `json:"tools_allowed"`
	// PinnedManifest is the manifest digest the policy pins, when it pins one.
	PinnedManifest string           `json:"pinned_manifest,omitempty"`
	Tools          []ToolSummary    `json:"tools,omitempty"`
	Triggers       []TriggerSummary `json:"triggers,omitempty"`
	// ApprovalTrust is how the process trusts approvals: "marmot" for Marmot-signed. Empty when the policy has no approvals section, in which case every write that needs approval is refused.
	ApprovalTrust string `json:"approval_trust,omitempty"`
	// ApprovalMaxAge is the longest an approval may run before it expires.
	ApprovalMaxAge string `json:"approval_max_age,omitempty"`
	// SoleAdmin is set when the policy accepts a sole admin's approval in place of two people's for a tool of the highest risk.
	SoleAdmin bool `json:"sole_admin,omitempty"`
	// Standing is set when the policy accepts a standing approval, ApprovalRuleStanding. A runner older than those never sets it.
	Standing bool `json:"standing,omitempty"`
}

// ToolSummary is one tool the policy names on the source.
type ToolSummary struct {
	Name string `json:"name"`
	// Read is set for a tool that only reads, which never needs approval.
	Read bool `json:"read,omitempty"`
	// Approvals is how many distinct people must approve an execute.
	Approvals int `json:"approvals"`
	// Approvers narrows who may approve, by Marmot user id or name; empty means anyone Marmot names.
	Approvers []string `json:"approvers,omitempty"`
}

// TriggerSummary is one trigger the policy runs on the source.
type TriggerSummary struct {
	Name     string         `json:"name"`
	Params   map[string]any `json:"params,omitempty"`
	Cooldown string         `json:"cooldown"`
}

// maxServedToolsBytes bounds what one source's report may take in the enrolment and the database.
const maxServedToolsBytes = 256 << 10

// summarise builds the policy summary for source.
func (p *Policy) summarise(source string, allowTools bool, specs []pluginsdk.ToolSpec) PolicySummary {
	out := PolicySummary{ToolsAllowed: allowTools}
	if p == nil {
		return out
	}
	if p.Approvals != nil {
		out.ApprovalTrust = p.Approvals.Trust
		out.ApprovalMaxAge = p.Approvals.MaxAge.String()
		out.SoleAdmin = p.Approvals.SoleAdmin
		out.Standing = p.Approvals.Standing
	}
	sp := p.Sources[source]
	out.PinnedManifest = sp.Manifest
	for name, ap := range sp.Tools {
		s := ToolSummary{Name: name, Read: isReadTool(specs, name), Approvers: ap.Approvers}
		if !s.Read {
			s.Approvals = ap.need().required
			for _, former := range sp.formerNeeds(name) {
				s.Approvals = max(s.Approvals, former.required)
				if len(s.Approvers) == 0 {
					s.Approvers = former.approvers
				}
			}
		}
		out.Tools = append(out.Tools, s)
	}
	slices.SortFunc(out.Tools, func(a, b ToolSummary) int { return compareStrings(a.Name, b.Name) })
	for name, tp := range sp.Triggers {
		out.Triggers = append(out.Triggers, TriggerSummary{Name: name, Params: tp.Params, Cooldown: tp.Cooldown.String()})
	}
	slices.SortFunc(out.Triggers, func(a, b TriggerSummary) int { return compareStrings(a.Name, b.Name) })
	return out
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// servedTools is what this process reports for src at enrolment, or nil when it serves no tools or triggers for it. A plugin that cannot be asked for its manifest is reported without one rather than failing the enrolment, since queries do not depend on it.
func servedToolsFor(ctx context.Context, opts ServeOptions, src LocalSource) *ServedTools {
	if !opts.AllowTools || opts.PluginTools == nil {
		return nil
	}
	sp := opts.Policy.sourcePolicy(src.Name)
	if len(sp.Tools) == 0 && len(sp.Triggers) == 0 {
		return nil
	}
	out := &ServedTools{}
	specs, err := opts.PluginTools.ToolManifest(ctx, src.PluginID)
	if err != nil {
		log.Warn().Err(err).Str("source", src.Name).Msg("Could not read the plugin's tool manifest to report it")
	} else {
		out.Manifest, out.ManifestDigest = specs, pluginsdk.ManifestDigest(specs)
	}
	if len(sp.Triggers) > 0 && opts.Watcher != nil {
		triggers, err := opts.Watcher.TriggerManifest(ctx, src.PluginID)
		if err != nil {
			log.Warn().Err(err).Str("source", src.Name).Msg("Could not read the plugin's trigger manifest to report it")
		} else {
			out.Triggers, out.TriggersDigest = triggers, pluginsdk.TriggersDigest(triggers)
		}
	}
	out.Policy = opts.Policy.summarise(src.Name, opts.AllowTools, specs)
	return out
}

func (p *Policy) sourcePolicy(source string) SourcePolicy {
	if p == nil {
		return SourcePolicy{}
	}
	return p.Sources[source]
}

// checkServedTools vets a report at enrolment. Marmot stores it to show people, so it must at least be what a plugin could have said: manifests the SDK accepts, digests that match them, and a bounded size. Anything else refuses the enrolment, so a serving process that sends nonsense is told at once.
func checkServedTools(name string, sa *ServedTools) error {
	if sa == nil {
		return nil
	}
	data, err := json.Marshal(sa)
	if err != nil || len(data) > maxServedToolsBytes {
		return fmt.Errorf("%w: source %q: its tools report is too large", ErrInvalidEnrolment, name)
	}
	if len(sa.Manifest) > 0 || sa.ManifestDigest != "" {
		if err := pluginsdk.ValidateManifest(sa.Manifest); err != nil {
			return fmt.Errorf("%w: source %q: tool manifest: %v", ErrInvalidEnrolment, name, err)
		}
		if pluginsdk.ManifestDigest(sa.Manifest) != sa.ManifestDigest {
			return fmt.Errorf("%w: source %q: the tool manifest does not match its digest", ErrInvalidEnrolment, name)
		}
	}
	if len(sa.Triggers) > 0 || sa.TriggersDigest != "" {
		if err := pluginsdk.ValidateTriggers(sa.Triggers); err != nil {
			return fmt.Errorf("%w: source %q: trigger manifest: %v", ErrInvalidEnrolment, name, err)
		}
		if pluginsdk.TriggersDigest(sa.Triggers) != sa.TriggersDigest {
			return fmt.Errorf("%w: source %q: the trigger manifest does not match its digest", ErrInvalidEnrolment, name)
		}
	}
	return nil
}

// ServedTools returns what the serving process for source last reported about its tools and triggers, and whether it is connected now to a replica that answers. It reads the newest enrolment of the source's owner, preferring one with a live session. The report is informative only: see ServedTools. It returns ErrNoToolsAllowed when the process that is connected reported none, and ErrNotConnected when none is connected and no enrolment of the source's owner has reported one.
func (h *Hub) ServedTools(ctx context.Context, source string) (*ServedTools, bool, error) {
	owner, err := h.owners(ctx, source)
	if err != nil {
		return nil, false, err
	}
	served, connected, err := h.store.servedTools(ctx, source, owner, sessionFreshness)
	if err != nil {
		return nil, false, err
	}
	if connected {
		if connected, err = h.answered(ctx, source, owner); err != nil {
			return nil, false, err
		}
	}
	switch {
	case served != nil:
		return served, connected, nil
	case connected:
		return nil, false, ErrNoToolsAllowed
	}
	return nil, false, ErrNotConnected
}

// answered reports whether a serving process for source can be sent something from here: one connected here answers, or another replica that says it holds one does. A replica that was killed leaves its sessions behind, and they look live until their last heartbeat is old.
func (h *Hub) answered(ctx context.Context, source string, owner Owner) (bool, error) {
	if s := h.localSession(source, owner); s != nil && s.answers(ctx, peerDialTimeout) {
		return true, nil
	}
	replicas, err := h.store.remoteReplicas(ctx, source, owner.Type, owner.ID, h.replicaID, sessionFreshness)
	if err != nil {
		return false, err
	}
	// All at once, so one that is gone does not hold up the one that took over from it.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	up := make(chan bool, len(replicas))
	for _, r := range replicas {
		go func() {
			var answers bool
			defer func() { up <- answers }()
			defer fault.Caught(fault.About{"replica": r.address}, "Asking another Marmot for a serving plugin failed")
			conn, err := h.peerConn(r.address)
			answers = err == nil && peerAnswers(ctx, conn, source)
		}()
	}
	for range replicas {
		if <-up {
			return true, nil
		}
	}
	return false, nil
}

// peerAnswers asks the replica at the other end of conn whether its serving process for source answers. That the connection is up says nothing when the replica hangs.
func peerAnswers(ctx context.Context, conn *grpc.ClientConn, source string) bool {
	ctx, cancel := context.WithTimeout(ctx, peerDialTimeout)
	defer cancel()
	if err := reachPeer(ctx, conn); err != nil {
		return false
	}
	resp, err := pb.NewReplicaClient(conn).Answers(ctx, &pb.AnswersRequest{Source: source})
	// A replica from before it could be asked is there, which is all it can say while an upgrade runs.
	return resp.GetAnswers() || status.Code(err) == codes.Unimplemented
}

func (r *replicaService) Answers(ctx context.Context, req *pb.AnswersRequest) (*pb.AnswersResponse, error) {
	owner, err := r.hub.owners(ctx, req.Source)
	if err != nil {
		return nil, err
	}
	s := r.hub.localSession(req.Source, owner)
	return &pb.AnswersResponse{Answers: s != nil && s.answers(ctx, peerDialTimeout)}, nil
}

// answers reports whether the process at the other end answers within limit. A machine that went away closes nothing, so its connection looks open until its keepalive fails.
func (s *session) answers(ctx context.Context, limit time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	pong := make(chan bool, 1)
	go func() {
		answers := false
		defer func() { pong <- answers }()
		defer fault.Caught(nil, "Asking a serving plugin for an answer failed")
		_, err := s.mux.Ping()
		answers = err == nil
	}()
	select {
	case ok := <-pong:
		return ok
	case <-ctx.Done():
		return false
	}
}

// servedTools is the newest report of the source's owner, from an enrolment with a live session if there is one, and whether it has one. The report is nil when a process with a live session made none.
func (s *Store) servedTools(ctx context.Context, source string, owner Owner, freshness time.Duration) (*ServedTools, bool, error) {
	var data []byte
	var connected bool
	err := s.db.QueryRow(ctx,
		`SELECT e.served_tools -> $1,
		        EXISTS (SELECT 1 FROM plugin_serve_sessions s
		                 WHERE s.enrolment_id = e.id AND s.heartbeat_at > NOW() - $4::interval) AND e.expires_at > NOW() AS connected
		   FROM plugin_serve_enrolments e
		  WHERE $1 = ANY(e.sources) AND e.principal_type = $2 AND e.principal_id = $3
		  ORDER BY connected DESC, COALESCE(e.served_tools ? $1, FALSE) DESC, e.created_at DESC
		  LIMIT 1`,
		source, owner.Type, owner.ID, freshness.String()).Scan(&data, &connected)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, ErrNotConnected
	}
	if err != nil {
		return nil, false, fmt.Errorf("reading served tools for %s: %w", source, err)
	}
	if len(data) == 0 {
		return nil, connected, nil
	}
	var out ServedTools
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, false, fmt.Errorf("decoding served tools for %s: %w", source, err)
	}
	if out.NoQueries && out.ManifestDigest == "" && len(out.Triggers) == 0 && !out.Policy.ToolsAllowed {
		// Stored for what it says of queries alone
		return nil, connected, nil
	}
	return &out, connected, nil
}
