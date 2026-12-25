// Package converse is Marmot in conversation on a chat platform: it answers what people ask a bot, with the assistant, and has them decide on changes with buttons. Who a chat account is and where Marmot answers are chatops' to say, and what a person may read or change is decided where it always is: every turn goes through the assistant with a token that is the person's own, held to the channel's audience.
package converse

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/ratelimit"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
)

const (
	// maxTurns is how many answers one replica writes at once.
	maxTurns = 32
	// turnsEach is how many of them one connection may have whatever the others do. Beyond that it takes only what leaves as many free for others.
	turnsEach = 8
	// accountPerMinute and channelPerMinute bound what one chat account and one channel may send before the assistant is asked anything.
	accountPerMinute = 20
	channelPerMinute = 60
	// hintEvery is how often one account nobody linked, or a workspace nobody connected, is told so.
	hintEvery = 10 * time.Minute
	// againEvery is how often someone Marmot knows is told the same reason again, so that asking again after a while is not met with silence.
	againEvery = time.Minute
	// openFor is how long a conversation without threads stays the one a message belongs to.
	openFor = 12 * time.Hour
	// replyWait bounds sending a short reply, rate limits included.
	replyWait = 30 * time.Second
	// finishWait bounds showing the end of an answer after its turn.
	finishWait = 2 * time.Minute
)

// Bots is what the package needs of chatops.Service.
type Bots interface {
	// LinkedUser returns the user a chat account is linked to, or an error wrapping chatops.ErrNotLinked.
	LinkedUser(ctx context.Context, actor chat.Actor) (*user.User, auth.Principal, error)
	AnswersIn(ctx context.Context, connectionID, channelID string) (*chatops.Destination, error)
	Credentials(ctx context.Context, connectionID string) (*chat.Credentials, chat.Platform, error)
	URL(ctx context.Context, connectionID, path string) string
	Settings(ctx context.Context) (chatops.Settings, error)
	// Reach returns where a user can be sent a direct message.
	Reach(ctx context.Context, userID string) ([]chatops.Reachable, error)
}

// Assistant is what it needs of assistant.Service.
type Assistant interface {
	SendPieces(ctx context.Context, c assistant.Caller, id string, said []modelconn.Piece, page *assistant.PageContext, sink assistant.Sink) error
	// DecideOn approves or turns down a change of a conversation, and View says how a conversation's changes stand.
	DecideOn(ctx context.Context, c assistant.Caller, actionID string, d assistant.Decision, sink assistant.Sink) error
	View(ctx context.Context, c assistant.Caller, id string) (*assistant.ConversationDetail, error)
	// ThreadReadUntil is the last message of its chat thread that a conversation has read.
	ThreadReadUntil(ctx context.Context, userID, conversationID string) (string, error)
	// RunsHeld is what the runs of agents with these ids held, which says who may have their reports.
	RunsHeld(ctx context.Context, ids []string) (map[string]sensitivity.Held, error)
}

// Actions is what it needs of actions.Service, which decides who may do what about a change through a plugin's tool.
type Actions interface {
	Get(ctx context.Context, by auth.Principal, id string) (*actions.Proposal, error)
	Card(ctx context.Context, by auth.Principal, p *actions.Proposal) (*actions.Card, error)
	ChatPerson(ctx context.Context, userID, platform string) (actions.Person, error)
	CanAs(ctx context.Context, who actions.Person, ids ...string) (map[string]actions.Options, error)
	Approve(ctx context.Context, who actions.Person, id, version, typed string) (*actions.Proposal, error)
	Reject(ctx context.Context, who actions.Person, id, reason string) (*actions.Proposal, error)
}

// Tokens issues the token a chat turn acts with. It is auth.Service.
type Tokens interface {
	GenerateChatToken(ctx context.Context, u *user.User, audienceTeamID string, ttl time.Duration) (string, error)
}

// Deps are what the service is built on.
type Deps struct {
	DB        *pgxpool.Pool
	Bots      Bots
	Assistant Assistant
	Tokens    Tokens
	// Authenticate returns who a chat token acts as, with every check a request gets, or a status other than 200. It is common.AuthenticateChatToken.
	Authenticate func(ctx context.Context, token string) (auth.Principal, auth.Credential, int)
	Audience     auth.AudienceResolver
	// Actions may be nil, where plugins' tools are switched off.
	Actions Actions
	Users   Users
	// Claim takes a press of Claim on a notice in a channel. It may be nil.
	Claim func(ctx context.Context, connectionID, userID, proposalID string, on chat.Ref) (reply string, update *chat.Outgoing, err error)
}

