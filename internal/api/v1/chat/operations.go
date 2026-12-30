package chat

import (
	"errors"
	"net/http"
	"strings"
	"time"

	apiauth "github.com/marmotdata/marmot/internal/api/auth"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
)

// maxBody is far more than any request here needs.
const maxBody = 64 << 10

// status says what chat can do here
// @Summary Get chat status
// @Description Say which chat platforms have a working bot, and whether it hears people now.
// @Tags chat
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} chatops.Status
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID getChatStatus
// @Router /api/v1/chat/status [get]
func (h *Handler) status(w http.ResponseWriter, r *http.Request) {
	out, err := h.Service.Status(r.Context())
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, out)
}

// listPlatforms lists the platforms
// @Summary List chat platforms
// @Description List the platforms a bot can be connected on. Slack comes with the manifest of the app Marmot needs, and a link that opens Slack with it filled in.
// @Tags chat
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} Platforms
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID listChatPlatforms
// @Router /api/v1/chat/platforms [get]
func (h *Handler) listPlatforms(w http.ResponseWriter, _ *http.Request) {
	common.RespondJSON(w, http.StatusOK, Platforms{Platforms: append([]Platform{}, h.Platforms...)})
}

// getSettings returns the choices that hold for every bot
// @Summary Get chat settings
// @Description Get whether changes may be approved from a direct message. approve_from_chat_from_config marks a choice the server's configuration makes.
// @Tags chat
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} Settings
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID getChatSettings
// @Router /api/v1/chat/settings [get]
func (h *Handler) getSettings(w http.ResponseWriter, r *http.Request) {
	s, err := h.Service.Settings(r.Context())
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, Settings{ApproveFromChat: s.ApproveFromChat, ApproveFromChatFromConfig: s.ApproveFromConfig})
}

// setSettings changes them
// @Summary Update chat settings
// @Description Choose whether changes may be approved from a direct message. A choice the server's configuration makes answers 409, and an app signed in as someone cannot change it.
// @Tags chat
// @Accept json
// @Produce json
// @Param settings body SettingsRequest true "New settings"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} Settings
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID updateChatSettings
// @Router /api/v1/chat/settings [put]
func (h *Handler) setSettings(w http.ResponseWriter, r *http.Request) {
	var in SettingsRequest
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	if apiauth.IssuedToApp(r, h.authService) {
		common.RespondCoded(w, http.StatusForbidden, "own_sign_in_required", "An app signed in as you cannot change this; do it in Marmot itself")
		return
	}
	if in.ApproveFromChat == nil {
		common.RespondCoded(w, http.StatusBadRequest, "invalid", "Say whether changes may be approved from chat, in approve_from_chat")
		return
	}
	s, err := h.Service.SetApproveFromChat(r.Context(), *in.ApproveFromChat, editor(r).UserID)
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, Settings{ApproveFromChat: s.ApproveFromChat, ApproveFromChatFromConfig: s.ApproveFromConfig})
}

// listConnections returns every bot
// @Summary List chat connections
// @Description List the bots Marmot answers through. Tokens are never returned. provided marks a bot the server's configuration sets, which cannot be changed here.
// @Tags chat
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} Connections
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID listChatConnections
// @Router /api/v1/chat/connections [get]
func (h *Handler) listConnections(w http.ResponseWriter, r *http.Request) {
	all, err := h.Connections.List(r.Context())
	if err != nil {
		respond(w, r, err)
		return
	}
	heard, err := h.heard(r.Context())
	if err != nil {
		respond(w, r, err)
		return
	}
	out := Connections{Connections: []Connection{}, Enabled: h.Service.Enabled(), NeedsEncryptionKey: !h.HasKey}
	for i := range all {
		out.Connections = append(out.Connections, h.view(&all[i], heard))
	}
	common.RespondJSON(w, http.StatusOK, out)
}

// getConnection returns one bot
// @Summary Get a chat connection
// @Description Get one bot. Its tokens are never returned.
// @Tags chat
// @Produce json
// @Param id path string true "Chat connection ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} Connection
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID getChatConnection
// @Router /api/v1/chat/connections/{id} [get]
func (h *Handler) getConnection(w http.ResponseWriter, r *http.Request) {
	c, err := h.Connections.Get(r.Context(), r.PathValue("id"))
	h.respondConnection(w, r, http.StatusOK, c, err)
}

