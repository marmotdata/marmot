package chat

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	apiauth "github.com/marmotdata/marmot/internal/api/auth"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
)

func or[T any](v *T, otherwise T) T {
	if v == nil {
		return otherwise
	}
	return *v
}

// principal is who asks. Every route here is behind common.WithAuth, which sets it.
func principal(r *http.Request) auth.Principal {
	p, _ := common.PrincipalFromContext(r.Context())
	return p
}

// editor is who a change is recorded as. Its user id is empty for anyone with no row in users, such as a service account.
func editor(r *http.Request) chatops.Editor {
	by := chatops.Editor{Name: principal(r).DisplayName()}
	if id := common.CreatedBy(r.Context()); id != nil {
		by.UserID = *id
	}
	return by
}

// inPerson answers the request itself unless it comes from the person's own sign-in to Marmot. An API key, an app signed in as them and the assistant are none of them the person.
func (h *Handler) inPerson(w http.ResponseWriter, r *http.Request) bool {
	cred, ok := common.CredentialFromContext(r.Context())
	if ok && cred.Type == auth.CredentialSession && editor(r).UserID != "" && !origin.IsAssistant(r.Context()) && !apiauth.IssuedToApp(r, h.authService) {
		return true
	}
	common.RespondCoded(w, http.StatusForbidden, "own_sign_in_required", "Only you can do this, signed in to Marmot yourself")
	return false
}

func respondDone(w http.ResponseWriter, r *http.Request, err error) {
	if err != nil {
		respond(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// heard are the connections some replica listens to now.
func (h *Handler) heard(ctx context.Context) ([]string, error) {
	all, err := h.Service.Workspaces(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, w := range all {
		if w.Listening {
			out = append(out, w.ConnectionID)
		}
	}
	return out, nil
}

// view is a connection as the page shows it.
func (h *Handler) view(c *chatops.Connection, heard []string) Connection {
	out := Connection{
		ID: c.ID, Provider: c.Provider, Name: c.Name, BotName: c.BotName, BotURL: c.BotURL, WorkspaceName: workspaceName(c),
		Provided: c.ReadOnly, State: StateConnecting, LastError: c.LastError, LinkBase: strings.TrimRight(h.config.Server.RootURL, "/"),
		LastOKAt: c.LastOKAt, CreatedBy: c.CreatedBy, CreatedAt: c.CreatedAt,
	}
	if out.BotName == "" {
		out.BotName = c.Name
	}
	if out.LinkBase == "" {
		out.LinkBase = c.LinkBase
	}
	switch {
	case !h.Service.Enabled():
		out.LastError = common.Sentence(chatops.ErrDisabled.Error())
	case c.GoneFromConfig:
		out.LastError = "Marmot's configuration no longer sets this bot up. Give it a token here, or disconnect it"
	case c.LastError != "":
	case !c.OK && !c.ReadOnly && !h.HasKey:
		out.LastError = "Marmot has no encryption key to read this bot's token with. Set server.encryption_key to the key it was stored with"
	case slices.Contains(heard, c.ID):
		out.State = StateListening
		return out
	default:
		return out
	}
	out.State = StateFailed
	return out
}

// workspaceName is empty where the bot is its own workspace, as in Telegram.
func workspaceName(c *chatops.Connection) string {
	if c.WorkspaceID == c.BotUserID {
		return ""
	}
	return c.WorkspaceName
}

func (h *Handler) respondConnection(w http.ResponseWriter, r *http.Request, status int, c *chatops.Connection, err error) {
	if err != nil {
		respond(w, r, err)
		return
	}
	heard, err := h.heard(r.Context())
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, status, h.view(c, heard))
}

// respondChannels answers with a bot's channels. The caller has checked that whoever asks may know of private ones.
func (h *Handler) respondChannels(w http.ResponseWriter, r *http.Request, id string) {
	creds, p, err := h.Service.Credentials(r.Context(), id)
	if err != nil {
		respond(w, r, err)
		return
	}
	out := Channels{}
	list, err := p.Channels(r.Context(), creds)
	if errors.Is(err, chat.ErrNoChannelList) {
		out.SeenOnly = true
		list, err = h.Service.Channels(r.Context(), id)
	}
	if err != nil {
		respond(w, r, chatops.Clean(creds, err))
		return
	}
	out.Channels = append([]chat.Channel{}, list...)
	common.RespondJSON(w, http.StatusOK, out)
}

// testChannel posts a test message in a channel. Where a team uses it, the message goes out as the team's do, so that a failure shown on it is cleared once it works.
func (h *Handler) testChannel(r *http.Request, connectionID, channelID string) error {
	ctx, by := r.Context(), principal(r)
	all, err := h.Service.AllDestinations(ctx, by)
	if err != nil {
		return err
	}
	for _, d := range all {
		if d.ConnectionID == connectionID && d.ChannelID == channelID {
			return h.Service.TestDestination(ctx, by, d.TeamID, d.ID)
		}
	}
	creds, p, err := h.Service.Credentials(ctx, connectionID)
	if err != nil {
		return err
	}
	channels, err := h.Service.Channels(ctx, connectionID)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(channels, func(c chat.Channel) bool { return c.ID == channelID }) {
		return &chatops.ValidationError{Field: "channel_id", Message: "the bot cannot post to that channel: add it to the channel first"}
	}
	_, err = p.Send(ctx, creds, chat.Target{ChannelID: channelID}, chat.Outgoing{Text: "Marmot is connected."})
	return chatops.Clean(creds, err)
}

func (h *Handler) respondDestination(w http.ResponseWriter, r *http.Request, status int, d *chatops.Destination, err error) {
	if err != nil {
		respond(w, r, err)
		return
	}
	out, err := h.details(r.Context(), []*chatops.Destination{d})
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, status, out[0])
}

func (h *Handler) respondDestinations(w http.ResponseWriter, r *http.Request, list []*chatops.Destination, err error) {
	if err != nil {
		respond(w, r, err)
		return
	}
	out, err := h.details(r.Context(), list)
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, Destinations{Destinations: out})
}

// details adds the names a reader knows a channel's team and workspace by.
func (h *Handler) details(ctx context.Context, list []*chatops.Destination) ([]Destination, error) {
	out := []Destination{}
	if len(list) == 0 {
		return out, nil
	}
	connections, err := h.Connections.List(ctx)
	if err != nil {
		return nil, err
	}
	workspaces, teams := map[string]string{}, map[string]string{}
	for i := range connections {
		workspaces[connections[i].ID] = workspaceName(&connections[i])
	}
	for _, d := range list {
		name, known := teams[d.TeamID]
		if !known {
			t, err := h.Teams.GetTeam(ctx, d.TeamID)
			if err != nil && !errors.Is(err, team.ErrTeamNotFound) {
				return nil, fmt.Errorf("reading a team's name: %w", err)
			}
			if t != nil {
				name = t.Name
			}
			teams[d.TeamID] = name
		}
		out = append(out, Destination{Destination: *d, TeamName: name, WorkspaceName: workspaces[d.ConnectionID]})
	}
	return out, nil
}
