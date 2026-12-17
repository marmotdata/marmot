package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

// dialSocketFile connects to a Unix socket through a descriptor opened on it first, so what is checked to be a socket is what is connected to, whatever happens to the path in between.
func dialSocketFile(ctx context.Context, resolved string) (net.Conn, error) {
	fd, err := unix.Open(resolved, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, errors.New("it does not exist or cannot be reached")
	}
	defer func() { _ = unix.Close(fd) }()
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return nil, errors.New("it is not a socket")
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", fmt.Sprintf("/proc/self/fd/%d", fd))
	if err != nil {
		return nil, errors.New("nothing is listening on it, or Marmot may not connect to it")
	}
	return conn, nil
}
