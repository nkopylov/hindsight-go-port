//go:build integration

package pool

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"net/url"
	"testing"
)

// behindPooler is dsn through a relay that, like PgBouncer, answers a login with a process id of its own.
func behindPooler(t *testing.T, dsn string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	server := u.Host
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = client.Close() }()
				up, err := net.Dial("tcp", server)
				if err != nil {
					return
				}
				defer func() { _ = up.Close() }()
				go func() { _, _ = io.Copy(up, client); _ = up.Close() }()
				r := bufio.NewReader(up)
				for {
					head := make([]byte, 5)
					if _, err := io.ReadFull(r, head); err != nil {
						return
					}
					body := make([]byte, binary.BigEndian.Uint32(head[1:])-4)
					if _, err := io.ReadFull(r, body); err != nil {
						return
					}
					if head[0] == 'K' {
						binary.BigEndian.PutUint32(body, binary.BigEndian.Uint32(body)+1_000_000)
					}
					if _, err := client.Write(append(head, body...)); err != nil {
						return
					}
				}
			}()
		}
	}()
	u.Host = ln.Addr().String()
	q := u.Query()
	q.Set("sslmode", "disable")
	u.RawQuery = q.Encode()
	return u.String()
}
