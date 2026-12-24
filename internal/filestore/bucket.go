package filestore

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

// The limits of obstore, the library Hindsight stores files with. The part sizes are visible in an object's ETag.
const (
	putPart        = 5 << 20
	streamPart     = 10 << 20
	listPage       = 1000
	firstRetry     = 100 * time.Millisecond
	maxRetries     = 10
	retryFor       = 3 * time.Minute
	idleFor        = 30 * time.Second
	connectFor     = 5 * time.Second
	cleanupFor     = 30 * time.Second
	downloadURLFor = time.Hour
)

// Bucket keeps files as objects of one bucket in S3, Google Cloud Storage or Azure, as Hindsight's ObstoreFileStorage
// does: the storage key is the name of the object, and there is no metadata.
type Bucket struct {
	service
	Storage  string // its name for people
	kind     string // its name in obstore's errors
	name     string
	endpoint string // URL of the bucket
	client   *http.Client
	backoff  time.Duration // the first wait before a retry

	create http.Header // of requests that create an object
	read   http.Header // of requests on an object and its parts
	xmlns  string      // of a finished upload in parts
}

// service is what the kinds of storage do differently.
type service interface {
	sign(ctx context.Context, r *http.Request, body []byte) error
	// multipart stores what next yields.
	multipart(ctx context.Context, key string, next nextPart) error
	list(ctx context.Context, prefix, after string) (paths []string, next string, err error)
	deleteAll(ctx context.Context, paths []string) error
	// DownloadURL is a signed address of the file that works for an hour, without a key of this server.
	DownloadURL(ctx context.Context, key string) (string, error)
}

// BucketError is a request the bucket refused or that did not reach it.
type BucketError struct {
	Status int // 0 without an answer
	msg    string
	err    error
}

func (e *BucketError) Error() string { return e.msg }
func (e *BucketError) Unwrap() error { return e.err }

// pathError is a key that cannot name an object.
type pathError struct{ msg string }

func (e *pathError) Error() string   { return "Could not parse path: " + e.msg }
func (e *pathError) PyClass() string { return "ValueError" }

// objectPath is the object key of a storage key: without a slash at either end.
func objectPath(key string) (string, error) {
	path := strings.TrimSuffix(strings.TrimPrefix(key, "/"), "/")
	for segment := range strings.SplitSeq(path, "/") {
		illegal := ""
		if segment == "." || segment == ".." {
			illegal = segment
		} else if i := strings.IndexFunc(segment, func(r rune) bool { return r < ' ' || r == 0x7f }); i >= 0 {
			illegal = segment[i : i+1]
		}
		switch {
		case segment == "":
			return "", &pathError{fmt.Sprintf(`Path "%s" contained empty path segment`, key)}
		case illegal != "":
			return "", &pathError{fmt.Sprintf(`Error parsing Path "%s": Encountered illegal character sequence "%s" whilst parsing path segment "%s"`,
				key, illegal, segment)}
		}
	}
	return path, nil
}

