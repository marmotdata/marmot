package v1

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// The people who manage models hear once per model and reason that it was refused data, and nobody else does.
func TestModelManagersHearOnceOfARefusal(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := t.Context()
	person := func(name, role string) string {
		var id string
		require.NoError(t, db.QueryRow(ctx, `INSERT INTO users (username, name) VALUES ($1, $1) RETURNING id`, name).Scan(&id))
		_, err := db.Exec(ctx, `INSERT INTO user_roles (user_id, role_id) SELECT $1, id FROM roles WHERE name = $2`, id, role)
		require.NoError(t, err)
		return id
	}
	manager, member := person("mia", "admin"), person("ben", "user")
	told := func(id string) (n int) {
		require.NoError(t, db.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE user_id = $1`, id).Scan(&n))
		return n
	}
	tell := newRefusalNotice(db, notification.NewService(notification.NewPostgresRepository(db), nil, notification.WithDB(db)))
	hosted := modelconn.Connection{ID: "c1", Name: "Hosted", Location: modelconn.LocationExternal}
	refusal := modelconn.Refusal{Connection: hosted, Reason: modelconn.ReasonSensitive}
	before := told(manager)

	tell(ctx, refusal)
	tell(ctx, refusal)
	assert.Equal(t, before+1, told(manager))
	assert.Zero(t, told(member))
	var title, message, link string
	require.NoError(t, db.QueryRow(ctx, `SELECT title, message, data->>'link' FROM notifications WHERE user_id = $1 ORDER BY created_at DESC LIMIT 1`, manager).Scan(&title, &message, &link))
	assert.Equal(t, "Hosted was not sent personal or confidential data", title)
	assert.Contains(t, message, "Answers and agents that need it stop")
	assert.Equal(t, "/settings/models", link)

	refusal.Reason = modelconn.ReasonUntraced
	tell(ctx, refusal)
	refusal.Connection.ID = "c2"
	tell(ctx, refusal)
	assert.Equal(t, before+3, told(manager))
}

func TestARefusalSaysWhatToDoAboutIt(t *testing.T) {
	near := modelconn.Connection{Name: "Near"}
	_, message := refusalWords(modelconn.Refusal{Connection: near, Reason: modelconn.ReasonSensitive})
	assert.Contains(t, message, "Set where it runs in Settings > Models")
	near.ReadOnly = true
	_, message = refusalWords(modelconn.Refusal{Connection: near, Reason: modelconn.ReasonSensitive})
	assert.Contains(t, message, "Set its location in Marmot's configuration")
	near.Location = modelconn.LocationExternal
	title, message := refusalWords(modelconn.Refusal{Connection: near, Reason: modelconn.ReasonUntraced})
	assert.Equal(t, "Near was not sent what a tool, alert or webhook said", title)
	assert.Contains(t, message, "Choose in Settings > Models whether to treat it as such")

	// One that somebody keeps private data from is changed on itself, whatever the rule and the configuration say
	near.PrivateData = modelconn.PrivateDataWithheld
	_, message = refusalWords(modelconn.Refusal{Connection: near, Reason: modelconn.ReasonUntraced})
	assert.Contains(t, message, "change the model's private_data there")
	near.ReadOnly, near.Location = false, ""
	_, message = refusalWords(modelconn.Refusal{Connection: near, Reason: modelconn.ReasonSensitive})
	assert.Contains(t, message, "It is set not to be sent private data. Use another model for them, or change that in Settings > Models.")
	near = modelconn.Connection{Name: "Near", ReadOnly: true, Location: modelconn.LocationExternal}

	// Where only the configuration may add models, one added before that cannot be changed on the page
	_, message = refusalWords(modelconn.Refusal{Connection: modelconn.Connection{Name: "Near"}, Reason: modelconn.ReasonSensitive, Managed: true})
	assert.Contains(t, message, "Add it to Marmot's configuration with its location")
	assert.NotContains(t, message, "Settings")

	// What the configuration sets cannot be chosen on the page
	_, message = refusalWords(modelconn.Refusal{Connection: near, Reason: modelconn.ReasonUntraced, FixedBy: "models.sensitive_data.untraced"})
	assert.Contains(t, message, "models.sensitive_data.untraced in Marmot's configuration")
	assert.NotContains(t, message, "Settings")
}