// Service answers people in chat. It is a chatops.Conversation.
type Service struct {
	deps  Deps
	store *store
	now   func() time.Time

	accounts *ratelimit.Limiter
	channels *ratelimit.Limiter
	hints    *hints
	names    *names
	turns    slots

	// base ends when the service closes, and every turn with it.
	base   context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	mu     sync.Mutex
	closed bool

	// orphansEvery is how often the listening replica looks for answers another left unfinished, shorter in tests.
	orphansEvery time.Duration
	// changesEvery is how often it looks for messages about changes that were decided or planned again elsewhere.
	changesEvery time.Duration
	// pressWait is how long a press waits for the turn its card came with.
	pressWait time.Duration
	// asking holds, by change, a channel that is closed once everyone it waits on was sent it.
	asking sync.Map
	// messages has one edit of a message about a change at a time, and what each still open reads.
	messages messages
}

var _ chatops.Conversation = (*Service)(nil)

// New returns the service. Give it to chatops.Service.SetConversation, and call Close when the server stops.
func New(deps Deps) *Service {
	s := &Service{
		deps: deps, store: &store{db: deps.DB}, now: time.Now,
		accounts: ratelimit.New(accountPerMinute, accountPerMinute), channels: ratelimit.New(channelPerMinute, channelPerMinute),
		hints: &hints{said: map[string]time.Time{}}, names: &names{known: map[string]knownName{}}, turns: slots{by: map[string]int{}}, orphansEvery: time.Minute, changesEvery: 10 * time.Second, pressWait: 5 * time.Second, messages: messages{open: map[string]*message{}},
	}
	s.base, s.cancel = context.WithCancel(context.Background())
	return s
}

// Close stops every turn, says so in chat and waits for that until ctx ends.
func (s *Service) Close(ctx context.Context) {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.cancel()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		log.Warn().Msg("Some answers in chat were not finished before Marmot stopped")
	}
}

// start runs f apart from the event that asked for it. It is false once the service is closed.
func (s *Service) start(f func(ctx context.Context)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.wg.Go(func() {
		defer fault.Caught(nil, "Something Marmot does in chat failed")
		f(s.base)
	})
	return true
}

// errClosed leaves a message for whichever replica listens next.
var errClosed = errors.New("the server is stopping")

// place is where in chat something happens.
type place struct {
	connectionID string
	target       chat.Target
	direct       bool
	actor        chat.Actor
}

func (p place) account() string {
	return p.actor.Provider + " " + p.actor.WorkspaceID + " " + p.actor.UserID
}

// Allow implements chatops.Conversation.
func (s *Service) Allow(connectionID string, from chat.Actor, channelID string) bool {
	now := s.now()
	return s.accounts.Allow(place{actor: from}.account(), now) && (channelID == "" || s.channels.Allow(connectionID+" "+channelID, now))
}

// TooFast implements chatops.Conversation.
func (s *Service) TooFast(connectionID string, in chat.Inbound) {
	at := place{connectionID: connectionID, target: in.Target, direct: in.Direct, actor: in.Actor}
	if err := s.hint(at, "fast", againEvery, chat.Outgoing{Text: "Messages are coming too quickly, so I skipped this one. Try again in a minute."}); err != nil {
		log.Debug().Err(err).Msg("Nobody was told to slow down in chat")
	}
}

// NotConnected implements chatops.Conversation. A bot can be added to places nobody at Marmot knows of, so each is told once in a while, whoever asks there.
func (s *Service) NotConnected(connectionID string, in chat.Inbound) {
	if !s.Allow(connectionID, in.Actor, in.Target.ChannelID) || !s.hints.due("place "+in.Actor.Provider+" "+in.Actor.WorkspaceID, hintEvery, s.now()) {
		return
	}
	at := place{connectionID: connectionID, target: in.Target, direct: in.Direct, actor: in.Actor}
	where := "workspace"
	if in.Actor.Provider == chat.ProviderDiscord {
		where = "server"
	}
	if err := s.say(at, "Your "+where+" is not connected to Marmot, so I cannot answer. Ask a Marmot administrator to connect it."); err != nil {
		log.Debug().Err(err).Msg("Nobody was told that a chat workspace is not connected")
	}
}