// escapePath percent-encodes everything but the characters SigV4 leaves alone and the slash.
func escapePath(path string) string {
	var b strings.Builder
	for i := range len(path) {
		c := path[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~/", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

type request struct {
	method, path string // no path: the bucket itself
	query        url.Values
	header       http.Header
	body         []byte
	base         string // instead of the bucket's URL
	unsigned     bool
	stream       bool // the body of the answer is read by the caller
	bodyFails    bool // status 200 can carry an error
}

func (b *Bucket) url(path string, query url.Values) string { return address(b.endpoint, path, query) }

func address(u, path string, query url.Values) string {
	if path != "" {
		u += "/" + escapePath(path)
	}
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	return u
}

// idleBody ends a response whose next bytes do not come.
type idleBody struct {
	io.ReadCloser
	watchdog *time.Timer
	cancel   context.CancelCauseFunc
}

func (b *idleBody) Read(p []byte) (int, error) {
	b.watchdog.Reset(idleFor)
	defer b.watchdog.Stop()
	return b.ReadCloser.Read(p)
}

func (b *idleBody) Close() error {
	defer b.cancel(nil)
	return b.ReadCloser.Close()
}

var errIdle = errors.New("operation timed out")

type signError struct{ error }

// try sends the request once. The body is nil when it is left to the caller.
func (b *Bucket) try(ctx context.Context, q *request) (*http.Response, []byte, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	r, err := http.NewRequestWithContext(ctx, q.method, address(cmp.Or(q.base, b.endpoint), q.path, q.query), bytes.NewReader(q.body))
	if err != nil {
		cancel(nil)
		return nil, nil, err
	}
	for k, v := range q.header {
		r.Header[k] = v
	}
	if !q.unsigned {
		if err := b.sign(ctx, r, q.body); err != nil {
			cancel(nil)
			return nil, nil, signError{err}
		}
	}
	// An upload may take 4 s per MB longer.
	watchdog := time.AfterFunc(idleFor+time.Duration(len(q.body))*4*time.Microsecond, func() { cancel(errIdle) })
	resp, err := b.client.Do(r)
	if err != nil {
		watchdog.Stop()
		cancel(nil)
		return nil, nil, err
	}
	watchdog.Stop()
	resp.Body = &idleBody{resp.Body, watchdog, cancel}
	if q.stream && resp.StatusCode/100 == 2 {
		return resp, nil, nil
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	return resp, body, err
}

// wait sleeps before the next retry and returns the wait after it: exponential with jitter.
func (b *Bucket) wait(ctx context.Context, d time.Duration) (time.Duration, error) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-t.C:
	}
	return min(b.backoff+rand.N(2*d-b.backoff+1), 15*time.Second), nil
}

// send retries what may pass by itself: a failed connection, 408, 429 and 5xx.
func (b *Bucket) send(ctx context.Context, q *request) (*http.Response, []byte, error) {
	start, pause := clock.MonoNow(), b.backoff
	for retries := 0; ; retries++ {
		resp, body, err := b.try(ctx, q)
		status, again := 0, false
		var why string
		var unsigned signError
		switch {
		case ctx.Err() != nil:
			if resp != nil {
				_ = resp.Body.Close()
			}
			return nil, nil, ctx.Err()
		case errors.As(err, &unsigned):
			return nil, nil, b.generic("", unsigned.error)
		case err != nil:
			var ue *url.Error
			if errors.As(err, &ue) { // names the URL once more
				err = ue.Err
			}
			again, why = true, "HTTP error: error sending request: "+err.Error()
		default:
			status = resp.StatusCode
			failed := q.bodyFails && (bytes.Contains(body, []byte("InternalError")) || bytes.Contains(body, []byte("SlowDown")))
			switch {
			case status/100 == 2 && !failed:
				return resp, body, nil
			case status/100 == 2:
				again, why = true, "Server returned error response: "+string(body)
			case status/100 == 3 && resp.Header.Get("Location") == "":
				why = "Received redirect without LOCATION, this normally indicates an incorrectly configured region"
			default:
				again = status >= 500 || status == http.StatusTooManyRequests || status == http.StatusRequestTimeout
				why = fmt.Sprintf("Server returned non-2xx status code: %d %s: %s", status, http.StatusText(status), body)
			}
		}
		took := clock.Since(start)
		if !again || retries == maxRetries || took > retryFor {
			after := ""
			if retries > 0 {
				after = fmt.Sprintf(", after %d retries, max_retries: %d, retry_timeout: %s ", retries, maxRetries, seconds(retryFor))
			}
			return nil, nil, &BucketError{Status: status, err: err,
				msg: fmt.Sprintf("Error performing %s %s in %s%s - %s", q.method, address(cmp.Or(q.base, b.endpoint), q.path, q.query), seconds(took), after, why)}
		}
		if pause, err = b.wait(ctx, pause); err != nil {
			return nil, nil, err
		}
	}
}

// seconds prints a duration as Rust does, without minutes.
func seconds(d time.Duration) string {
	if d < time.Second {
		return d.String()
	}
	return strconv.FormatFloat(d.Seconds(), 'f', -1, 64) + "s"
}

func newClient(insecureTLS bool) *http.Client {
	return &http.Client{Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: connectFor, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout: connectFor,
		TLSClientConfig:     &tls.Config{InsecureSkipVerify: insecureTLS}, //nolint:gosec // the operator's own setting
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  true, // a stored Content-Encoding is the file's own
	}}
}

// named puts the text of the status before a failed request on an object.
func (b *Bucket) named(path string, err error) error {
	var e *BucketError
	if !errors.As(err, &e) || strings.HasPrefix(e.msg, "Generic ") {
		return err
	}
	text := ""
	switch e.Status {
	case http.StatusNotFound:
		text = "Object at location %s not found: %s"
	case http.StatusConflict:
		text = "Object at location %s already exists: %s"
	case http.StatusPreconditionFailed:
		text = "Request precondition failure for path %s: %s"
	case http.StatusForbidden:
		text = "The operation lacked the necessary privileges to complete for path %s: %s"
	case http.StatusUnauthorized:
		text = "The operation lacked valid authentication credentials for path %s: %s"
	default:
		return b.generic("", err)
	}
	return &BucketError{Status: e.Status, err: e.err, msg: fmt.Sprintf(text, path, e.msg)}
}

// generic says what failed before an error that has no such text yet.
func (b *Bucket) generic(what string, err error) error {
	var e *BucketError
	if errors.As(err, &e) && strings.HasPrefix(e.msg, "Generic ") {
		return err
	}
	if what != "" {
		what += ": "
	}
	status := 0
	if e != nil {
		status = e.Status
	}
	return &BucketError{Status: status, err: err, msg: "Generic " + b.kind + " error: " + what + err.Error()}
}

// object sends a request on the object of key.
func (b *Bucket) object(ctx context.Context, key string, q *request) (*http.Response, []byte, error) {
	path, err := objectPath(key)
	if err != nil {
		return nil, nil, err
	}
	q.path = path
	resp, body, err := b.send(ctx, q)
	return resp, body, b.named(path, err)
}

// ignoreMissing makes the removal of a file that is not there no error.
func ignoreMissing(err error) error {
	var e *BucketError
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return nil
	}
	return err
}