// createConnection connects a bot
// @Summary Connect a chat bot
// @Description Connect a bot once its platform confirms the tokens. They are stored encrypted, which needs server.encryption_key, and are never returned. An app signed in as someone cannot connect a bot.
// @Tags chat
// @Accept json
// @Produce json
// @Param connection body ConnectRequest true "Bot to connect"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 201 {object} Connection
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 429 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 502 {object} common.CodedError
// @ID createChatConnection
// @Router /api/v1/chat/connections [post]
func (h *Handler) createConnection(w http.ResponseWriter, r *http.Request) {
	var in ConnectRequest
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	if !h.Service.Enabled() {
		respond(w, r, chatops.ErrDisabled)
		return
	}
	input := chatops.ConnectionInput{Provider: in.Provider, Name: in.Name, BotToken: &in.BotToken, LinkBase: in.LinkBase}
	if in.AppToken != "" {
		input.AppToken = &in.AppToken
	}
	c, err := h.Connections.Create(r.Context(), editor(r), input)
	h.respondConnection(w, r, http.StatusCreated, c, err)
}

// updateConnection changes a bot
// @Summary Update a chat connection
// @Description Change a bot. A new token must be for the bot's own workspace. A new token or another address for links needs the person's own sign-in from the last few minutes: it answers 403 with the code reauth_required otherwise. What is left out stays as it is.
// @Tags chat
// @Accept json
// @Produce json
// @Param id path string true "Chat connection ID"
// @Param connection body UpdateRequest true "Changes"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} Connection
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 429 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 502 {object} common.CodedError
// @ID updateChatConnection
// @Router /api/v1/chat/connections/{id} [put]
func (h *Handler) updateConnection(w http.ResponseWriter, r *http.Request) {
	var in UpdateRequest
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	if in.BotToken != nil || in.AppToken != nil {
		if !h.inPerson(w, r) {
			return
		}
		if !common.SignedInRecently(r, h.authService, time.Now()) {
			common.RespondCoded(w, http.StatusForbidden, "reauth_required", "Sign in again to change a bot's token")
			return
		}
	}
	id := r.PathValue("id")
	current, err := h.Connections.Get(r.Context(), id)
	if err != nil {
		respond(w, r, err)
		return
	}
	// Whoever sets where the links in messages lead decides where people sign in
	if in.LinkBase != nil && *in.LinkBase != current.LinkBase {
		if !h.inPerson(w, r) {
			return
		}
		if !common.SignedInRecently(r, h.authService, time.Now()) {
			common.RespondCoded(w, http.StatusForbidden, "reauth_required", "Sign in again to change where a bot's links lead")
			return
		}
	}
	input := chatops.ConnectionInput{Name: current.Name, BotToken: in.BotToken, AppToken: in.AppToken, LinkBase: current.LinkBase}
	if in.Name != nil {
		input.Name = *in.Name
	}
	if in.LinkBase != nil {
		input.LinkBase = *in.LinkBase
	}
	c, err := h.Connections.Update(r.Context(), editor(r), id, input)
	h.respondConnection(w, r, http.StatusOK, c, err)
}

// deleteConnection removes a bot
// @Summary Disconnect a chat bot
// @Description Remove a bot with its tokens, its channels and its conversations' threads. Accounts people linked stay, and work again once a bot is connected in the same workspace.
// @Tags chat
// @Param id path string true "Chat connection ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 204
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID deleteChatConnection
// @Router /api/v1/chat/connections/{id} [delete]
func (h *Handler) deleteConnection(w http.ResponseWriter, r *http.Request) {
	respondDone(w, r, h.Connections.Delete(r.Context(), editor(r), r.PathValue("id")))
}

