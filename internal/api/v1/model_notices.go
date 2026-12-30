package v1

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/accessexpiry"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/notification"
)

// newRefusalNotice tells the people who manage models that one was refused data, once for each model and reason, so a refusal in somebody's scheduled agent is not only in that agent's log.
func newRefusalNotice(db *pgxpool.Pool, notices *notification.Service) func(context.Context, modelconn.Refusal) {
	managers := accessexpiry.RoleHolders(db, "models", "manage")
	return func(ctx context.Context, r modelconn.Refusal) {
		to, err := managers(ctx)
		if err == nil && len(to) > 0 {
			title, message := refusalWords(r)
			_, err = notices.CreateOnce(ctx, "model-refused:"+r.Connection.ID+":"+string(r.Reason), notification.CreateNotificationInput{
				Recipients: to, Type: notification.TypeSystem, Title: title, Message: message, Data: map[string]any{"link": "/settings/models"},
			})
		}
		if err != nil {
			log.Warn().Err(err).Str("model", r.Connection.Name).Msg("Telling the people who manage models that one may not receive data failed")
		}
	}
}

func refusalWords(r modelconn.Refusal) (title, message string) {
	name := r.Connection.Name
	title, message = name+" was not sent personal or confidential data", "Answers and agents that need it stop."
	if r.Reason == modelconn.ReasonUntraced {
		title, message = name+" was not sent what a tool, alert or webhook said", "Marmot can't tell whether that is personal or confidential, so agents that need it stop."
	}
	switch {
	case r.Connection.PrivateData == modelconn.PrivateDataWithheld && r.Connection.ReadOnly:
		return title, message + " Marmot's configuration withholds it. Use another model for them, or change the model's private_data there."
	case r.Connection.PrivateData == modelconn.PrivateDataWithheld:
		return title, message + " It is set not to be sent private data. Use another model for them, or change that in Settings > Models."
	case r.Connection.Location != "" && r.FixedBy != "":
		return title, message + " Use another model for them, or change " + r.FixedBy + " in Marmot's configuration."
	case r.Connection.Location != "" && r.Reason == modelconn.ReasonUntraced:
		return title, message + " Choose in Settings > Models whether to treat it as such."
	case r.Connection.Location != "":
		return title, message + " Choose where it may go in Settings > Models."
	case r.Managed && !r.Connection.ReadOnly:
		return title, message + " Marmot doesn't know where the model runs. Add it to Marmot's configuration with its location."
	case r.Connection.ReadOnly:
		return title, message + " Marmot doesn't know where the model runs. Set its location in Marmot's configuration."
	}
	return title, message + " Marmot doesn't know where the model runs. Set where it runs in Settings > Models."
}
