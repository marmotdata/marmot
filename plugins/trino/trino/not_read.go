package trino

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/trinodb/trino-go-client/trino"
)

// maxNamedParts bounds the parts one reason names, so that why they weren't read is never cut off.
const maxNamedParts = 5

// unreadPart is a catalog, or a schema in one, that a run could not list.
type unreadPart struct{ catalog, name, why string }

// whyUnread says why a list could not be read, in the server's own words where it gave any. Errors of the connection are left to the log, as they repeat its settings.
func whyUnread(err error) string {
	var refused *trino.ErrQueryFailed
	var network net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		return "it took too long to answer"
	case errors.As(err, &refused) && refused.StatusCode != 0 && refused.Reason != nil:
		return refused.Reason.Error()
	default:
		return "the connection failed"
	}
}

// notReadParts names what a run could not read, so that Marmot keeps what earlier runs found there. Parts that failed the same way share one reason. Without catalog assets nothing says what was in which catalog, so then every table and view that this run didn't send is kept.
func (s *Source) notReadParts(unread []unreadPart) []pluginsdk.NotRead {
	names := map[string][]string{}
	for _, u := range unread {
		names[u.why] = append(names[u.why], u.name)
	}
	var parts []pluginsdk.NotRead
	for _, u := range unread {
		reason := fmt.Sprintf("The tables of %s could not be read: %s. Leave out a catalog that isn't meant to be read with Exclude Catalogs.", list(names[u.why]), strings.TrimSuffix(u.why, "."))
		if s.config.IncludeCatalogs {
			parts = append(parts, pluginsdk.NotRead{Under: s.config.catalogMRN(u.catalog), Reason: reason})
			continue
		}
		parts = append(parts, pluginsdk.NotRead{Type: "Table", Reason: reason}, pluginsdk.NotRead{Type: "View", Reason: reason})
	}
	return parts
}

func list(names []string) string {
	switch n := len(names); {
	case n == 1:
		return names[0]
	case n > maxNamedParts:
		return fmt.Sprintf("%s and %d more", strings.Join(names[:maxNamedParts], ", "), n-maxNamedParts)
	default:
		return strings.Join(names[:n-1], ", ") + " and " + names[n-1]
	}
}
