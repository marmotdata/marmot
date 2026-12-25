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

// refused reports whether Google's answer is about the spreadsheet and will be the same next time: the login may not read it, it isn't there or it can't be read as one. A 401 is about the login, so it isn't among them.
func refused(err error) bool {
	var e *googleapi.Error
	if !errors.As(err, &e) {
		return false
	}
	return e.Code == http.StatusBadRequest || e.Code == http.StatusNotFound || e.Code == http.StatusForbidden && !overQuota(e)
}

// overQuota reports whether an error is about too many reads. Some Google APIs say that with a 403.
func overQuota(e *googleapi.Error) bool {
	return e.Code == http.StatusTooManyRequests || slices.ContainsFunc(e.Errors, func(i googleapi.ErrorItem) bool {
		return i.Reason == "rateLimitExceeded" || i.Reason == "userRateLimitExceeded" || i.Reason == "quotaExceeded"
	})
}

// again makes a read, and makes it again while Google has too much to do. Once a read failed on every try and no other got through lately, the others are tried once each until one does, so an outage doesn't hold up a run of many spreadsheets.
func (s *sheetsClient) again(ctx context.Context, read func() error) error {
	for i := 0; ; i++ {
		err := read()
		if err == nil {
			s.last.Store(time.Now().UnixNano())
			s.gaveUp.Store(false)
		}
		var e *googleapi.Error
		if err == nil || s.gaveUp.Load() || !errors.As(err, &e) || !overQuota(e) && e.Code < http.StatusInternalServerError {
			return err
		}
		if i >= len(retryWaits) {
			// While other reads get through there is no outage, and a quota is shared with them and not gone.
			if time.Since(time.Unix(0, s.last.Load())) >= time.Minute {
				s.gaveUp.Store(true)
				return err
			}
			if !overQuota(e) {
				return err
			}
		}
		if s.sleep(ctx, retryWaits[min(i, len(retryWaits)-1)]) != nil {
			return err
		}
	}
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
