package pluginserve

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// A replica that crashed keeps its session until its heartbeat is too old. Until then a forward goes to the one that took over, whichever id sorts first.
func TestRemoteReplicasPutsTheOneHeardFromLastFirst(t *testing.T) {
	db := pgtest.TempDB(t)
	s, ctx, owner := NewStore(db), t.Context(), uuid.NewString()
	const low, high = "00000000-0000-0000-0000-000000000001", "ffffffff-ffff-ffff-ffff-ffffffffffff"
	for _, ids := range [][2]string{{low, high}, {high, low}} {
		crashed, took := ids[0], ids[1]
		_, err := db.Exec(ctx, `DELETE FROM plugin_serve_sessions`)
		require.NoError(t, err)
		for id, ago := range map[string]string{crashed: "30 seconds", took: "0 seconds"} {
			_, err := db.Exec(ctx, `
				WITH e AS (INSERT INTO plugin_serve_enrolments (principal_type, principal_id, audit_subject, sources, public_key_sha256, credential_type, expires_at)
					VALUES ('user', $1, 'user:a', '{counter}', '\x00', 'user_api_key', NOW() + INTERVAL '1 hour') RETURNING id)
				INSERT INTO plugin_serve_sessions (enrolment_id, replica_id, replica_address, heartbeat_at) SELECT id, $2, '10.0.0.1:8443', NOW() - $3::interval FROM e`, owner, id, ago)
			require.NoError(t, err)
		}
		got, err := s.remoteReplicas(ctx, "counter", "user", owner, uuid.NewString(), time.Minute)
		require.NoError(t, err)
		require.Len(t, got, 2)
		require.Equal(t, took, got[0].id)
	}
}
