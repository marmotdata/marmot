package googledrive

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"google.golang.org/api/googleapi"
)

// retryWaits are the waits between tries of one read. Google counts reads by the minute, so together they last a little longer.
var retryWaits = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second}

// refused reports whether Google said that the login may not read something or that it isn't there, and not that it could not answer now.
func refused(err error) bool {
	var e *googleapi.Error
	if !errors.As(err, &e) {
		return false
	}
	return e.Code == http.StatusNotFound || e.Code == http.StatusForbidden && !overQuota(e)
}

// overQuota reports whether an error is about too many reads. Some Google APIs say that with a 403.
func overQuota(e *googleapi.Error) bool {
	return e.Code == http.StatusTooManyRequests || slices.ContainsFunc(e.Errors, func(i googleapi.ErrorItem) bool {
		return i.Reason == "rateLimitExceeded" || i.Reason == "userRateLimitExceeded" || i.Reason == "quotaExceeded"
	})
}

// again makes a read, and makes it again while Google has too much to do. Once a read was refused to the end, the others are tried once each, so an outage doesn't hold up a run of many spreadsheets.
func (s *sheetsClient) again(ctx context.Context, read func() error) error {
	for _, wait := range retryWaits {
		err := read()
		var e *googleapi.Error
		if err == nil || s.gaveUp.Load() || !errors.As(err, &e) || !overQuota(e) && e.Code < http.StatusInternalServerError {
			return err
		}
		if s.sleep(ctx, wait) != nil {
			return err
		}
	}
	err := read()
	if err != nil && !refused(err) {
		s.gaveUp.Store(true)
	}
	return err
}

func sleep(ctx context.Context, wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
