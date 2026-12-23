package schedules

import (
	"net/http"

	apiauth "github.com/marmotdata/marmot/internal/api/auth"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/safetext"
)

// actor is what people call whoever makes a request, saying so when it came with an API key or from an app and not from the person at the screen. A long name is cut and never what is said beside it.
func (h *Handler) actor(r *http.Request) string {
	p, ok := common.PrincipalFromContext(r.Context())
	if !ok || p == nil {
		return ""
	}
	mark := ""
	if cred, ok := common.CredentialFromContext(r.Context()); ok && cred.IsAPIKey() {
		mark = " (API key)"
	} else if apiauth.IssuedToApp(r, h.authSvc) {
		mark = " (connected app)"
	}
	return safetext.Truncate(safetext.Line(p.DisplayName()), runs.MaxCertificateActor-len(mark)) + mark
}

// mayTrust answers the request itself when config trusts another certificate than before and the assistant, a chat or an app signed in as a person asks. Whether a server is the right one is for somebody who can look at it. A person's API key, a service account and a Kubernetes workload may, since that is how a pipeline kept as code is written, and the pipeline names them.
func (h *Handler) mayTrust(w http.ResponseWriter, r *http.Request, config, before map[string]interface{}) bool {
	if err := runs.CheckCertificateField(config); err != nil {
		common.RespondError(w, http.StatusBadRequest, err.Error())
		return false
	}
	fingerprint := runs.CertificateFingerprint(config)
	if fingerprint == "" || fingerprint == runs.CertificateFingerprint(before) {
		return true
	}
	if !origin.IsAssistant(r.Context()) && !apiauth.IssuedToApp(r, h.authSvc) {
		return true
	}
	common.RespondError(w, http.StatusForbidden, "Only a person signed in to Marmot can trust a certificate. Open the pipeline in Marmot to do it")
	return false
}