// Message implements chatops.Conversation. When Marmot fails, whoever asked is told, and the message is left for the platform to deliver again only when that fails as well.
func (s *Service) Message(ctx context.Context, connectionID string, in chat.Inbound) error {
	err := fault.Try(fault.About{"connection_id": connectionID}, "Taking in a chat message failed", func() error { return s.message(ctx, connectionID, in) })
	if err == nil || errors.Is(err, errClosed) || ctx.Err() != nil {
		return err
	}
	log.Error().Err(err).Str("connection_id", connectionID).Msg("Taking in a chat message failed")
	at := place{connectionID: connectionID, target: in.Target, direct: in.Direct, actor: in.Actor}
	if !s.hints.due(at.account()+" failed", againEvery, s.now()) {
		return nil
	}
	if serr := s.send(ctx, at, chat.Outgoing{Text: tryLater}); serr != nil {
		return errors.Join(err, serr)
	}
	return nil
}

// message finds out who asks and which conversation it belongs to, holds that conversation and leaves the answer to a turn of its own.
func (s *Service) message(ctx context.Context, connectionID string, in chat.Inbound) error {
	at := place{connectionID: connectionID, target: in.Target, direct: in.Direct, actor: in.Actor}
	now := s.now()
	u, may, err := s.deps.Bots.LinkedUser(ctx, in.Actor)
	if errors.Is(err, chatops.ErrNotLinked) {
		// Slack takes no command of an app in a thread, so what says to send one stands outside it
		at.target.ThreadID, at.target.ReplyTo = "", ""
		return s.hint(at, "link", hintEvery, s.notLinked(ctx, connectionID, in.Actor.Provider, err))
	}
	if err != nil {
		return err
	}
	who := audience{}
	if !in.Direct {
		if who, err = s.audience(ctx, connectionID, in.Target.ChannelID); errors.Is(err, errNoAnswers) {
			return s.hint(at, "channel "+in.Target.ChannelID, againEvery, s.noAnswers(ctx, connectionID, who.teamID, may, err))
		}
		if err != nil {
			return err
		}
	}
	if in.Text == "" {
		return s.say(at, "I can only read text, and there was none in that message.")
	}
	key, about, err := s.threadOf(ctx, connectionID, in)
	if err != nil {
		return err
	}
	page, quote := about, s.quoted(ctx, in)
	if quote != nil {
		page = quote
	}
	t, err := s.store.open(ctx, threadKey{connectionID: connectionID, channelID: in.Target.ChannelID, key: key, userID: u.ID}, who, now, in.ThreadKey == "" && in.Direct)
	if errors.Is(err, errThreadBusy) {
		return s.say(at, "I am still working on your last message here. Ask again when I am done.")
	}
	if err != nil {
		return err
	}
	turn := &turn{s: s, at: at, user: u, audience: who, thread: t, first: t.conversationID == ""}
	if !s.start(func(ctx context.Context) {
		turn.run(ctx, func(ctx context.Context, c assistant.Caller, sink assistant.Sink) error {
			thread, note := turn.inThread(ctx, in)
			if note != "" {
				turn.fail(ctx, note)
			}
			if thread != nil {
				with := assistant.PageContext{Thread: thread}
				// A message replied to is in the thread already
				if page != nil && (page != quote || thread.Text == "" || in.Quoted.MessageID != in.ReplyTo) {
					with = *page
					with.Thread = thread
				}
				page = &with
			}
			return s.deps.Assistant.SendPieces(ctx, c, t.conversationID, addressed(in), page, sink)
		})
	}) {
		s.store.release(context.WithoutCancel(ctx), t, now)
		return errClosed
	}
	return nil
}

// addressed is what a linked person said to Marmot. Whatever else comes with a message is someone else's, and is passed on as that.
func addressed(in chat.Inbound) []modelconn.Piece {
	return []modelconn.Piece{{Text: in.Text, From: sensitivity.Origin{Kind: sensitivity.Person}}}
}

// threadOf is the key of the thread a message belongs to. A platform's own thread comes first, then the message it replies to, then a direct message's one open conversation, and anything else starts a thread. about is the agent run a message replies to the report of.
func (s *Service) threadOf(ctx context.Context, connectionID string, in chat.Inbound) (key string, about *assistant.PageContext, err error) {
	var p *post
	if in.ReplyTo != "" {
		if p, err = s.store.post(ctx, connectionID, in.Target.ChannelID, in.ReplyTo); err != nil {
			return "", nil, err
		}
		if p != nil && p.kind == kindReport && p.refersTo != "" {
			about = &assistant.PageContext{Kind: "agent run", ID: p.refersTo, Title: "The agent report they reply to"}
		}
	}
	switch {
	case in.ThreadKey != "":
		return in.ThreadKey, about, nil
	case p != nil && p.kind == kindAnswer && p.threadKey != "":
		return p.threadKey, about, nil
	case about != nil:
		return in.ReplyTo, about, nil
	case in.Direct:
		return "", nil, nil
	}
	return in.MessageID, nil, nil
}

