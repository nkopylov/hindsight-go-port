// Command hshealth is the container healthcheck, as the images have no shell or wget: it requests
// an http:// URL and exits 0 on a 2xx answer, 1 otherwise. Without a URL it checks the server's
// /health on 127.0.0.1:$HINDSIGHT_API_PORT (default 8888). It speaks HTTP/1.0 over net rather
// than net/http: 2.4 MB instead of 5.9 MB.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stderr))
}

func run(args []string, getenv func(string) string, stderr io.Writer) int {
	fs := flag.NewFlagSet("hshealth", flag.ContinueOnError)
	fs.SetOutput(stderr)
	post := fs.String("post", "", "send this JSON body with POST instead of a GET")
	timeout := fs.Duration("timeout", 4*time.Second, "time limit of the request")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	target := fs.Arg(0)
	if target == "" {
		port := getenv("HINDSIGHT_API_PORT")
		if port == "" {
			port = "8888"
		}
		target = "http://127.0.0.1:" + port + "/health"
	}
	status, err := check(target, *post, *timeout)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "hshealth:", err)
		return 1
	}
	if status < 200 || status > 299 {
		_, _ = fmt.Fprintf(stderr, "hshealth: %s answered %d\n", target, status)
		return 1
	}
	return 0
}

func check(target, body string, timeout time.Duration) (int, error) {
	u, err := url.Parse(target)
	if err != nil {
		return 0, err
	}
	if u.Scheme != "http" || u.Host == "" {
		return 0, fmt.Errorf("want an http:// URL, got %q", target)
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), "80")
	}
	conn, err := net.DialTimeout("tcp", host, timeout)
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		return 0, err
	}
	method, extra := "GET", ""
	if body != "" {
		method = "POST"
		extra = fmt.Sprintf("Content-Type: application/json\r\nContent-Length: %d\r\n", len(body))
	}
	req := fmt.Sprintf("%s %s HTTP/1.0\r\nHost: %s\r\n%sConnection: close\r\n\r\n%s", method, u.RequestURI(), u.Host, extra, body)
	if _, err := io.WriteString(conn, req); err != nil {
		return 0, err
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return 0, err
	}
	var proto string
	var status int
	if _, err := fmt.Sscanf(line, "%s %d", &proto, &status); err != nil || !strings.HasPrefix(proto, "HTTP/") {
		return 0, fmt.Errorf("bad status line %q", strings.TrimSpace(line))
	}
	return status, nil
}
