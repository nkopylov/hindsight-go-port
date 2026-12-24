package oauthstore

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// Random is secrets.token_urlsafe(n).
func Random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// ExpandUser replaces a leading "~" with the home directory.
func ExpandUser(path string) (string, error) {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path, nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, path[1:]), err
}

// WritePrivate is Write of text, in a directory that only the owner can enter when it has to be made.
func WritePrivate(path, text string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return Write(path, "."+filepath.Base(path)+".*.tmp", []byte(text))
}

// Loopback waits on 127.0.0.1 for the browser to come back from a sign-in.
type Loopback struct {
	Port     int
	server   *http.Server
	received chan url.Values
}

// BindError: the callback port is taken. Reason is the system's text.
type BindError struct{ Reason string }

func (e *BindError) Error() string { return e.Reason }

// Listen serves path on port, 0 for any free one. Only a request that carries state counts, so that a stray one
// cannot end the sign-in. page is the answer to it.
func Listen(port int, path, state, policy string, page func(url.Values) string) (*Loopback, error) {
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		reason := err.Error()
		if no := syscall.Errno(0); errors.As(err, &no) {
			reason = no.Error()
		}
		return nil, &BindError{Reason: reason}
	}
	l := &Loopback{Port: ln.Addr().(*net.TCPAddr).Port, received: make(chan url.Values, 1)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, "Unexpected sign-in response.")
			return
		}
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", policy)
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, page(q))
		select {
		case l.received <- q:
		default:
		}
	})
	l.server = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = l.server.Serve(ln) }()
	return l, nil
}

// Wait returns the query of the callback and stops listening; ok is false after timeout.
func (l *Loopback) Wait(ctx context.Context, timeout time.Duration) (q url.Values, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	select {
	case q = <-l.received:
		ok = true
	case <-ctx.Done():
	}
	stop, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = l.server.Shutdown(stop)
	return q, ok
}

// OpenBrowser reports whether the user's browser was started.
func OpenBrowser(link string) bool {
	name, args := "xdg-open", []string{link}
	switch {
	case runtime.GOOS == "darwin":
		name = "open"
	case runtime.GOOS == "windows":
		name, args = "rundll32", []string{"url.dll,FileProtocolHandler", link}
	case os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "":
		return false
	}
	return exec.Command(name, args...).Run() == nil
}
