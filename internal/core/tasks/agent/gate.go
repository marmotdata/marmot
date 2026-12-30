package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/modelusage"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// What a run says to its model, each piece with where it came from, and what the gate decides about it. A piece nobody labels counts as sensitive, so a tool added without a label fails closed.

var (
	fromMarmot = sensitivity.Origin{Kind: sensitivity.Marmot}
	fromPerson = sensitivity.Origin{Kind: sensitivity.Person}
	// FromCatalog is what the catalog, a plugin's description of its tools or Marmot itself says, also in answer to a call that did not work.
	FromCatalog = sensitivity.Origin{Kind: sensitivity.Catalog}
)

// Untraced is text that cannot be traced to the catalog. why says what it is and never quotes it.
func Untraced(why string) sensitivity.Origin {
	return sensitivity.Origin{From: sensitivity.Held{Why: why}}
}

// WhyFailed is a plugin's own words for why one of its tools did not do what it was asked.
func WhyFailed(tool, source string) sensitivity.Origin {
	return Untraced(fmt.Sprintf("Was told why %s on %s failed", tool, source))
}

// mayRead reports whether the model the run is on now may be sent text from outside Marmot. It is for what a run can do without: text it needs is sent with its label, and the gate decides.
func (r *run) mayRead(ctx context.Context) bool {
	return r.cfg.MayRead == nil || r.cfg.MayRead(ctx, r.session.Connection().ID)
}

// Recorded is facts Marmot holds or a plugin's event carries, by the names of the fields of v, nested ones included.
func Recorded(v any) sensitivity.Origin {
	out := sensitivity.Origin{Kind: sensitivity.Record}
	raw, err := json.Marshal(v)
	if err != nil {
		return out
	}
	var read any
	if json.Unmarshal(raw, &read) != nil {
		return out
	}
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for name, inner := range v {
				out.Fields = append(out.Fields, name)
				walk(inner)
			}
		case []any:
			for _, inner := range v {
				walk(inner)
			}
		}
	}
	walk(read)
	return out
}

// pieces is a message under construction.
type pieces []modelconn.Piece

func (p *pieces) add(from sensitivity.Origin, text string) {
	if text != "" {
		*p = append(*p, modelconn.Piece{Text: text, From: from})
	}
}

func (p pieces) String() string {
	var b strings.Builder
	for _, one := range p {
		b.WriteString(one.Text)
	}
	return b.String()
}

// own is a turn in Marmot's words.
func own(text string) modelconn.Turn {
	return modelconn.Turn{Text: []modelconn.Piece{{Text: text, From: fromMarmot}}}
}

// said is where text comes from that repeats what the run already told its model or its model wrote.
func (r *run) said() sensitivity.Origin {
	return sensitivity.Origin{Kind: sensitivity.Derived, From: r.session.Holds()}
}

// Decided implements modelconn.DecisionLog: what the gate decides is a step of the run, in words and with its parts beside them.
func (r *run) Decided(ctx context.Context, d modelconn.Decision) {
	status := StepOK
	var text string
	switch d.Kind {
	case modelconn.DecisionAllowed:
		text = fmt.Sprintf("%s may have what this run holds: %s", placed(d.To), d.Why)
	case modelconn.DecisionSwitched:
		text = fmt.Sprintf("Switched from %s to %s: %s", placed(d.From), placed(d.To), d.Why)
	case modelconn.DecisionRefused:
		status, text = StepDenied, fmt.Sprintf("Not sent to %s: %s", placed(d.From), d.Why)
	case modelconn.DecisionPlanning:
		if text = d.Why; d.To.ID != "" {
			text = fmt.Sprintf("Went on with %s to decide on changes", placed(d.To))
		}
	case modelconn.DecisionFallback:
		if text = d.Why; d.To.ID != "" {
			text = fmt.Sprintf("Went on with %s: %s", placed(d.To), d.Why)
			r.fellBack = fmt.Sprintf("Ran on %s after %s", d.To.Name, d.Why)
		}
	case modelconn.DecisionBudgetReached:
		status, text = StepDenied, "The next call was not made: "+d.Why
	default:
		text = d.Why
	}
	input, err := json.Marshal(map[string]string{"decision": string(d.Kind), "reason": string(d.Reason), "from": d.From.ID, "to": d.To.ID, "slot": string(d.Slot)})
	if err != nil {
		input = nil
	}
	r.record(context.WithoutCancel(ctx), Step{Kind: StepNote, Status: status, Summary: truncateRunes(sanitizeText(text), 500), Input: input})
}

// placed names a connection with where it runs.
func placed(c modelconn.Connection) string {
	return fmt.Sprintf("%s (%s)", c.Name, c.Location.Effective())
}

// notAnswered is why a run ends whose model was not asked or did not answer.
func (r *run) notAnswered(err error) *Failure {
	var (
		slot     *modelconn.SlotError
		unpriced *modelconn.UnpricedError
		fallback *modelconn.FallbackError
		budget   *modelusage.BudgetError
	)
	switch {
	// A fallback that costs more than is left says nothing about the run model, unless the budget is spent
	case errors.As(err, &fallback) && (!errors.As(err, &budget) || budget.SpentUSD < budget.BudgetUSD):
		log.Warn().Str("error", modelconn.Cause(err)).Str("task", r.cfg.TaskName).Msg("task model and its fallback failed")
		return &Failure{Code: CodeModelError, Message: "the run could not go on: " + strings.TrimSuffix(err.Error(), ".")}
	case errors.Is(err, modelusage.ErrBudgetReached):
		return &Failure{Code: CodeBudgetReached, Message: refusal(err)}
	case errors.Is(err, modelconn.ErrSensitiveData):
		return &Failure{Code: CodeSensitiveData, Message: refusal(err)}
	case errors.As(err, &unpriced):
		return &Failure{Code: CodeNoPrice, Message: refusal(err)}
	case errors.As(err, &slot):
		return &Failure{Code: CodeModelError, Message: "a model this agent names is no longer connected", Err: err}
	case errors.Is(err, llm.ErrRateLimited):
		log.Warn().Str("error", modelconn.Cause(err)).Str("task", r.cfg.TaskName).Msg("task model was busy")
		return &Failure{Code: CodeModelBusy, Message: busyMessage(err)}
	}
	log.Error().Str("error", modelconn.Cause(err)).Str("task", r.cfg.TaskName).Msg("task model call failed")
	return &Failure{Code: CodeModelError, Message: "the model could not be reached or returned an error", Err: err}
}

// refusal is why the gate sent nothing, for whoever reads the run, without the full stop a failure's message is given later.
func refusal(err error) string {
	return strings.TrimSuffix(modelconn.ExplainRefusal(err, false), ".")
}

// Lead puts a line of Marmot's own above what the agent wrote.
func (res *Result) Lead(line string) {
	line = escapeText(strings.TrimSuffix(line, ".")) + "."
	res.Summary, res.Template = line+"\n\n"+res.Summary, line+"\n\n"+res.Template
}

// answeredBy is the model that gave a reply, as its server named it or else as its connection does.
func (r *run) answeredBy(reply *llm.Reply) string {
	return cmp.Or(reply.Model, r.session.Connection().Model)
}