// verifyConnection checks tokens before they are saved
// @Summary Check a chat bot's tokens
// @Description Ask the platform whose tokens these are and what is still missing, without saving them. Tokens that cannot be used are a 200 with ok false and the reasons. Give id to check tokens for a bot that is already connected.
// @Tags chat
// @Accept json
// @Produce json
// @Param tokens body VerifyRequest true "Tokens to check"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} Check
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 429 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 502 {object} common.CodedError
// @ID verifyChatConnection
// @Router /api/v1/chat/connections/verify [post]
func (h *Handler) verifyConnection(w http.ResponseWriter, r *http.Request) {
	var in VerifyRequest
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	if !h.Service.Enabled() {
		respond(w, r, chatops.ErrDisabled)
		return
	}
	found, err := h.Connections.Verify(r.Context(), in.ID, chatops.ConnectionInput{Provider: in.Provider, BotToken: in.BotToken, AppToken: in.AppToken})
	var refused *chatops.VerifyError
	if errors.As(err, &refused) && refused.Refused {
		common.RespondJSON(w, http.StatusOK, Check{Problems: []string{common.Sentence(refused.Error())}})
		return
	}
	if err != nil {
		respond(w, r, err)
		return
	}
	out := Check{OK: found.Ready, BotName: found.Name, WorkspaceName: found.WorkspaceName, Problems: append(append([]string{}, found.Missing...), found.Notes...)}
	if strings.EqualFold(strings.TrimSpace(in.Provider), chat.ProviderTelegram) {
		out.WorkspaceName = "" // the bot is its own workspace
	}
	if in.ID != "" && found.Ready {
		current, err := h.Connections.Get(r.Context(), in.ID)
		if err != nil {
			respond(w, r, err)
			return
		}
		if current.WorkspaceID != found.WorkspaceID {
			out.OK = false
			out.Problems = append([]string{"These tokens are for another workspace or bot. Connect it as one of its own instead."}, out.Problems...)
		}
	}
	if !out.OK && len(out.Problems) == 0 {
		out.Problems = []string{"The platform did not say which workspace the bot is in."}
	}
	if found.URL != "" && strings.EqualFold(strings.TrimSpace(in.Provider), chat.ProviderDiscord) {
		out.InviteURL = found.URL
	}
	common.RespondJSON(w, http.StatusOK, out)
}

// testConnection posts a test message
// @Summary Send a test message to chat
// @Description Post a test message in a channel the bot can post in, or in a direct message to the chat account the caller linked when no channel is given.
// @Tags chat
// @Accept json
// @Param id path string true "Chat connection ID"
// @Param channel body TestRequest false "Where to post"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 204
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 429 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 502 {object} common.CodedError
// @ID runChatConnectionTest
// @Router /api/v1/chat/connections/{id}/test [post]
func (h *Handler) testConnection(w http.ResponseWriter, r *http.Request) {
	var in TestRequest
	if !common.DecodeStrict(w, r, maxBody, &in, true) {
		return
	}
	id := r.PathValue("id")
	if in.ChannelID == "" {
		respondDone(w, r, h.Service.TestConnection(r.Context(), editor(r).UserID, id))
		return
	}
	respondDone(w, r, h.testChannel(r, id, in.ChannelID))
}

// connectionChannels lists a bot's channels
// @Summary List a chat bot's channels
// @Description List the channels a bot can post in, private ones included. seen_only marks a platform that has no such list, where these are the channels Marmot saw the bot added to.
// @Tags chat
// @Produce json
// @Param id path string true "Chat connection ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} Channels
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 429 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 502 {object} common.CodedError
// @ID listChatChannels
// @Router /api/v1/chat/connections/{id}/channels [get]
func (h *Handler) connectionChannels(w http.ResponseWriter, r *http.Request) {
	h.respondChannels(w, r, r.PathValue("id"))
}

// connectionLinks lists the accounts linked in a bot's workspace
// @Summary List linked chat accounts
// @Description List whose chat accounts are linked in a bot's workspace.
// @Tags chat
// @Produce json
// @Param id path string true "Chat connection ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} LinkedUsers
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID listChatConnectionLinks
// @Router /api/v1/chat/connections/{id}/links [get]
func (h *Handler) connectionLinks(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	links, err := h.Service.LinkedUsers(r.Context(), id)
	if errors.Is(err, chatops.ErrNotFound) {
		// A bot of the configuration that has not reached its platform has no workspace yet, so nobody is linked there
		_, err = h.Connections.Get(r.Context(), id)
	}
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, LinkedUsers{Links: append([]chatops.LinkedUser{}, links...)})
}

// listAllDestinations lists every team's channels
// @Summary List every team's chat channels
// @Description List the channels of every team, for whoever manages chat.
// @Tags chat
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} Destinations
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID listAllChatDestinations
// @Router /api/v1/chat/destinations [get]
func (h *Handler) listAllDestinations(w http.ResponseWriter, r *http.Request) {
	list, err := h.Service.AllDestinations(r.Context(), principal(r))
	h.respondDestinations(w, r, list, err)
}

// listLinks lists the caller's own accounts
// @Summary List your linked chat accounts
// @Description List the chat accounts the caller linked to their own user.
// @Tags chat
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} Links
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID listChatLinks
// @Router /api/v1/chat/links [get]
func (h *Handler) listLinks(w http.ResponseWriter, r *http.Request) {
	out := Links{Links: []*chatops.Link{}}
	if id := editor(r).UserID; id != "" {
		links, err := h.Service.Links(r.Context(), id)
		if err != nil {
			respond(w, r, err)
			return
		}
		out.Links = append(out.Links, links...)
	}
	common.RespondJSON(w, http.StatusOK, out)
}

