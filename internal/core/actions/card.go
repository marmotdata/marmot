package actions

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// Card is what someone needs to know of a change before they decide, in the order they need it. The console, chat and MCP all show this one, so none of them says more or less than another. A list of changes leaves it out.
type Card struct {
	// What is what the plugin says it would do.
	What string `json:"what"`
	// How is the way it reaches its target and what else manages that, in words. Proposal.PathEvidence is what they rest on.
	How        string      `json:"how"`
	Dependents *Dependents `json:"dependents,omitempty"`
	Owners     []string    `json:"owners"`
	Risk       string      `json:"risk"`
	Undo       string      `json:"undo"`
}

// Dependents is what the catalog says depends directly on an asset. It lists maxDependents and Count counts them all. A card without it means Marmot cannot tell which asset the change is about, which is not the same as none.
type Dependents struct {
	Count  int         `json:"count"`
	Assets []CardAsset `json:"assets"`
	// Unsure is how many more are linked to it in a way that does not say which depends on which.
	Unsure int `json:"unsure,omitempty"`
}

// Edges are stored from source to target, and which end depends on the other goes by the type. One that is in none of these is counted as unsure, so that an unknown link is never taken for none.
var (
	targetDepends  = []string{"", "AGENT_LOOKUP", "CREATES", "DATA_QUERY", "DEPENDS_ON", "DEPLOYS", "DIRECT", "DLQ", "FEEDS", "PRODUCES", "RUNS", "TRIGGERS", "VIEW_OF"}
	sourceDepends  = []string{"EXPOSES", "FOREIGN_KEY", "REFERENCES"}
	neitherDepends = []string{"CONTAINS"}
)

// CardAsset is an asset a card names.
type CardAsset struct {
	MRN  string `json:"mrn"`
	Name string `json:"name"`
}

const maxDependents = 5

// Card builds p's card for by, who was shown p already. What the catalog holds is left out for someone who may not view assets.
func (s *Service) Card(ctx context.Context, by auth.Principal, p *Proposal) (*Card, error) {
	c := &Card{What: p.Summary, How: howOf(p), Owners: []string{}, Risk: riskWords(p.Risk), Undo: s.undoWords(ctx, p)}
	about := p.TargetMRN
	if p.Path == PathSource {
		about = p.ForTarget
	}
	if by == nil || !by.HasPermission("assets", "view") {
		if p.Path == PathDirect {
			c.How = "Directly. You may not view assets, so what manages this and what depends on it is not shown."
		}
		return c, nil
	}
	if about == "" {
		return c, nil
	}
	rows, err := s.db.Query(ctx, `
		WITH linked AS (
			SELECT target_mrn AS mrn, UPPER(TRIM(type)) = ANY($2::text[]) AS depends, UPPER(TRIM(type)) = ANY($3::text[] || $4::text[]) AS known FROM lineage_edges WHERE source_mrn = $1
			UNION ALL SELECT source_mrn, UPPER(TRIM(type)) = ANY($3::text[]), UPPER(TRIM(type)) = ANY($2::text[] || $4::text[]) FROM lineage_edges WHERE target_mrn = $1),
		each AS (SELECT a.mrn, a.name, bool_or(l.depends) AS depends, bool_or(NOT l.depends AND NOT l.known) AS unsure FROM linked l JOIN assets a ON a.mrn = l.mrn WHERE a.mrn <> $1 GROUP BY a.mrn, a.name)
		SELECT mrn, name, COUNT(*) FILTER (WHERE depends) OVER (), COUNT(*) FILTER (WHERE unsure AND NOT depends) OVER (), depends FROM each WHERE depends OR unsure
		ORDER BY depends DESC, name, mrn LIMIT $5`, about, targetDepends, sourceDepends, neitherDepends, maxDependents)
	if err != nil {
		return nil, fmt.Errorf("reading what depends on a change's target: %w", err)
	}
	deps := &Dependents{Assets: []CardAsset{}}
	var (
		a       CardAsset
		depends bool
	)
	if _, err := pgx.ForEachRow(rows, []any{&a.MRN, &a.Name, &deps.Count, &deps.Unsure, &depends}, func() error {
		if !depends {
			return nil
		}
		deps.Assets = append(deps.Assets, CardAsset{MRN: a.MRN, Name: cleanLine(a.Name, 255)})
		return nil
	}); err != nil {
		return nil, fmt.Errorf("reading what depends on a change's target: %w", err)
	}
	c.Dependents = deps
	rows, err = s.db.Query(ctx, `
		SELECT COALESCE(t.name, NULLIF(u.name, ''), u.username) AS name FROM asset_owners o JOIN assets a ON a.id = o.asset_id
			LEFT JOIN users u ON u.id = o.user_id LEFT JOIN teams t ON t.id = o.team_id
		WHERE a.mrn = $1 AND COALESCE(t.name, u.username) IS NOT NULL ORDER BY 1`, about)
	if err != nil {
		return nil, fmt.Errorf("reading who owns a change's target: %w", err)
	}
	owners, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("reading who owns a change's target: %w", err)
	}
	for _, o := range owners {
		c.Owners = append(c.Owners, cleanLine(sensitivity.NoAddress(o), 255))
	}
	return c, nil
}

