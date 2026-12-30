package assistant

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// Models finds the model a turn runs on and is the way to it. It is asked for each turn, so a model connected or changed while the server runs is used from the next message on.
type Models interface {
	modelconn.Gate
	Resolve(ctx context.Context, purpose modelconn.Purpose, id string) (*modelconn.Resolved, error)
	// MayHave says whether the connection id may be sent what holds h, to leave out what would only be refused.
	MayHave(ctx context.Context, id string, h sensitivity.Held) bool
	// MayGoOn says the same of a conversation on that connection, which may go on with another.
	MayGoOn(ctx context.Context, id string, h sensitivity.Held) bool
	// WithheldFrom says which connections would stop there, for people to hear of it before.
	WithheldFrom(ctx context.Context, h sensitivity.Held) (modelconn.Withheld, error)
}

// Why Status says the assistant cannot answer.
const (
	ReasonNoModel     = "no_model"
	ReasonNoDefault   = "no_default"
	ReasonUnavailable = "unavailable"
)

// contextError is ErrContextTooSmall with what to change.
type contextError struct{ detail string }

func (e *contextError) Error() string        { return e.detail }
func (e *contextError) Is(target error) bool { return target == ErrContextTooSmall }

// resolve is the model that answers now, ErrNoModel when none is connected and only then, since that asks an administrator to connect one, or ErrNoDefault when some are but none is chosen. Why a connection that exists cannot be used may name a server or a key, so it is logged for the operator and the person hears only that the assistant is not available.
func (s *Service) resolve(ctx context.Context) (*modelconn.Resolved, error) {
	if s.models == nil {
		return nil, ErrNoModel
	}
	res, err := s.models.Resolve(ctx, modelconn.PurposeChat, "")
	switch {
	case err == nil:
		return res, nil
	case errors.Is(err, modelconn.ErrNoModel):
		return nil, ErrNoModel
	case errors.Is(err, modelconn.ErrNoDefault), errors.Is(err, modelconn.ErrNotFound):
		// A default deleted while it was being read is no default
		return nil, ErrNoDefault
	case ctx.Err() != nil:
		return nil, fmt.Errorf("finding the assistant's model: %w", err)
	}
	log.Error().Err(err).Msg("The assistant's model could not be used")
	return nil, ErrUnavailable
}

// session is what one turn runs with: the model that answers it, its instructions and the tools it is offered.
type session struct {
	res    *modelconn.Resolved
	tr     *transport
	cat    *catalog
	byName map[string]*Operation
	system string
	tools  []llm.ToolDef
	// prepares says that the person may add a source, and so is offered prepare_connection.
	prepares bool
	// mayNotQuery says that the person's role is why there is no query_data, and not that this Marmot runs no queries.
	mayNotQuery bool
	// extra names the tools that come from ExtraTools.
	extra map[string]bool
	// chat is the turn's context on its model, nil until it is opened.
	chat modelconn.Session
}

// conn is the connection that answers, which is another than the one asked for where that one may not have what the conversation holds.
func (s *session) conn() modelconn.Connection {
	if s.chat != nil {
		return s.chat.Connection()
	}
	return s.res.Connection
}

// model is the name of the model that answers.
func (s *session) model() string {
	if c := s.conn(); c.ID != s.res.Connection.ID {
		return c.Model
	}
	return s.res.Model.Name()
}

// open prepares a turn for c before anything of it is stored, so a turn no model can run is refused as if it was never sent. Close the session's catalog when the turn is over.
func (s *Service) open(ctx context.Context, c Caller) (*session, error) {
	res, err := s.resolve(ctx)
	if err != nil {
		return nil, err
	}
	byName, ops, err := Operations()
	if err != nil {
		return nil, err
	}
	sess := &session{res: res, tr: s.transport(c), byName: byName, system: systemPrompt()}
	sess.cat, err = openCatalog(ctx, sess.tr)
	if err != nil {
		log.Warn().Err(err).Msg("The assistant runs without catalog tools")
		sess.cat = nil
	}
	sess.mayNotQuery = !sess.cat.has("query_data") && sess.tr.refuses(ctx, http.MethodGet, "/api/v1/query/sources", nil)
	sess.tools = append(catalogDefs(sess.cat), ownTools(ops)...)
	if s.sources != nil && mayConnect(c) {
		sess.prepares = true
		sess.tools = append(sess.tools, prepareTool())
	}
	sess.extra = map[string]bool{}
	if s.extras != nil {
		for _, def := range s.extras.Defs(ctx, c) {
			// The assistant's own tools keep their names whatever else is offered
			if ownTool(def.Name) || sess.cat.has(def.Name) || OperationCalled(byName, def.Name) != nil || sess.extra[def.Name] {
				log.Warn().Str("tool", def.Name).Msg("Left out a tool whose name the assistant already uses")
				continue
			}
			sess.extra[def.Name] = true
			sess.tools = append(sess.tools, def)
		}
	}
	if err := modelconn.CheckContext(res.Connection, llm.EstimateTokens(sess.system, sess.tools)); err != nil {
		sess.cat.close()
		return nil, &contextError{detail: sentence(err.Error())}
	}
	return sess, nil
}

// sentence is an error's text as a sentence a person reads.
func sentence(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	s = string(unicode.ToUpper(r)) + s[n:]
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}
