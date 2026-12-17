//go:build !linux

package sandbox

import (
	"context"
	"errors"
	"net"
	"os"
)

// checkSocket makes sure a resolved path is a socket and nothing else.
func checkSocket(resolved string) error {
	info, err := os.Lstat(resolved)
	if err != nil {
		return errors.New("it does not exist or cannot be reached")
	}
	if info.Mode()&os.ModeSocket == 0 {
		return errors.New("it is not a socket")
	}
	return nil
}

// dialSocketFile connects to a Unix socket after checking that the resolved path is one.
func dialSocketFile(ctx context.Context, resolved string) (net.Conn, error) {
	if err := checkSocket(resolved); err != nil {
		return nil, err
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", resolved)
	if err != nil {
		return nil, errors.New("nothing is listening on it, or Marmot may not connect to it")
	}
	return conn, nil
}
