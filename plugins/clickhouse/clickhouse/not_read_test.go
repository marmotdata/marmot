package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWhyADatabaseWasNotRead(t *testing.T) {
	assert.Equal(t, "Memory limit exceeded", whyUnread(fmt.Errorf("querying tables: %w", &clickhouse.Exception{Code: 241, Message: "Memory limit exceeded"})))
	assert.Equal(t, "it took too long to answer", whyUnread(fmt.Errorf("querying tables: %w", context.DeadlineExceeded)))
	assert.Equal(t, "the connection failed", whyUnread(errors.New("dial tcp 10.0.0.1:9000: connection refused")))
}

func TestDatabasesThatFailedTheSameWayShareOneReason(t *testing.T) {
	s := &Source{config: &Config{Host: "ch.example.com", Port: 9000}}
	assert.Empty(t, s.notReadParts(nil))

	parts := s.notReadParts([]unreadDatabase{{"crm", "Memory limit exceeded"}, {"shop", "it took too long to answer"}, {"hr", "Memory limit exceeded"}})
	require.Len(t, parts, 3)
	assert.Equal(t, assetMRN(s.config, "Database", "crm"), parts[0].Under)
	assert.Equal(t, "The tables of the databases crm and hr could not be read: Memory limit exceeded.", parts[0].Reason)
	assert.Equal(t, parts[0].Reason, parts[2].Reason)
	assert.Equal(t, "The tables of the database shop could not be read: it took too long to answer.", parts[1].Reason)
}