// quoted is what someone else wrote, as something the person looks at: the model reads it as data. Text by anyone who is not linked to Marmot is dropped, and so is text with a secret in it.
func (s *Service) quoted(ctx context.Context, in chat.Inbound) *assistant.PageContext {
	q := in.Quoted
	if q == nil || q.Text == "" || q.Actor.UserID == "" {
		return nil
	}
	if q.Actor.WorkspaceID == "" {
		q.Actor.WorkspaceID = in.Actor.WorkspaceID
	}
	if _, _, err := s.deps.Bots.LinkedUser(ctx, q.Actor); err != nil || llm.CheckNoSecrets(q.Text) != nil {
		return nil
	}
	return &assistant.PageContext{Kind: "message by someone else", Title: "A message they replied to or forwarded", Detail: q.Text, Shared: !q.Passed}
}

// Command implements chatops.Conversation.
func (s *Service) Command(ctx context.Context, connectionID string, cmd chat.Command) chat.Outgoing {
	reply := func(text string) chat.Outgoing {
		out := chat.Outgoing{Text: text}
		if !cmd.Direct {
			out.OnlyTo = cmd.Actor.UserID
		}
		return out
	}
	u, _, err := s.deps.Bots.LinkedUser(ctx, cmd.Actor)
	if errors.Is(err, chatops.ErrNotLinked) {
		out := s.notLinked(ctx, connectionID, cmd.Actor.Provider, err)
		out.OnlyTo = reply("").OnlyTo
		return out
	}
	if err != nil {
		log.Error().Err(err).Msg("Reading who sent a chat command failed")
		return reply(tryLater)
	}
	if cmd.Name != chat.CommandNew {
		return reply(help(cmd.Actor.Provider))
	}
	if cmd.Actor.Provider == chat.ProviderSlack {
		return reply("Each new message you send me starts a new conversation. To go on with one, reply in its thread.")
	}
	if cmd.ThreadKey == "" && !cmd.Direct {
		return reply("Mention me in a new message to start a new conversation.")
	}
	if err := s.store.forget(ctx, threadKey{connectionID: connectionID, channelID: cmd.Target.ChannelID, key: cmd.ThreadKey, userID: u.ID}); err != nil {
		log.Error().Err(err).Msg("Starting a new conversation in chat failed")
		return reply(tryLater)
	}
	return reply("Your next message starts a new conversation.")
}

// TookOver implements chatops.Conversation. Answers another replica left half written are closed once nothing holds their conversation, which may be a while after it stopped.
func (s *Service) TookOver(ctx context.Context) {
	s.every(ctx, s.orphansEvery, s.closeOrphans)
	if s.deps.Actions != nil {
		s.every(ctx, s.changesEvery, func(ctx context.Context) { s.refresh(ctx, "") })
	}
	if s.deps.Users != nil {
		s.every(ctx, s.changesEvery, s.catchUp)
	}
}

// every runs f now and then again and again until ctx ends or the service closes.
func (s *Service) every(ctx context.Context, wait time.Duration, f func(ctx context.Context)) {
	s.start(func(base context.Context) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(base, cancel)()
		for ctx.Err() == nil {
			_ = fault.Try(nil, "Something Marmot does in chat again and again failed", func() error { f(ctx); return nil })
			_ = chat.Sleep(ctx, wait)
		}
	})
}

