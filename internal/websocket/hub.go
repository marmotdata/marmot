package websocket

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/centrifugal/centrifuge"
	"github.com/golang-jwt/jwt/v5"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/rs/zerolog/log"
)

// Hub manages the centrifuge node and channels
type Hub struct {
	node    *centrifuge.Node
	userSvc user.Service
	authSvc auth.Service
	cfg     *config.Config
	ctx     context.Context
	cancel  context.CancelFunc
}

// NewHub creates a new websocket hub using Centrifuge.
func NewHub(userSvc user.Service, authSvc auth.Service, cfg *config.Config) *Hub {
	centCfg := centrifuge.Config{
		LogLevel: centrifuge.LogLevelInfo,
		LogHandler: func(entry centrifuge.LogEntry) {
			switch entry.Level {
			case centrifuge.LogLevelTrace, centrifuge.LogLevelDebug:
				log.Debug().Str("component", "centrifuge").Msg(entry.Message)
			case centrifuge.LogLevelInfo:
				log.Info().Str("component", "centrifuge").Msg(entry.Message)
			case centrifuge.LogLevelWarn:
				log.Warn().Str("component", "centrifuge").Msg(entry.Message)
			case centrifuge.LogLevelError:
				log.Error().Str("component", "centrifuge").Msg(entry.Message)
			}
		},
	}

	node, err := centrifuge.New(centCfg)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to create centrifuge node")
	}

	return &Hub{
		node:    node,
		userSvc: userSvc,
		authSvc: authSvc,
		cfg:     cfg,
	}
}

// wsPath is where the websocket is served, so the forced password change, which exempts only its own route, applies to it as to every other route.
const wsPath = "/api/v1/ingestion/ws"

// channelPermissions are what a connection's role needs to subscribe to each channel, matching the REST routes that serve the same data: runs need ingestion:view and search reindex status needs users:manage.
var channelPermissions = map[string][2]string{
	"job_runs":       {"ingestion", "view"},
	"search_reindex": {"users", "manage"},
}

// refreshInterval is how long a connection runs before its credential is checked again, so signing out, deactivation, a password reset, a deleted key or a role change reaches open connections within it.
const refreshInterval = 60 * time.Second

// tokenKey holds the credential a connection opened with in its context, so later checks can authenticate it again.
type tokenKey struct{}

// connecting admits a connection with token only when the REST API would admit the same credential to the runs list, reusing its authentication so the two cannot drift apart. The connection is due for another check after refreshInterval, or when its token expires if sooner.
func (h *Hub) connecting(ctx context.Context, token string) (centrifuge.ConnectReply, error) {
	ctx = context.WithValue(ctx, tokenKey{}, token)
	authed, status := h.authenticated(ctx)
	if status != http.StatusOK {
		return centrifuge.ConnectReply{}, connectError(status)
	}
	if status := common.CheckPermission(authed, h.userSvc, "ingestion", "view"); status != http.StatusOK {
		return centrifuge.ConnectReply{}, connectError(status)
	}
	p, ok := common.PrincipalFromContext(authed)
	if !ok {
		return centrifuge.ConnectReply{}, centrifuge.ErrorPermissionDenied
	}
	return centrifuge.ConnectReply{
		Context:     ctx,
		Credentials: &centrifuge.Credentials{UserID: p.ID(), ExpireAt: nextCheck(token)},
	}, nil
}

// authenticated runs REST authentication on the credential the connection opened with, so each check sees the account, key and roles as they are now rather than when it connected.
func (h *Hub) authenticated(ctx context.Context) (context.Context, int) {
	token, ok := ctx.Value(tokenKey{}).(string)
	if !ok {
		return nil, http.StatusUnauthorized
	}
	return common.AuthenticateToken(ctx, h.userSvc, h.authSvc, h.cfg, wsPath, token)
}

// nextCheck is when a connection opened with token must be checked again: after refreshInterval, or when the token says it expires if that is sooner. The expiry is read without verifying the token, which only ever brings the check forward.
func nextCheck(token string) int64 {
	next := time.Now().Add(refreshInterval).Unix()
	var claims jwt.RegisteredClaims
	if _, _, err := jwt.NewParser().ParseUnverified(token, &claims); err == nil && claims.ExpiresAt != nil {
		next = min(next, claims.ExpiresAt.Unix())
	}
	return next
}

// connectError turns the status REST would have answered with into a centrifuge error, keeping server faults apart from refusals so a client does not treat an outage as a bad credential.
func connectError(status int) error {
	if status >= http.StatusInternalServerError {
		return centrifuge.ErrorInternal
	}
	return centrifuge.ErrorPermissionDenied
}

// subscribing lets the connection whose context is ctx subscribe to channel only when its credential, authenticated again, still grants the channel's permission.
func (h *Hub) subscribing(ctx context.Context, channel string) error {
	perm, ok := channelPermissions[channel]
	if !ok {
		return centrifuge.ErrorPermissionDenied
	}
	authed, status := h.authenticated(ctx)
	if status != http.StatusOK {
		return connectError(status)
	}
	if status := common.CheckPermission(authed, h.userSvc, perm[0], perm[1]); status != http.StatusOK {
		return connectError(status)
	}
	return nil
}

