package actions

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// Card is what someone needs to know of a change before they decide, in the order they need it. The console, chat and MCP all show this one, so none of them says more or less than another.
type Card struct {
	// What is what the plugin says it would do.
	What string `json:"what"`
	// How is the way it reaches its target and what else manages that, in words. Proposal.PathEvidence is what they rest on.
	How string `json:"how"`
	// Dependents is absent when Marmot cannot tell which asset the change is about, which is not the same as none.
	Dependents *Dependents `json:"dependents,omitempty"`
	Owners     []string    `json:"owners"`
	Risk       string      `json:"risk"`
	Undo       string      `json:"undo"`
}

// Dependents is what the catalog says depends directly on an asset. It lists maxDependents and Count counts them all.
type Dependents struct {
	Count  int         `json:"count"`
	Assets []CardAsset `json:"assets"`
}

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
	if about == "" || by == nil || !by.HasPermission("assets", "view") {
		return c, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT mrn, name, COUNT(*) OVER () FROM assets WHERE mrn IN (SELECT target_mrn FROM lineage_edges WHERE source_mrn = $1 AND target_mrn <> $1 AND type <> 'CONTAINS')
		ORDER BY name, mrn LIMIT $2`, about, maxDependents)
	if err != nil {
		return nil, fmt.Errorf("reading what depends on a change's target: %w", err)
	}
	deps := &Dependents{Assets: []CardAsset{}}
	var a CardAsset
	if _, err := pgx.ForEachRow(rows, []any{&a.MRN, &a.Name, &deps.Count}, func() error {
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
	case p.Path == "":
		return ""
	case p.ManagedByOther():
		return "Directly, and whatever manages it may undo this."
	case p.TargetMRN == "":
		return "Directly. Marmot cannot tell which asset this is, so it does not know what manages it or depends on it."
	case len(p.PathEvidence) == 0:
		return "Directly. The catalog names nothing that manages it."
	}
	return "Directly."
}

// undoWords says whether p can be put back, before it runs and after.
func (s *Service) undoWords(ctx context.Context, p *Proposal) string {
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
	add("How", c.How)
	for _, e := range p.PathEvidence {
		add("Known from the catalog", e.Says)
	}
	if d := c.Dependents; d != nil {
		names := make([]string, 0, len(d.Assets)+1)
		for _, a := range d.Assets {
			names = append(names, a.Name)
		}
		if more := d.Count - len(d.Assets); more > 0 {
			names = append(names, fmt.Sprintf("%d more", more))
		}
		if len(names) == 0 {
			add("Depends on it", "nothing in the catalog")
		} else {
			add("Depends on it", listed(names))
		}
	}
	if len(c.Owners) > 0 {
		add("Owner", listed(c.Owners))
	}
	add("Risk", c.Risk)
	add("Undo", c.Undo)
	return out
}
