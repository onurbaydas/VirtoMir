package flows

import (
	"context"
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
)

func netlinkError(code int32) error { return unix.Errno(code) }

// dumpNetlink reads the connection table over netlink. It only asks; nothing is changed.
func dumpNetlink(ctx context.Context) ([]Conn, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_NETFILTER)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Sec: 5}); err != nil {
		return nil, err
	}
	_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUF, 1<<20)
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return nil, err
	}
	var out []Conn
	buf := make([]byte, 1<<16)
	for i, family := range []byte{unix.AF_INET, unix.AF_INET6} {
		if err := unix.Sendto(fd, dumpRequest(family, uint32(i+1)), 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
			return nil, err
		}
		for done := false; !done; {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			n, _, err := unix.Recvfrom(fd, buf, 0)
			if errors.Is(err, unix.EINTR) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("the kernel's connection table: %w", err)
			}
			var cs []Conn
			if cs, done, err = parseNetlink(buf[:n]); err != nil {
				return nil, fmt.Errorf("the kernel's connection table: %w", err)
			}
			out = append(out, cs...)
		}
	}
	return out, nil
}
