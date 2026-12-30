package pluginserve

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

// StopSignals is how a serving process is asked to stop: ctx ends at the first SIGINT or SIGTERM, from when ServeOptions.Drain lets what is running finish, and cutOff, for ServeOptions.CutOff, is closed at the second. Call release once done.
func StopSignals(parent context.Context) (ctx context.Context, cutOff <-chan struct{}, release func()) {
	ctx, cancel := context.WithCancel(parent)
	asked, cut, done := make(chan os.Signal, 2), make(chan struct{}), make(chan struct{})
	signal.Notify(asked, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		select {
		case <-asked:
			cancel()
		case <-done:
			return
		}
		select {
		case <-asked:
			close(cut)
		case <-done:
		}
	}()
	return ctx, cut, func() {
		signal.Stop(asked)
		cancel()
		close(done)
	}
}
