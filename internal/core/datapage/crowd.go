package datapage

import (
	"context"
	"errors"
	"time"
)

// ErrCrowded means that others kept the server's room for pages for as long as one waits for it.
var ErrCrowded = errors.New("too many pages are being opened at once")

const (
	// maxOpen is how many pages the server holds open at once. A page can be 8 results of 1,000 rows, so each one takes memory until its answer is written.
	maxOpen = 4
	// maxOpenWait is how long an opening waits for others to end.
	maxOpenWait = 5 * time.Second
)

// Room waits until the server has room to open another page and returns what gives it back. Whoever opens a page of someone signed in calls it first and gives it back once the answer is written, but before it is sent, or a slow connection would keep others out. OpenLink does so itself.
func (s *Service) Room(ctx context.Context) (leave func(), err error) {
	enough := time.NewTimer(maxOpenWait)
	defer enough.Stop()
	select {
	case s.open <- struct{}{}:
		return func() { <-s.open }, nil
	case <-enough.C:
	case <-ctx.Done():
	}
	return nil, ErrCrowded
}