// howOf says no more than is known: that nothing in the catalog manages an asset does not mean that nothing does.
func howOf(p *Proposal) string {
	switch {
	case p.Path == PathSource:
		return "Through " + targetRepository(p.Target) + ", which defines what it is for."
	case p.Path == PathBreakGlass:
		return "Directly, round whatever manages it, which may undo this. To keep it, the same change has to be made where its target is defined."
	case p.Path == "":
		return ""
	case p.TargetMRN == "":
		return "Directly. Marmot cannot tell which asset this is, so it does not know what manages it or depends on it."
	case p.ManagedByOther():
		return "Directly, and whatever manages it may undo this."
	case !slices.ContainsFunc(p.PathEvidence, func(e Evidence) bool { return e.About == p.TargetMRN }):
		return "Directly. The catalog names nothing that manages it."
	}
	return "Directly."
}

// undoWords says whether p can be put back, before it runs and after.
func (s *Service) undoWords(ctx context.Context, p *Proposal) string {
	if p.OutcomeUnknown {
		return "Nobody can say whether it ran, so Marmot cannot undo it."
	}
	if !isOpen(p.Status) && !slices.Contains([]string{StatusExecuting, StatusSucceeded, StatusUndone}, p.Status) {
		return "It did not run as planned, so there is nothing for Marmot to undo."
	}
	switch pluginsdk.Reversibility(p.Reversibility) {
	case pluginsdk.ReversibilitySelfHealing:
		return "Nothing to undo: it recovers by itself."
	case pluginsdk.ReversibilityReversible:
	default:
		return "Cannot be undone."
	}
	if p.Status == StatusSucceeded || p.Status == StatusUndone {
		if err := undoable(p); err != nil {
			return sentenceOf(err)
		}
	}
	sa, err := s.lookup(ctx, p.Source, p.Action)
	if err != nil || sa.spec.Inverse == "" {
		return "Its plugin says it can be undone."
	}
	if on, err := s.deps.Switches.ToolOn(ctx, p.Source, sa.spec.Inverse); err == nil && !on {
		return "Can only be undone once " + strings.ReplaceAll(sa.spec.Inverse, "_", " ") + " is switched on for this pipeline."
	}
	return "Can be undone afterwards."
}

func sentenceOf(err error) string {
	s := cleanLine(err.Error(), 500)
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + strings.TrimSuffix(s[1:], ".") + "."
}

// Lines is the card as text, one fact to a line, for chat and MCP. It holds names and words from outside Marmot, which the caller quotes or escapes as it does any other.
func (c *Card) Lines(p *Proposal) []string {
	var out []string
	add := func(label, text string) {
		if text != "" {
			out = append(out, label+": "+text)
		}
	}
	if isOpen(p.Status) {
		add("A person must look because", p.ApprovalReason)
	}
	add("How", c.How)
	for _, e := range p.PathEvidence {
		if e.About == p.TargetMRN {
			add("Known from the catalog", e.Says)
		} else {
			add("Known from the catalog of "+e.About, e.Says)
		}
	}
	if d := c.Dependents; d != nil {
		names := make([]string, 0, len(d.Assets)+1)
		for _, a := range d.Assets {
			names = append(names, a.Name)
		}
		if more := d.Count - len(d.Assets); more > 0 {
			names = append(names, fmt.Sprintf("%d more", more))
		}
		switch {
		case len(names) > 0:
			add("Depends on it", listed(names))
		case d.Unsure == 0:
			add("Depends on it", "nothing in the catalog")
		}
		if d.Unsure > 0 {
			add("May depend on it", fmt.Sprintf("%d more linked to it in the catalog", d.Unsure))
		}
	}
	if len(c.Owners) > 0 {
		add("Owner", listed(c.Owners))
	}
	for _, a := range p.Approvals {
		if a.Reason != "" {
			add("Why "+a.Name+" approved it", a.Reason)
		}
	}
	add("Risk", c.Risk)
	add("Undo", c.Undo)
	if p.FollowUp == FollowUpOpen {
		add("Still to do", "make the same change where its target is defined")
	}
	return out
}
