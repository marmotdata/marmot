package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	"github.com/ClickHouse/clickhouse-go/v2"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// maxNamedDatabases bounds the databases one reason names, so that why they weren't read is never cut off.
const maxNamedDatabases = 5

// unreadDatabase is a database whose tables a run could not read.
type unreadDatabase struct{ name, why string }

// whyUnread says why a database could not be read, in the server's own words where it gave any. Errors of the connection are left to the log, as they repeat its settings.
func whyUnread(err error) string {
	var said *clickhouse.Exception
	var network net.Error
	switch {
	case errors.As(err, &said):
		return said.Message
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		return "it took too long to answer"
	default:
		return "the connection failed"
	}
}

// notReadParts names the databases a run could not read, so that Marmot keeps what earlier runs found there. Those that failed the same way share one reason.
func (s *Source) notReadParts(unread []unreadDatabase) []pluginsdk.NotRead {
	names := map[string][]string{}
	for _, d := range unread {
		names[d.why] = append(names[d.why], d.name)
	}
	parts := make([]pluginsdk.NotRead, len(unread))
	for i, d := range unread {
		parts[i] = pluginsdk.NotRead{
			Under:  assetMRN(s.config, "Database", d.name),
			Reason: fmt.Sprintf("The tables of %s could not be read: %s.", inDatabases(names[d.why]), strings.TrimSuffix(d.why, ".")),
		}
	}
	return parts
}

func inDatabases(names []string) string {
	switch n := len(names); {
	case n == 1:
		return "the database " + names[0]
	case n > maxNamedDatabases:
		return fmt.Sprintf("the databases %s and %d more", strings.Join(names[:maxNamedDatabases], ", "), n-maxNamedDatabases)
	default:
		return fmt.Sprintf("the databases %s and %s", strings.Join(names[:n-1], ", "), names[n-1])
	}
}
