package apiserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

// bindError is a failed bind, worded like the OS error the reference prints.
type bindError struct{ errno syscall.Errno }

func (e *bindError) Error() string {
	msg := e.errno.Error()
	r, n := utf8.DecodeRuneInString(msg)
	return fmt.Sprintf("[Errno %d] %c%s", int(e.errno), unicode.ToUpper(r), msg[n:])
}

func (e *bindError) Unwrap() error { return e.errno }

// portBindError binds host:port the way the server will (SO_REUSEADDR) without listening, so
// nothing can connect, and releases the socket at once.
func portBindError(host string, port int) error {
	family := syscall.AF_INET
	if strings.Contains(host, ":") {
		family = syscall.AF_INET6
	}
	sa, err := sockaddr(host, port, family)
	if err != nil {
		return err
	}
	fd, err := syscall.Socket(family, syscall.SOCK_STREAM, 0)
	if err != nil {
		return wrapErrno(err)
	}
	defer func() { _ = syscall.Close(fd) }()
	if err := syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); err != nil {
		return wrapErrno(err)
	}
	return wrapErrno(syscall.Bind(fd, sa))
}

func wrapErrno(err error) error {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return &bindError{errno: errno}
	}
	return err
}

func sockaddr(host string, port int, family int) (syscall.Sockaddr, error) {
	if port < 0 || port > 65535 {
		return nil, &startupError{msg: "bind(): port must be 0-65535."}
	}
	var ip net.IP
	if host != "" {
		if ip = net.ParseIP(host); ip == nil {
			network := "ip4"
			if family == syscall.AF_INET6 {
				network = "ip6"
			}
			ips, err := net.DefaultResolver.LookupIP(context.Background(), network, host)
			if err != nil || len(ips) == 0 {
				return nil, fmt.Errorf("cannot resolve %s: %v", host, err)
			}
			ip = ips[0]
		}
	}
	if family == syscall.AF_INET6 {
		sa := &syscall.SockaddrInet6{Port: port}
		copy(sa.Addr[:], ip.To16())
		return sa, nil
	}
	sa := &syscall.SockaddrInet4{Port: port}
	if ip != nil {
		v4 := ip.To4()
		if v4 == nil {
			return nil, &bindError{errno: syscall.EAFNOSUPPORT}
		}
		copy(sa.Addr[:], v4)
	}
	return sa, nil
}

// waitForPort probes the bind, retrying "address in use" every interval until grace has
// passed: a previous instance may still be releasing the port.
func waitForPort(host string, port int, grace, interval time.Duration) error {
	start := clock.MonoNow()
	err := portBindError(host, port)
	for err != nil && errors.Is(err, syscall.EADDRINUSE) && clock.Since(start) < grace {
		time.Sleep(interval)
		err = portBindError(host, port)
	}
	return err
}
