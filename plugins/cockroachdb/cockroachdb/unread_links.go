package cockroachdb

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// viewLimit is how long the SQL of one view may take to read, which is milliseconds for nearly all. Tests shorten it.
var viewLimit = 10 * time.Second

// inTime gives what read gives, or the error of ctx once the time is up. The SQL reader can't be interrupted, so one that takes too long is left to finish by itself.
func inTime[T any](ctx context.Context, limit time.Duration, read func(context.Context) (T, error)) (T, error) {
	var none T
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	if ctx.Err() != nil {
		return none, ctx.Err()
	}
	type answer struct {
		value T
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		value, err := read(ctx)
		done <- answer{value, err}
	}()
	select {
	case a := <-done:
		if a.err != nil && ctx.Err() != nil {
			return none, ctx.Err()
		}
		return a.value, a.err
	case <-ctx.Done():
		return none, ctx.Err()
	}
}

// unreadView is a view whose SQL took too long to read.
type unreadView struct{ mrn, name string }

// viewsNotRead names the views whose links are not known, so that Marmot keeps the ones earlier runs found.
func viewsNotRead(views []unreadView) []pluginsdk.NotRead {
	if len(views) == 0 {
		return nil
	}
	names := make([]string, 0, maxNamedViews)
	for _, v := range views[:min(len(views), maxNamedViews)] {
		names = append(names, v.name)
	}
	reason := "The SQL of the view " + names[0] + " took too long to read, so the links it had stay as they were."
	if more := len(views) - len(names); more > 0 {
		reason = fmt.Sprintf("The SQL of %d views took too long to read, so the links they had stay as they were: %s and %d more.", len(views), strings.Join(names, ", "), more)
	} else if len(names) > 1 {
		reason = fmt.Sprintf("The SQL of %d views took too long to read, so the links they had stay as they were: %s and %s.", len(views), strings.Join(names[:len(names)-1], ", "), names[len(names)-1])
	}
	parts := make([]pluginsdk.NotRead, len(views))
	for i, v := range views {
		parts[i] = pluginsdk.NotRead{Under: v.mrn, Reason: reason}
	}
	return parts
}

// maxNamedViews bounds the views one reason names, as Marmot cuts off a long one.
const maxNamedViews = 5

// linksNotRead says that a kind of links of these assets could not be read, so that Marmot keeps the ones earlier runs found. An empty assetType means all of them.
func linksNotRead(assets []pluginsdk.Asset, assetType, what, dbName string, err error) []pluginsdk.NotRead {
	reason := fmt.Sprintf("The %s of the database %s could not be read, so the links it had stay as they were: %s.", what, dbName, strings.TrimSuffix(whyUnread(err), "."))
	var parts []pluginsdk.NotRead
	for _, a := range assets {
		if a.MRN != nil && (assetType == "" || a.Type == assetType) {
			parts = append(parts, pluginsdk.NotRead{Under: *a.MRN, Reason: reason})
		}
	}
	return parts
}

// whyUnread says why something could not be read, in the server's own words where it gave any. Errors of the connection are left to the log, as they repeat its settings.
func whyUnread(err error) string {
	var said *pgconn.PgError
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
