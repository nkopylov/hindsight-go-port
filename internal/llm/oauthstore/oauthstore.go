// Package oauthstore is what the providers that sign in with OAuth share: the lock and the atomic write of a
// credential file that another program may refresh too, and the token request.
package oauthstore

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
)

const pollInterval = 50 * time.Millisecond

var (
	locksMu sync.Mutex
	locks   = map[string]chan struct{}{}
)

func processLock(store string) chan struct{} {
	key := store
	if abs, err := filepath.Abs(store); err == nil {
		key = abs
	}
	if real, err := filepath.EvalSymlinks(key); err == nil {
		key = real
	}
	locksMu.Lock()
	defer locksMu.Unlock()
	if locks[key] == nil {
		locks[key] = make(chan struct{}, 1)
	}
	return locks[key]
}

// lockPath is store with its suffix replaced by ".lock".
func lockPath(store string) string {
	dir, name := filepath.Split(store)
	if i := strings.LastIndexByte(name, '.'); i > 0 && i < len(name)-1 {
		name = name[:i]
	}
	return dir + name + ".lock"
}

// openLock is the lock file beside store, nil when the store's directory cannot be written: then
// nothing can hold a lock there and only this process's lock is left.
func openLock(store, label string) (*os.File, error) {
	path := lockPath(store)
	dir := filepath.Dir(path)
	err := os.MkdirAll(dir, 0o777)
	var f *os.File
	if err == nil {
		f, err = os.OpenFile(path, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o666)
	}
	if err == nil {
		return f, nil
	}
	// A lock file of another user in a writable directory gives EACCES too: there a peer may hold it.
	unwritable := slices.ContainsFunc([]error{syscall.EROFS, syscall.EACCES, syscall.EPERM}, func(e error) bool { return errors.Is(err, e) })
	if !unwritable || unix.Access(dir, unix.W_OK) == nil {
		return nil, err
	}
	slog.Debug(fmt.Sprintf("%s store is not writable (%v); refresh proceeds without a cross-process lock.", label, err))
	return nil, nil
}

// Lock holds the refresh lock of the credential file store, in this process and through flock on
// the file beside it, which the other program takes too. timeout bounds the wait for the file.
func Lock(ctx context.Context, store string, timeout time.Duration, label string) (release func(), err error) {
	mine := processLock(store)
	select {
	case mine <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	unlock := func() { <-mine }
	f, err := openLock(store, label)
	if err != nil {
		unlock()
		return nil, err
	}
	if f == nil {
		return unlock, nil
	}
	start := clock.MonoNow()
	for unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		if clock.Since(start) >= max(time.Second, timeout) {
			err = &remote.TransportError{Class: "TimeoutError", Msg: "Timed out waiting for the " + label + " lock"}
		} else {
			select {
			case <-time.After(pollInterval):
				continue
			case <-ctx.Done():
				err = ctx.Err()
			}
		}
		_ = f.Close()
		unlock()
		return nil, err
	}
	return func() {
		_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
		_ = f.Close()
		unlock()
	}, nil
}

// Write replaces path with data in one step, readable by its owner only. pattern names the
// temporary file beside it.
func Write(path, pattern string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), pattern)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// WriteJSON is Write of v as json.dump(indent=2), with the directory made when it is missing.
func WriteJSON(path, pattern string, v any) error {
	text, err := pyjson.Dumps(v, pyjson.Options{Indent: pyjson.Spaces(2), EnsureASCII: true})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	return Write(path, pattern, []byte(text))
}

// Read is the JSON object in path, nil when it is not readable as one.
func Read(path string) *pyjson.OrderedMap {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return Object(string(data))
}

// Object is text as a JSON object, nil when it is none.
func Object(text string) *pyjson.OrderedMap {
	v, err := pyjson.LoadsString(text)
	if err != nil {
		return nil
	}
	m, _ := v.(*pyjson.OrderedMap)
	return m
}

