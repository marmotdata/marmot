// Package workloadidentity serves the OpenID Provider documents for the
// tokens Marmot mints, which are public as for any OIDC issuer, and lets
// administrators see and rotate the signing keys.
package workloadidentity

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/core/workloadidentity"
	"github.com/marmotdata/marmot/pkg/config"
)

type Handler struct {
	issuer      *workloadidentity.Issuer
	userService user.Service
	authService auth.Service
	config      *config.Config
}

func NewHandler(issuer *workloadidentity.Issuer, userService user.Service, authService auth.Service, config *config.Config) *Handler {
	return &Handler{issuer: issuer, userService: userService, authService: authService, config: config}
}

func (h *Handler) Routes() []common.Route {
	withAuth := common.WithAuth(h.userService, h.authService, h.config)
	// Reading the issuer is for anyone who sets up a pipeline's trust;
	// rotating its keys changes what every trusting system accepts, so it is
	// limited to administrators.
	read := common.RequirePermission(h.userService, "ingestion", "manage")
	admin := common.RequirePermission(h.userService, "users", "manage")
	return []common.Route{
		// Public: a relying party fetches these with no credentials, and
		// they hold only public keys.
		{Path: "/.well-known/openid-configuration", Method: http.MethodGet, Handler: h.discovery},
		{Path: "/.well-known/jwks.json", Method: http.MethodGet, Handler: h.jwks},
		{
			Path: "/api/v1/workload-identity", Method: http.MethodGet, Handler: h.get,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{withAuth, read},
		},
		{
			Path: "/api/v1/workload-identity/keys/rotate", Method: http.MethodPost, Handler: h.rotate,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{withAuth, admin},
		},
	}
}

// @Summary OpenID provider configuration for workload identity tokens
// @Description Discovery document for the tokens Marmot mints for its pipelines, secret stores and service accounts. Point a cloud's identity provider, a Kubernetes API server, Grafana or Vault at this issuer.
// @Tags workload_identity
// @Produce json
// @Success 200 {object} workloadidentity.Discovery
// @ID getOpenIDConfiguration
// @Router /.well-known/openid-configuration [get]
func (h *Handler) discovery(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "public, max-age=3600")
	common.RespondJSON(w, http.StatusOK, h.issuer.Discovery())
}

// @Summary JSON Web Key Set for workload identity tokens
// @Description The public keys Marmot's tokens are verified with: the signing key, the next key during a rotation, and replaced keys until the tokens they signed expire.
// @Tags workload_identity
// @Produce json
// @Success 200 {object} workloadidentity.JWKS
// @ID getJWKS
// @Router /.well-known/jwks.json [get]
func (h *Handler) jwks(w http.ResponseWriter, r *http.Request) {
	keys, err := h.issuer.JWKS(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to load workload identity keys")
		common.RespondError(w, http.StatusInternalServerError, "Failed to load signing keys")
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=300")
	common.RespondJSON(w, http.StatusOK, keys)
}

// Info is what a system trusting Marmot's identity is set up with.
type Info struct {
	Issuer  string `json:"issuer"`
	JWKSURI string `json:"jwks_uri"`
	// PipelineSubject is how pipelines are named in tokens: name
	// (pipeline:<name>) or id (pipeline-id:<uuid>).
	PipelineSubject string                     `json:"pipeline_subject"`
	Keys            []workloadidentity.KeyInfo `json:"keys"`
} // @name WorkloadIdentity

// @Summary Show Marmot's workload identity issuer
// @Description The issuer URL and key set URL a system trusts to accept Marmot's identity tokens, how pipelines are named in them, and the published keys. Never returns a private key.
// @Tags workload_identity
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} Info
// @Failure 403 {object} common.ErrorResponse
// @Router /workload-identity [get]
func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	h.respondInfo(w, r)
}

func (h *Handler) respondInfo(w http.ResponseWriter, r *http.Request) {
	keys, err := h.issuer.Keys(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to load workload identity keys")
		common.RespondError(w, http.StatusInternalServerError, "Failed to load signing keys")
		return
	}
	common.RespondJSON(w, http.StatusOK, Info{
		Issuer: h.issuer.IssuerURL(), JWKSURI: h.issuer.JWKSURL(), PipelineSubject: h.issuer.PipelineSubjectForm(), Keys: keys,
	})
}

// RotateRequest asks for a new signing key.
type RotateRequest struct {
	// Immediate signs with the new key at once and withdraws the others, so
	// tokens they signed stop verifying: for a key that may have leaked.
	Immediate bool `json:"immediate"`
	// OverlapHours is how long a graceful rotation publishes the new key
	// before it signs, so systems that cache the key set fetch it first.
	// Zero means 24.
	OverlapHours int `json:"overlap_hours,omitempty"`
} // @name WorkloadIdentityRotateRequest

// @Summary Rotate the workload identity signing key
// @Description Adds a new signing key. A graceful rotation publishes it now, signs with it after the overlap and keeps the old key published until its tokens expire, so nothing that trusts Marmot notices. An immediate rotation is for a key that may have leaked: it signs with the new key at once and withdraws the old one.
// @Tags workload_identity
// @Accept json
// @Produce json
// @Param request body RotateRequest false "Rotation"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} Info
// @Failure 400 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Router /workload-identity/keys/rotate [post]
func (h *Handler) rotate(w http.ResponseWriter, r *http.Request) {
	var req RotateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	if req.OverlapHours < 0 || req.OverlapHours > 24*30 {
		common.RespondError(w, http.StatusBadRequest, "overlap_hours must be between 0 and 720")
		return
	}
	key, err := h.issuer.Rotate(r.Context(), req.Immediate, time.Duration(req.OverlapHours)*time.Hour)
	if err != nil {
		log.Error().Err(err).Msg("Failed to rotate the workload identity signing key")
		common.RespondError(w, http.StatusInternalServerError, "Failed to rotate the signing key")
		return
	}
	by := ""
	if principal, ok := common.PrincipalFromContext(r.Context()); ok && principal != nil {
		by = principal.AuditSubject()
	}
	log.Warn().Bool("immediate", req.Immediate).Str("key_id", key.ID).Time("signs_from", key.SignsFrom).Str("by", by).Msg("Workload identity signing key rotated")
	h.respondInfo(w, r)
}
