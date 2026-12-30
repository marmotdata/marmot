package modelconn

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelusage"
)

// callTime is longer than any call can take: three attempts of five minutes each and the waits between them. A reservation has to outlast its call.
const callTime = 20 * time.Minute

// errLedger means the ledger could not be read or written, so nobody can tell whether a budget covers the next call.
var errLedger = errors.New("the agent's budget could not be checked")

type unrecorded struct {
	by   modelusage.Answerer
	call modelusage.Call
}

// answerer is the connection in use as the ledger knows it.
func (n *session) answerer() modelusage.Answerer {
	return modelusage.Answerer{Slot: string(n.slot), ConnectionID: n.conn.ID, Name: n.conn.Name, Location: string(n.conn.Location.Effective()), Model: n.conn.Model, Prices: n.conn.Prices()}
}

// reserve holds the most the call can cost against the agent's budget, or refuses it.
func (n *session) reserve(ctx context.Context, turn llm.Turn) error {
	if n.budget == nil {
		return nil
	}
	if n.unrecorded != nil {
		if err := n.usage.Record(ctx, n.unrecorded.by, n.unrecorded.call); err != nil {
			return fmt.Errorf("%w: %w", errLedger, err)
		}
		n.unrecorded = nil
	}
	err := n.usage.Reserve(ctx, n.answerer(), modelusage.Reservation{BudgetUSD: *n.budget, InputTokens: n.most(turn), OutputTokens: int64(ReplyTokens(n.conn)), For: callTime})
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, modelusage.ErrNoPrice):
		err = &UnpricedError{Connection: n.conn}
	case !errors.Is(err, modelusage.ErrBudgetReached):
		return fmt.Errorf("%w: %w", errLedger, err)
	}
	n.decided(ctx, Decision{Kind: DecisionBudgetReached, Reason: ReasonBudget, Why: inWords(err), From: n.conn, Slot: n.slot})
	return err
}

// most is more tokens than the input can take: two bytes a token, since figures and some languages take far more tokens than English prose does.
func (n *session) most(turn llm.Turn) int64 {
	size := n.before + n.size(n.past, turn)
	all := size / 2
	if n.counted > 0 {
		all = max(n.counted+turnSize(turn)/2, tokens(size))
	}
	return int64(all + 1)
}

// record counts the call in the ledger. A call that failed counts too when the model may have worked on it, with Marmot's own estimate of what the server did not say.
func (n *session) record(ctx context.Context, turn llm.Turn, reply *llm.Reply, err error, streamed int) {
	if n.usage == nil {
		return
	}
	var call modelusage.Call
	switch {
	case err != nil:
		if !spent(err) {
			return
		}
		call = modelusage.Call{Estimated: true, Usage: llm.TokenUsage{Input: int64(n.need(turn))}}
		// Of the replies that broke off the others were recorded when they did
		if broken := llm.Broken(err); llm.BrokeOff(err) && broken[len(broken)-1].Input > 0 {
			call.Usage = broken[len(broken)-1]
		}
		call.Usage.Output = max(call.Usage.Output, int64(tokens(streamed)))
	case reply.Usage.Input > 0:
		call = modelusage.Call{Usage: reply.Usage, Model: reply.Model}
	default:
		call = modelusage.Call{Estimated: true, Model: reply.Model, Usage: llm.TokenUsage{Input: int64(n.need(turn)), Output: max(reply.Usage.Output, int64(tokens(replySize(*reply))))}}
	}
	by := n.answerer()
	if err := n.usage.Record(ctx, by, call); err != nil {
		log.Warn().Err(err).Str("model", n.conn.Name).Msg("Could not record what a model call used")
		if n.budget != nil {
			n.unrecorded = &unrecorded{by: by, call: call}
		}
	}
}

// spent reports whether a call that failed with err may have used tokens: not when the server turned it away or was never reached.
func spent(err error) bool {
	var (
		status   *llm.StatusError
		redirect *llm.RedirectError
		signIn   *llm.FederationError
		network  *net.OpError
	)
	switch {
	case llm.UnreadableCall(err):
		return true
	case errors.Is(err, llm.ErrRateLimited), errors.Is(err, llm.ErrRefusedAddress), errors.Is(err, llm.ErrNotAModelAPI), errors.As(err, &redirect), errors.As(err, &signIn):
		return false
	case errors.As(err, &status):
		// An answer that began well and then broke off keeps its first status
		return status.StatusCode < http.StatusBadRequest
	case errors.As(err, &network):
		return network.Op != "dial"
	}
	return true
}