func missing(key string, err error) error {
	var e *BucketError
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return &NotFoundError{Key: key}
	}
	return err
}

func (b *Bucket) parseXML(what string, body []byte, v any) error {
	if err := xml.Unmarshal(body, v); err != nil {
		return b.generic("Got invalid "+what+" response", err)
	}
	return nil
}

// Put stores data under key, replacing what was there.
func (b *Bucket) Put(ctx context.Context, key string, data []byte) error {
	if len(data) > putPart {
		return b.multipart(ctx, key, func() ([]byte, error) {
			part := data[:min(len(data), putPart)]
			data = data[len(part):]
			return part, nil
		})
	}
	return b.putObject(ctx, key, data)
}

func (b *Bucket) putObject(ctx context.Context, key string, data []byte) error {
	_, _, err := b.object(ctx, key, &request{method: http.MethodPut, header: b.create, body: data})
	return err
}

// PutStream stores what r yields, holding one part in memory.
func (b *Bucket) PutStream(ctx context.Context, key string, r io.Reader) error {
	err := b.putStream(ctx, key, r)
	if err != nil {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupFor)
		defer cancel()
		if cerr := b.Delete(clean, key); cerr != nil {
			slog.WarnContext(ctx, "Failed to delete partially uploaded object "+key+" from storage", "error", cerr)
		}
	}
	return err
}

func (b *Bucket) putStream(ctx context.Context, key string, r io.Reader) error {
	part, err := fill(nil, r, streamPart)
	switch {
	case errors.Is(err, io.EOF):
		return b.putObject(ctx, key, part)
	case err != nil:
		return err
	}
	first := true
	return b.multipart(ctx, key, func() ([]byte, error) {
		if first {
			first = false
			return part, nil
		}
		var err error
		if part, err = fill(part[:0], r, streamPart); errors.Is(err, io.EOF) {
			err = nil
		}
		return part, err
	})
}