func (s *Service) closeOrphans(ctx context.Context) {
	posts, err := s.store.orphans(ctx, s.now())
	if err != nil {
		if ctx.Err() == nil {
			log.Warn().Err(err).Msg("Looking for unfinished answers in chat failed")
		}
		return
	}
	for _, p := range posts {
		creds, platform, err := s.deps.Bots.Credentials(ctx, p.connectionID)
		if err == nil {
			err = chat.Retry(ctx, replyWait, func(ctx context.Context) error {
				return platform.Edit(ctx, creds, p.ref(), chat.Outgoing{Text: interrupted})
			})
			err = chatops.Clean(creds, err)
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil && !errors.Is(err, chat.ErrGone) {
			log.Warn().Err(err).Msg("Closing an unfinished answer in chat failed")
		}
		// Tried once: a message that cannot be edited now is unlikely to be later
		if err := s.store.finished(ctx, p.connectionID, []chat.Ref{p.ref()}); err != nil && ctx.Err() == nil {
			log.Warn().Err(err).Msg("Recording a closed answer in chat failed")
		}
	}
}

// say sends a short reply that only the person who wrote sees. It is sent apart from the event, which waits for nothing.
func (s *Service) say(at place, text string) error { return s.sayOut(at, chat.Outgoing{Text: text}) }

func (s *Service) sayOut(at place, out chat.Outgoing) error {
	if !s.start(func(ctx context.Context) {
		if err := s.send(ctx, at, out); err != nil && ctx.Err() == nil {
			log.Warn().Err(err).Str("connection_id", at.connectionID).Msg("Replying in chat failed")
		}
	}) {
		return errClosed
	}
	return nil
}

func (s *Service) send(ctx context.Context, at place, out chat.Outgoing) error {
	creds, platform, err := s.deps.Bots.Credentials(ctx, at.connectionID)
	if err != nil {
		return err
	}
	out.LinkBase = s.deps.Bots.URL(ctx, at.connectionID, "")
	if !at.direct {
		out.OnlyTo = at.actor.UserID
	}
	return chatops.Clean(creds, chat.Retry(ctx, replyWait, func(ctx context.Context) error {
		_, err := platform.Send(ctx, creds, at.target, out)
		return err
	}))
}

// hint is sayOut for what is worth telling one account only now and then.
func (s *Service) hint(at place, what string, every time.Duration, out chat.Outgoing) error {
	if !s.hints.due(at.account()+" "+what, every, s.now()) {
		return nil
	}
	return s.sayOut(at, out)
}

// hints remembers what was said lately, on this replica alone: saying it twice after a restart does no harm.
type hints struct {
	mu   sync.Mutex
	said map[string]time.Time
}

func (h *hints) due(key string, every time.Duration, now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if until, ok := h.said[key]; ok && now.Before(until) {
		return false
	}
	for k, until := range h.said {
		if !now.Before(until) {
			delete(h.said, k)
		}
	}
	h.said[key] = now.Add(every)
	return true
}

// slots are the turns under way, by connection.
type slots struct {
	mu    sync.Mutex
	total int
	by    map[string]int
}

// take reports whether a connection may begin a turn. give ends it.
func (l *slots) take(connectionID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	free := maxTurns - l.total
	if free <= 0 || l.by[connectionID] >= turnsEach && free <= turnsEach {
		return false
	}
	l.total++
	l.by[connectionID]++
	return true
}

func (l *slots) give(connectionID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.total--
	if l.by[connectionID]--; l.by[connectionID] == 0 {
		delete(l.by, connectionID)
	}
}

// messages are the messages about changes that are being edited or still open.
type messages struct {
	mu   sync.Mutex
	open map[string]*message
}

// message is held while it is edited, so that a slow platform keeps nobody waiting for another message.
type message struct {
	sync.Mutex
	// shows is what it reads, once that is known.
	shows string
	users int
}

// hold waits for a message's turn to be edited. done says whether it is still to be edited later.
func (l *messages) hold(key string) (m *message, done func(open bool)) {
	l.mu.Lock()
	m = l.open[key]
	if m == nil {
		m = &message{}
		l.open[key] = m
	}
	m.users++
	l.mu.Unlock()
	m.Lock()
	return m, func(open bool) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if !open {
			m.shows = ""
		}
		if m.users--; m.users == 0 && m.shows == "" {
			delete(l.open, key)
		}
		m.Unlock()
	}
}

// caller is who a turn acts for. It is built from the token alone, so what the person may do is worked out as for any request, and no turn has one that was made elsewhere.
func (s *Service) caller(ctx context.Context, u *user.User, at place, who audience) (assistant.Caller, error) {
	token, err := s.deps.Tokens.GenerateChatToken(ctx, u, who.teamID, auth.ChatTokenTTL)
	if err != nil {
		return assistant.Caller{}, err
	}
	p, cred, status := s.deps.Authenticate(ctx, token)
	if status != http.StatusOK || p == nil {
		return assistant.Caller{}, errNotNow
	}
	own := ""
	if who.teamID != "" {
		if own, err = s.deps.Tokens.GenerateChatToken(ctx, u, "", auth.ChatTokenTTL); err != nil {
			return assistant.Caller{}, err
		}
	}
	return assistant.Caller{
		UserID: u.ID, Username: u.Username, Name: u.Name, Token: token, OwnToken: own, Principal: p, Credential: cred,
		Via: assistant.Via{Surface: at.actor.Provider, AudienceTeamID: who.teamID, Direct: at.direct && who.teamID == ""},
	}, nil
}

// errNotNow is for a person whose account Marmot would not let sign in as it stands, or a channel whose audience cannot be read.
var errNotNow = errors.New("the person cannot use Marmot from here now")