// refreshing checks an open connection again when it falls due: it ends when REST would no longer admit its credential to the runs list, and otherwise returns the subscribed channels it may no longer read, to be dropped, with the time of the next check. The check is not the member's activity, so an idle open tab does not keep them looking active.
func (h *Hub) refreshing(ctx context.Context, channels []string) (centrifuge.RefreshReply, []string, error) {
	authed, status := h.authenticated(common.NotActivity(ctx))
	if status == http.StatusOK {
		status = common.CheckPermission(authed, h.userSvc, "ingestion", "view")
	}
	if status >= http.StatusInternalServerError {
		return centrifuge.RefreshReply{}, nil, centrifuge.ErrorInternal
	}
	if status != http.StatusOK {
		return centrifuge.RefreshReply{Expired: true}, nil, nil
	}

	var lost []string
	for _, channel := range channels {
		perm, ok := channelPermissions[channel]
		if !ok || common.CheckPermission(authed, h.userSvc, perm[0], perm[1]) != http.StatusOK {
			lost = append(lost, channel)
		}
	}
	token, _ := ctx.Value(tokenKey{}).(string)
	return centrifuge.RefreshReply{ExpireAt: nextCheck(token)}, lost, nil
}

// Start starts the hub
func (h *Hub) Start(ctx context.Context) {
	h.ctx, h.cancel = context.WithCancel(ctx)

	h.node.OnConnecting(func(ctx context.Context, event centrifuge.ConnectEvent) (reply centrifuge.ConnectReply, err error) {
		defer fault.Caught(fault.About{"client_id": event.ClientID}, "Connecting a WebSocket client failed", func() { reply, err = centrifuge.ConnectReply{}, centrifuge.ErrorInternal })
		log.Debug().
			Str("client_id", event.ClientID).
			Str("transport", string(event.Transport.Name())).
			Bool("has_token", event.Token != "").
			Msg("Client connecting")

		return h.connecting(ctx, event.Token)
	})

	h.node.OnConnect(func(client *centrifuge.Client) {
		log.Debug().
			Str("client_id", client.ID()).
			Str("user_id", client.UserID()).
			Msg("WebSocket client connected")

		// Set up client-level event handlers
		client.OnSubscribe(func(event centrifuge.SubscribeEvent, cb centrifuge.SubscribeCallback) {
			defer fault.Caught(fault.About{"client_id": client.ID()}, "Subscribing a WebSocket client failed", func() { cb(centrifuge.SubscribeReply{}, centrifuge.ErrorInternal) })
			log.Debug().
				Str("client_id", client.ID()).
				Str("channel", event.Channel).
				Msg("Client subscribing to channel")

			if err := h.subscribing(client.Context(), event.Channel); err != nil {
				cb(centrifuge.SubscribeReply{}, err)
				log.Warn().
					Str("client_id", client.ID()).
					Str("channel", event.Channel).
					Msg("Client subscription denied")
				return
			}
			cb(centrifuge.SubscribeReply{}, nil)
			log.Debug().
				Str("client_id", client.ID()).
				Str("channel", event.Channel).
				Msg("Client subscribed successfully")
		})

		// The connection is checked again whenever its ExpireAt falls due and closed once its credential no longer holds.
		client.OnRefresh(func(_ centrifuge.RefreshEvent, cb centrifuge.RefreshCallback) {
			defer fault.Caught(fault.About{"client_id": client.ID()}, "Checking a WebSocket client again failed", func() { cb(centrifuge.RefreshReply{}, centrifuge.ErrorInternal) })
			reply, lost, err := h.refreshing(client.Context(), client.Channels())
			for _, channel := range lost {
				client.Unsubscribe(channel)
			}
			if reply.Expired {
				log.Debug().Str("client_id", client.ID()).Msg("WebSocket client credential no longer valid")
			}
			cb(reply, err)
		})

		client.OnDisconnect(func(event centrifuge.DisconnectEvent) {
			log.Debug().
				Str("client_id", client.ID()).
				Str("reason", event.Reason).
				Msg("WebSocket client disconnected")
		})
	})

	// Run the node
	if err := h.node.Run(); err != nil {
		log.Fatal().Err(err).Msg("Failed to run centrifuge node")
	}

	// Give the node a moment to fully initialize its internal goroutines
	time.Sleep(100 * time.Millisecond)

	log.Info().Msg("WebSocket hub (Centrifuge) started and ready")
}

// Stop stops the hub
func (h *Hub) Stop() {
	if h.cancel != nil {
		h.cancel()
	}
	if h.node != nil {
		_ = h.node.Shutdown(context.Background())
	}
	log.Info().Msg("WebSocket hub (Centrifuge) stopped")
}

// Publish publishes a message to a channel
func (h *Hub) Publish(channel string, data []byte) error {
	_, err := h.node.Publish(channel, data)
	return err
}

// Node returns the underlying centrifuge node
func (h *Hub) Node() *centrifuge.Node {
	return h.node
}

// Broadcast sends an event to the job_runs channel
func (h *Hub) Broadcast(eventType EventType, payload map[string]interface{}) {
	event := Event{
		Type:      eventType,
		Payload:   payload,
		Timestamp: time.Now(),
	}

	data, err := json.Marshal(event)
	if err != nil {
		log.Error().Err(err).Msg("Failed to marshal event")
		return
	}

	if err := h.Publish("job_runs", data); err != nil {
		log.Error().Err(err).Str("event_type", string(eventType)).Msg("Failed to publish event")
	} else {
		log.Debug().
			Str("event_type", string(eventType)).
			Int("payload_size", len(data)).
			Int("subscribers", h.node.Hub().NumSubscribers("job_runs")).
			Int("clients", h.ClientCount()).
			Msg("Event broadcast to job_runs channel")
	}
}

// ClientCount returns the number of connected clients
func (h *Hub) ClientCount() int {
	return h.node.Hub().NumClients()
}
