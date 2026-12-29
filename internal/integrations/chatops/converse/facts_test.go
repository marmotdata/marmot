package converse

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/discord"
	"github.com/marmotdata/marmot/internal/integrations/slack"
	"github.com/marmotdata/marmot/internal/integrations/telegram"
)

// deployment puts one in the catalog that the pipeline prod found.
func (a *approving) deployment(name, metadata string) string {
	a.t.Helper()
	id, mrn := uuid.NewString(), "mrn://asset/deployment/kubernetes/"+name
	a.exec(`INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by) VALUES ($1, $2, $3, 'Deployment', '{Kubernetes}', $4::jsonb, 'test')`, id, name, mrn, metadata)
	a.exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT $1, id FROM ingestion_schedules WHERE name = 'prod'`, id)
	return mrn
}

func TestAnApproverReadsTheWholeCardInADirectMessage(t *testing.T) {
	a := withTools(t)
	a.proposes("bob", "scale")
	body := chat.Visible(a.theirCard("alice").Card.Body, "")
	assert.Contains(t, body, "How: Directly. Marmot cannot tell which asset this is, so it does not know what manages it or depends on it.")
	assert.NotContains(t, body, "nothing that Marmot knows of")

	a = withTools(t)
	web, checkout := a.deployment("shop/web", `{"managed_by": [{"manager": "helm", "name": "web"}]}`), a.deployment("shop/checkout_*all*", `{}`)
	event := uuid.NewString()
	a.exec(`INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES ($1, NOW(), 'COMPLETE', '{}')`, event)
	a.exec(`INSERT INTO lineage_edges (id, source_mrn, target_mrn, event_id, type) VALUES ($1, $2, $3, $4, 'DEPENDS_ON')`, uuid.NewString(), web, checkout, event)
	a.proposes("bob", "scale")
	card := a.theirCard("alice")
	seen := chat.Visible(card.Card.Body, "")
	for _, want := range []string{"How: Directly, and whatever manages it may undo this.", "Known from the catalog: Helm (web) manages it", `Depends on it: "shop/checkout_*all*"`, "Risk: Can cost money or interrupt work", "Undo: Can be undone afterwards."} {
		assert.Contains(t, seen, want)
	}
	assert.NotEmpty(t, buttonOf(card, "Approve"))
}

// The most a card can say leaves room for a small change on every platform, and none is approved where a part of it is left out.
func TestTheFactsOfACardFitEveryPlatform(t *testing.T) {
	long := strings.Repeat("a_*", 200)
	names := make([]actions.CardAsset, 5)
	for i := range names {
		names[i].Name = strings.Repeat("n", 253)
	}
	card := &actions.Card{How: "Directly, and whatever manages it may undo this.", Dependents: &actions.Dependents{Count: 9, Unsure: 2, Assets: names}, Owners: []string{long}, Risk: "Can cost money or interrupt work", Undo: "Can be undone afterwards."}
	p := &actions.Proposal{Status: actions.StatusPending, Path: actions.PathDirect, TargetMRN: "a", ApprovalReason: "Read customers.email", PathEvidence: []actions.Evidence{{About: "a", Says: long}}, Params: map[string]any{"replicas": 3}, Target: "shop/web", Source: "prod"}
	for name, l := range map[string]chat.Limits{"slack": slack.New().Limits(), "discord": discord.New().Limits(), "telegram": telegram.New().Limits()} {
		t.Run(name, func(t *testing.T) {
			view := func(p *actions.Proposal) changeView {
				v := changeView{url: "https://marmot.example/actions/x", note: "Nothing has changed yet.", facts: factsOf(card, p), approve: newButton("c", pressProposal, "x", "v", "u", p.ExpiresAt)}
				v.title, v.brief, v.full = toolChange(p)
				return v
			}
			out, buttons := view(p).message(l, "https://marmot.example")
			require.NoError(t, chat.Fit(l, out))
			assert.Len(t, buttons, 1, "it can be approved here")
			assert.Contains(t, out.Card.Body, "Undo:")

			big := *p
			big.Plan = &actions.Plan{Diff: strings.Repeat("+ a line\n", 2000)}
			out, buttons = view(&big).message(l, "https://marmot.example")
			require.NoError(t, chat.Fit(l, out))
			assert.Empty(t, buttons)
			assert.Contains(t, out.Card.Body, tooLong)
			assert.Contains(t, out.Card.Body, "Undo:", "what is known of it is still said")
		})
	}
}
