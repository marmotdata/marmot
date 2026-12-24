package postgresql

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOnlyDatabasesTheLoginIsKeptOutOfAreLeftOutWithoutAWord(t *testing.T) {
	for code, want := range map[string]bool{"42501": true, "28000": true, "55000": true, "53300": false, "57014": false, "57P03": false} {
		assert.Equal(t, want, keptOut(fmt.Errorf("pinging database: %w", &pgconn.PgError{Code: code})), code)
	}
	assert.False(t, keptOut(context.DeadlineExceeded))
	assert.False(t, keptOut(errors.New("connection reset by peer")))
}

func TestWhyADatabaseWasNotRead(t *testing.T) {
	assert.Equal(t, "too many connections", whyUnread(fmt.Errorf("pinging database: %w", &pgconn.PgError{Code: "53300", Message: "too many connections"})))
	assert.Equal(t, "it took too long to answer", whyUnread(fmt.Errorf("pinging database: %w", context.DeadlineExceeded)))
	assert.Equal(t, "the connection failed", whyUnread(errors.New("failed to connect to `user=marmot database=shop`")))
}

func TestDatabasesThatFailedTheSameWayShareOneReason(t *testing.T) {
	s := &Source{config: &Config{Host: "db.example.com", Port: 5432}}
	assert.Empty(t, s.notReadParts(nil))

	parts := s.notReadParts([]unreadDatabase{{"crm", "too many connections"}, {"shop", "it took too long to answer"}, {"hr", "too many connections"}})
	require.Len(t, parts, 3)
	assert.Equal(t, assetMRN(s.config, "Database", "crm"), parts[0].Under)
	assert.Equal(t, "The tables of the databases crm and hr could not be read: too many connections.", parts[0].Reason)
	assert.Equal(t, parts[0].Reason, parts[2].Reason)
	assert.Equal(t, "The tables of the database shop could not be read: it took too long to answer.", parts[1].Reason)

	assert.Equal(t, "the databases a, b, c, d, e and 2 more", inDatabases([]string{"a", "b", "c", "d", "e", "f", "g"}))
}
