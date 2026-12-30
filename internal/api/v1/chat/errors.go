package chat

import (
	"errors"
	"net/http"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
)

const noKey = "Marmot has no encryption key, so it cannot keep the bot's token. Make a key with marmot generate-encryption-key, set it as server.encryption_key and restart Marmot"

// refusals are the errors whose own words are for the person who asked.
var refusals = []struct {
	err    error
	status int
	code   string
}{
	{chatops.ErrNotFound, http.StatusNotFound, "not_found"},
	{chatops.ErrForbidden, http.StatusForbidden, "not_allowed"},
	{chatops.ErrResultsForbidden, http.StatusForbidden, "not_allowed"},
	{chatops.ErrExists, http.StatusConflict, "exists"},
	{chatops.ErrAnswersElsewhere, http.StatusConflict, "answers_elsewhere"},
	{chatops.ErrExternal, http.StatusConflict, "external_channel"},
	{chatops.ErrConnected, http.StatusConflict, "already_connected"},
	{chatops.ErrReadOnly, http.StatusConflict, "from_config"},
	{chatops.ErrApproveFixed, http.StatusConflict, "from_config"},
	{chatops.ErrDisabled, http.StatusConflict, "chat_disabled"},
	{chatops.ErrConnection, http.StatusConflict, "not_working"},
	{chatops.ErrNotLinked, http.StatusConflict, "not_linked"},
}

// respond answers with what went wrong. Only what Marmot or a platform says about the request is shown. Anything else may name the database, so it goes to the log.
func respond(w http.ResponseWriter, r *http.Request, err error) {
	var invalid *chatops.ValidationError
	if errors.As(err, &invalid) {
		common.RespondCoded(w, http.StatusBadRequest, "invalid", invalid.Message)
		return
	}
	if errors.Is(err, chatops.ErrNoEncryption) {
		common.RespondCoded(w, http.StatusBadRequest, "no_encryption_key", noKey)
		return
	}
	for _, known := range refusals {
		if errors.Is(err, known.err) {
			common.RespondCoded(w, known.status, known.code, known.err.Error())
			return
		}
	}
	var verify *chatops.VerifyError
	if errors.As(err, &verify) && (verify.Refused || len(verify.Missing) > 0) {
		common.RespondCoded(w, http.StatusBadRequest, "not_ready", verify.Error())
		return
	}
	if fromPlatform(err) {
		common.RespondCoded(w, http.StatusBadGateway, "platform", err.Error())
		return
	}
	log.Error().Err(err).Str("path", r.URL.Path).Str("request_id", w.Header().Get(common.RequestIDHeader)).Msg("A request about chat failed")
	common.RespondCoded(w, http.StatusInternalServerError, "failed", "Marmot could not do this. Its log says why")
}

// fromPlatform reports whether err is what a chat platform answered, or that it did not. Its tokens were taken out where it was made.
func fromPlatform(err error) bool {
	var (
		verify  *chatops.VerifyError
		api     *chat.APIError
		limited *chat.RateLimitedError
	)
	return errors.As(err, &verify) || errors.As(err, &api) || errors.As(err, &limited) ||
		errors.Is(err, chat.ErrFatal) || errors.Is(err, chat.ErrGone) || errors.Is(err, chat.ErrUnreachable)
}