// nextPart is the next part of an upload, empty at the end. A part is valid until the next call.
type nextPart func() ([]byte, error)

func parts(next nextPart, put func(n int, data []byte) error) error {
	for n := 1; ; n++ {
		data, err := next()
		if err != nil || len(data) == 0 {
			return err
		}
		if err := put(n, data); err != nil {
			return err
		}
	}
}

type completedPart struct {
	ETag       string
	PartNumber int
}

// multipartXML is an upload in parts to S3 and Google Cloud Storage.
func (b *Bucket) multipartXML(ctx context.Context, key string, next nextPart) (err error) {
	_, body, err := b.object(ctx, key, &request{method: http.MethodPost, query: url.Values{"uploads": {""}}, header: b.create})
	if err != nil {
		return err
	}
	var upload struct {
		XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
		UploadID string   `xml:"UploadId"`
	}
	if err := b.parseXML("multipart", body, &upload); err != nil {
		return err
	}
	id := url.Values{"uploadId": {upload.UploadID}}
	defer func() {
		if err == nil {
			return
		}
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupFor)
		defer cancel()
		if _, _, aerr := b.object(clean, key, &request{method: http.MethodDelete, query: id}); aerr != nil {
			slog.WarnContext(ctx, "Failed to abort the upload of "+key, "error", aerr)
		}
	}()
	list := struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		NS      string   `xml:"xmlns,attr,omitempty"`
		Part    []completedPart
	}{NS: b.xmlns}
	if err := parts(next, func(n int, data []byte) error {
		resp, _, err := b.object(ctx, key, &request{method: http.MethodPut, header: b.read, body: data,
			query: url.Values{"partNumber": {strconv.Itoa(n)}, "uploadId": id["uploadId"]}})
		if err == nil {
			list.Part = append(list.Part, completedPart{resp.Header.Get("Etag"), n})
		}
		return err
	}); err != nil {
		return err
	}
	done, err := xml.Marshal(list)
	if err != nil {
		return err
	}
	if _, body, err = b.object(ctx, key, &request{method: http.MethodPost, query: id, body: done, bodyFails: true}); err != nil {
		return err
	}
	return b.parseXML("multipart", body, &struct {
		XMLName xml.Name `xml:"CompleteMultipartUploadResult"`
	}{})
}

// Get is the whole file.
func (b *Bucket) Get(ctx context.Context, key string) ([]byte, error) {
	var data bytes.Buffer
	if err := b.CopyTo(ctx, key, &data); err != nil {
		return nil, err
	}
	return data.Bytes(), nil
}

