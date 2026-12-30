package redshift

import (
	"context"
	"fmt"
	"strings"
	"time"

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