// createLinkCode makes a code to link an account with
// @Summary Create a chat link code
// @Description Make a one-time code to send from a chat account, which links it to the caller. It is shown once and lapses in ten minutes. Only the person's own sign-in can make one, and a recent one: an API key or an app signed in as them cannot. The person is told in Marmot when an account is linked. Signing out everywhere or a new password removes their links.
// @Tags chat
// @Accept json
// @Produce json
// @Param platform body LinkCodeRequest true "Platform of the account"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 201 {object} chatops.LinkCode
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 429 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID createChatLinkCode
// @Router /api/v1/chat/links/code [post]
func (h *Handler) createLinkCode(w http.ResponseWriter, r *http.Request) {
	var in LinkCodeRequest
	if !common.DecodeStrict(w, r, maxBody, &in, false) || !h.inPerson(w, r) {
		return
	}
	if !common.SignedInRecently(r, h.authService, time.Now()) {
		common.RespondCoded(w, http.StatusForbidden, "reauth_required", "Sign in again to link a chat account")
		return
	}
	code, err := h.Service.CreateLinkCode(r.Context(), editor(r).UserID, in.Provider)
	if err != nil {
		respond(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	common.RespondJSON(w, http.StatusCreated, code)
}

// deleteLink unlinks an account
// @Summary Unlink a chat account
// @Description Unlink one of the caller's own chat accounts, or anyone's for whoever manages chat.
// @Tags chat
// @Param id path string true "Link ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 204
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID deleteChatLink
// @Router /api/v1/chat/links/{id} [delete]
func (h *Handler) deleteLink(w http.ResponseWriter, r *http.Request) {
	by, id := editor(r), r.PathValue("id")
	err := chatops.ErrNotFound
	if by.UserID != "" {
		err = h.Service.DeleteLink(r.Context(), by.UserID, id)
	}
	if errors.Is(err, chatops.ErrNotFound) && principal(r).HasPermission("chat", "manage") {
		err = h.Service.DeleteLinkAsAdmin(r.Context(), by, id)
	}
	respondDone(w, r, err)
}

// teamWorkspaces lists the bots a team can choose a channel of
// @Summary List chat workspaces for a team
// @Description List the bots a team can choose a channel of, for whoever may choose the team's channels.
// @Tags chat
// @Produce json
// @Param id path string true "Team ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} Workspaces
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID listTeamChatWorkspaces
// @Router /api/v1/teams/{id}/chat-workspaces [get]
func (h *Handler) teamWorkspaces(w http.ResponseWriter, r *http.Request) {
	list, err := h.Service.Workspaces(r.Context())
	if err != nil {
		respond(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, Workspaces{Workspaces: list})
}

// teamChannels lists the channels a team can choose from
// @Summary List chat channels for a team
// @Description List the channels one bot can post in, private ones included, for whoever may choose the team's channels.
// @Tags chat
// @Produce json
// @Param id path string true "Team ID"
// @Param connection_id query string true "Chat connection ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} Channels
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 429 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 502 {object} common.CodedError
// @ID listTeamChatChannels
// @Router /api/v1/teams/{id}/chat-channels [get]
func (h *Handler) teamChannels(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("connection_id")
	if id == "" {
		common.RespondCoded(w, http.StatusBadRequest, "invalid", "Say which bot's channels, in connection_id")
		return
	}
	h.respondChannels(w, r, id)
}

// listDestinations lists a team's channels
// @Summary List a team's chat channels
// @Description List the channels a team chose, for whoever may choose them and for everyone in the team. Someone who may not choose them is not told why a message did not arrive, nor, unless they may see agents, what the channel hears of them.
// @Tags chat
// @Produce json
// @Param id path string true "Team ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} Destinations
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID listChatDestinations
// @Router /api/v1/teams/{id}/chat-destinations [get]
func (h *Handler) listDestinations(w http.ResponseWriter, r *http.Request) {
	list, err := h.Service.ListDestinations(r.Context(), principal(r), r.PathValue("id"))
	h.respondDestinations(w, r, list, err)
}

// getDestination returns one of a team's channels
// @Summary Get a team's chat channel
// @Description Get one of a team's channels, for whoever may choose them and for everyone in the team. Someone who may not choose them is not told why a message did not arrive, nor, unless they may see agents, what the channel hears of them.
// @Tags chat
// @Produce json
// @Param id path string true "Team ID"
// @Param destinationId path string true "Channel setting ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} Destination
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID getChatDestination
// @Router /api/v1/teams/{id}/chat-destinations/{destinationId} [get]
func (h *Handler) getDestination(w http.ResponseWriter, r *http.Request) {
	d, err := h.Service.GetDestination(r.Context(), principal(r), r.PathValue("id"), r.PathValue("destinationId"))
	h.respondDestination(w, r, http.StatusOK, d, err)
}

// createDestination gives a team a channel
// @Summary Add a chat channel to a team
// @Description Have Marmot answer questions in a channel, post what the team's agents do there, or both. Answers there hold only what every member of the team may see. A channel answers for one team. One shared with another company answers 409 with the code external_channel until external_confirmed is sent.
// @Tags chat
// @Accept json
// @Produce json
// @Param id path string true "Team ID"
// @Param channel body chatops.DestinationInput true "Channel and what it is for"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 201 {object} Destination
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 429 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 502 {object} common.CodedError
// @ID createChatDestination
// @Router /api/v1/teams/{id}/chat-destinations [post]
func (h *Handler) createDestination(w http.ResponseWriter, r *http.Request) {
	var in chatops.DestinationInput
	if !common.DecodeStrict(w, r, maxBody, &in, false) || or(in.ExternalConfirmed, false) && !h.inPerson(w, r) {
		return
	}
	d, err := h.Service.CreateDestination(r.Context(), principal(r), r.PathValue("id"), in)
	h.respondDestination(w, r, http.StatusCreated, d, err)
}

// updateDestination changes a team's channel
// @Summary Update a team's chat channel
// @Description Change what a team's channel is for. What is left out stays as it is. Marmot neither posts nor answers in a channel with external set until external_confirmed is too.
// @Tags chat
// @Accept json
// @Produce json
// @Param id path string true "Team ID"
// @Param destinationId path string true "Channel setting ID"
// @Param changes body DestinationUpdate true "Changes"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} Destination
// @Failure 400 {object} common.CodedError
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 502 {object} common.CodedError
// @ID updateChatDestination
// @Router /api/v1/teams/{id}/chat-destinations/{destinationId} [put]
func (h *Handler) updateDestination(w http.ResponseWriter, r *http.Request) {
	var in DestinationUpdate
	if !common.DecodeStrict(w, r, maxBody, &in, false) || or(in.ExternalConfirmed, false) && !h.inPerson(w, r) {
		return
	}
	team, id := r.PathValue("id"), r.PathValue("destinationId")
	d, err := h.Service.GetDestination(r.Context(), principal(r), team, id)
	if err != nil {
		respond(w, r, err)
		return
	}
	d, err = h.Service.UpdateDestination(r.Context(), principal(r), team, id, chatops.DestinationInput{
		ChannelID: or(in.ChannelID, d.ChannelID), Events: or(in.Events, d.Events), TaskIDs: or(in.TaskIDs, d.TaskIDs),
		IncludeResults: or(in.IncludeResults, d.IncludeResults), Answers: or(in.Answers, d.Answers), Enabled: in.Enabled, ExternalConfirmed: in.ExternalConfirmed,
	})
	h.respondDestination(w, r, http.StatusOK, d, err)
}

// deleteDestination takes a channel away from a team
// @Summary Remove a chat channel from a team
// @Description Stop answering and posting in a channel for a team.
// @Tags chat
// @Param id path string true "Team ID"
// @Param destinationId path string true "Channel setting ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 204
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @ID deleteChatDestination
// @Router /api/v1/teams/{id}/chat-destinations/{destinationId} [delete]
func (h *Handler) deleteDestination(w http.ResponseWriter, r *http.Request) {
	respondDone(w, r, h.Service.DeleteDestination(r.Context(), principal(r), r.PathValue("id"), r.PathValue("destinationId")))
}

// testDestination posts a test message in a team's channel
// @Summary Test a team's chat channel
// @Description Post a test message in a team's channel.
// @Tags chat
// @Param id path string true "Team ID"
// @Param destinationId path string true "Channel setting ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 204
// @Failure 401 {object} common.CodedError
// @Failure 403 {object} common.CodedError
// @Failure 404 {object} common.CodedError
// @Failure 409 {object} common.CodedError
// @Failure 429 {object} common.CodedError
// @Failure 500 {object} common.CodedError
// @Failure 502 {object} common.CodedError
// @ID runChatDestinationTest
// @Router /api/v1/teams/{id}/chat-destinations/{destinationId}/test [post]
func (h *Handler) testDestination(w http.ResponseWriter, r *http.Request) {
	respondDone(w, r, h.Service.TestDestination(r.Context(), principal(r), r.PathValue("id"), r.PathValue("destinationId")))
}