// GetMany is every key's file.
func (b *Bucket) GetMany(ctx context.Context, keys []string) (map[string][]byte, error) {
	found := map[string][]byte{}
	var mu sync.Mutex
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(16)
	asked := map[string]bool{}
	for _, key := range keys {
		if asked[key] {
			continue
		}
		asked[key] = true
		g.Go(func() error {
			data, err := b.Get(ctx, key)
			mu.Lock()
			defer mu.Unlock()
			found[key] = data
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return found, nil
}

// writeError tells a failed write to the caller's writer from a failed read of the object.
type writeError struct{ error }

type taggedWriter struct {
	w io.Writer
	n int64
}

func (t *taggedWriter) Write(p []byte) (int, error) {
	n, err := t.w.Write(p)
	t.n += int64(n)
	if err != nil {
		err = writeError{err}
	}
	return n, err
}

// CopyTo writes the file to w as it arrives. A read that breaks off goes on where it stopped, as long as the object is
// the same. A missing key is a *NotFoundError before the first write.
func (b *Bucket) CopyTo(ctx context.Context, key string, w io.Writer) error {
	out := &taggedWriter{w: w}
	etag, size, pause := "", int64(0), b.backoff
	for failures := 0; ; {
		h, from := b.read.Clone(), out.n
		if etag != "" {
			if h == nil {
				h = http.Header{}
			}
			h.Set("Range", fmt.Sprintf("bytes=%d-%d", from, size-1))
		}
		resp, _, err := b.object(ctx, key, &request{method: http.MethodGet, header: h, stream: true})
		if err != nil {
			return missing(key, err)
		}
		if etag == "" {
			etag, size = resp.Header.Get("Etag"), resp.ContentLength
			if b, ok := w.(*bytes.Buffer); ok && size > 0 && out.n == 0 {
				b.Grow(int(size))
			}
		} else if resp.StatusCode != http.StatusPartialContent || resp.Header.Get("Etag") != etag ||
			!strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", from)) {
			_ = resp.Body.Close()
			return b.generic("", errors.New("the object "+key+" changed or cannot be read from the middle after its download broke off"))
		}
		_, err = io.Copy(out, resp.Body)
		_ = resp.Body.Close()
		var we writeError
		switch {
		case err == nil:
			return nil
		case errors.As(err, &we):
			return we.error
		case ctx.Err() != nil:
			return ctx.Err()
		case size >= 0 && out.n == size:
			return nil
		}
		if out.n > from {
			failures, pause = 0, b.backoff
		}
		if failures++; etag == "" || size < 0 || failures > maxRetries {
			return b.generic("HTTP error: request or response body error", err)
		}
		if pause, err = b.wait(ctx, pause); err != nil {
			return err
		}
	}
}

// Size is the file's length in bytes.
func (b *Bucket) Size(ctx context.Context, key string) (int64, error) {
	resp, _, err := b.object(ctx, key, &request{method: http.MethodHead, header: b.read})
	if err != nil {
		return 0, missing(key, err)
	}
	return resp.ContentLength, nil
}

// Delete removes the file; a missing one is no error.
func (b *Bucket) Delete(ctx context.Context, key string) error {
	path, err := objectPath(key)
	if err != nil {
		return err
	}
	return b.deleteAll(ctx, []string{path})
}

// DeletePrefix removes every file below prefix and counts them.
func (b *Bucket) DeletePrefix(ctx context.Context, prefix string) (int64, error) {
	path, err := objectPath(prefix)
	if err != nil {
		return 0, err
	}
	var n int64
	for next := ""; ; {
		var paths []string
		if paths, next, err = b.list(ctx, path+"/", next); err != nil {
			return n, err
		}
		for batch := range slices.Chunk(paths, listPage) {
			if err := b.deleteAll(ctx, batch); err != nil {
				return n, err
			}
			n += int64(len(batch))
		}
		if next == "" {
			return n, nil
		}
	}
}

// listXML is a page of the objects in S3 and Google Cloud Storage.
func (b *Bucket) listXML(ctx context.Context, prefix, after string) (paths []string, next string, err error) {
	query := url.Values{"list-type": {"2"}, "prefix": {prefix}}
	if after != "" {
		query.Set("continuation-token", after)
	}
	_, body, err := b.send(ctx, &request{method: http.MethodGet, query: query})
	if err != nil {
		return nil, "", b.generic("Error performing list request", err)
	}
	var page struct {
		XMLName               xml.Name `xml:"ListBucketResult"`
		Contents              []struct{ Key string }
		NextContinuationToken string
	}
	if err := b.parseXML("list", body, &page); err != nil {
		return nil, "", err
	}
	for _, o := range page.Contents {
		paths = append(paths, o.Key)
	}
	return paths, page.NextContinuationToken, nil
}

// Copy stores the file of one key under another too.
func (b *Bucket) Copy(ctx context.Context, from, to string) error {
	pr, pw := io.Pipe()
	go func() { _ = pw.CloseWithError(b.CopyTo(ctx, from, pw)) }()
	err := b.PutStream(ctx, to, pr)
	_ = pr.CloseWithError(err)
	return err
}