// Get is m[key], nil without one; m may be anything.
func Get(m any, key string) any {
	om, _ := m.(*pyjson.OrderedMap)
	if om == nil {
		return nil
	}
	v, _ := om.Get(key)
	return v
}

// Str is m[key] when it is a string, else "".
func Str(m any, key string) string {
	s, _ := Get(m, key).(string)
	return s
}

// ErrorCode is the OAuth error code of a refused token request, "" without one.
func ErrorCode(body string) string {
	m := Object(body)
	if code := Str(Get(m, "error"), "code"); code != "" {
		return code
	}
	if code := Str(m, "error_code"); code != "" {
		return code
	}
	return Str(m, "error")
}

// Expiry is the exp claim of a JWT, in seconds; ok is false when it cannot be told.
func Expiry(token string) (exp int64, ok bool) {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return 0, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return 0, false
	}
	switch v := Get(Object(string(payload)), "exp").(type) {
	case int64:
		return v, true
	case float64:
		return int64(v), true
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n, err == nil
	}
	return 0, false
}

// Stale reports whether token expires within skew of now. A token whose expiry is unknown is not
// stale: the server's 401 tells.
func Stale(token string, now time.Time, skew time.Duration) bool {
	exp, ok := Expiry(token)
	return ok && exp <= now.Unix()+int64(skew/time.Second)
}

// Fresh reports whether token is known to outlive skew.
func Fresh(token string, now time.Time, skew time.Duration) bool {
	exp, ok := Expiry(token)
	return ok && exp > now.Unix()+int64(skew/time.Second)
}

// Detached runs refresh to its end even when ctx is cancelled: a refresh token works once, so an
// answer that nobody stores would end the login.
func Detached(ctx context.Context, refresh func(context.Context) error) error {
	done := make(chan error, 1)
	go func() { done <- refresh(context.WithoutCancel(ctx)) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Client is an HTTP client for token requests with timeout per phase.
func Client(timeout time.Duration) *http.Client {
	return &http.Client{Transport: remote.Transport(timeout)}
}

// Transport is a transport with timeout per phase and, when positive, a shorter connect timeout.
func Transport(timeout, connect float64) *http.Transport {
	tr := remote.Transport(seconds(timeout))
	if connect > 0 {
		c := seconds(min(connect, timeout))
		tr.DialContext = (&net.Dialer{Timeout: c, KeepAlive: 30 * time.Second}).DialContext
		tr.TLSHandshakeTimeout = c
	}
	return tr
}

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

// Response is an answer of any status.
type Response struct {
	Status int
	Header http.Header
	Body   string
}

// Do sends a request with body, or without one for a nil body, and returns the answer of whatever
// status. Its error is a *remote.TransportError or ctx's.
func Do(ctx context.Context, hc *http.Client, method, target string, header map[string]string, body []byte, timeout time.Duration) (*Response, error) {
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, &remote.TransportError{Class: "InvalidURL", Msg: err.Error(), Err: err}
	}
	req.Header.Set("User-Agent", remote.UserAgent)
	req.Header.Set("Accept", "*/*")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, remote.TransportErrorFor(req.URL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := remote.ReadBody(resp.Body, timeout, cancel)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	return &Response{Status: resp.StatusCode, Header: resp.Header, Body: string(data)}, nil
}

// PostForm is Do with the pairs of form in their order.
func PostForm(ctx context.Context, hc *http.Client, target string, header map[string]string, form [][2]string, timeout time.Duration) (*Response, error) {
	parts := make([]string, len(form))
	for i, kv := range form {
		parts[i] = url.QueryEscape(kv[0]) + "=" + url.QueryEscape(kv[1])
	}
	h := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	for k, v := range header {
		h[k] = v
	}
	return Do(ctx, hc, http.MethodPost, target, h, []byte(strings.Join(parts, "&")), timeout)
}
