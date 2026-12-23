package filestore

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"golang.org/x/sync/errgroup"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

// The limits of obstore, the library Hindsight stores files with. The part sizes are visible in an object's ETag.
const (
	putPart        = 5 << 20
	streamPart     = 10 << 20
	listPage       = 1000
	s3Retries      = 10
	s3RetryFor     = 3 * time.Minute
	s3Idle         = 30 * time.Second
	s3Connect      = 5 * time.Second
	s3Cleanup      = 30 * time.Second
	downloadURLFor = time.Hour
	emptySHA256    = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	unsignedBody   = "UNSIGNED-PAYLOAD"
	s3Namespace    = "http://s3.amazonaws.com/doc/2006-03-01/"
)

// S3 keeps files as objects of one bucket, as Hindsight's S3FileStorage does: the storage key is the object key, and
// there is no metadata. It is not the client of the AWS SDK, which adds 4 MB to the binary.
type S3 struct {
	bucket   string
	endpoint string // URL of the bucket
	region   string
	creds    aws.CredentialsProvider // nil: requests are not signed
	signer   *v4.Signer
	client   *http.Client
	backoff  time.Duration // the first wait before a retry

	unsignedPayload, requestPayer, singleDelete bool

	encryption  http.Header // of requests that create an object
	customerKey bool        // encryption holds the key, which reads and parts need too
}

// S3Error is a request the bucket refused or that did not reach it.
type S3Error struct {
	Status int // 0 without an answer
	msg    string
	err    error
}

func (e *S3Error) Error() string { return e.msg }
func (e *S3Error) Unwrap() error { return e.err }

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

type s3Request struct {
	method, path string // no path: the bucket itself
	query        url.Values
	header       http.Header
	body         []byte
	stream       bool // the body of the answer is read by the caller
	bodyFails    bool // status 200 can carry an error
}

func (s *S3) url(path string, query url.Values) string {
	u := s.endpoint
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
	b.watchdog.Reset(s3Idle)
	defer b.watchdog.Stop()
	return b.ReadCloser.Read(p)
}

func (b *idleBody) Close() error {
	defer b.cancel(nil)
	return b.ReadCloser.Close()
}

var errIdle = errors.New("operation timed out")

type credentialsError struct{ error }

// try sends the request once. The body is nil when it is left to the caller.
func (s *S3) try(ctx context.Context, q *s3Request) (*http.Response, []byte, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	r, err := http.NewRequestWithContext(ctx, q.method, s.url(q.path, q.query), bytes.NewReader(q.body))
	if err != nil {
		cancel(nil)
		return nil, nil, err
	}
	for k, v := range q.header {
		r.Header[k] = v
	}
	hash := emptySHA256
	if s.unsignedPayload {
		hash = unsignedBody
	} else if len(q.body) > 0 {
		sum := sha256.Sum256(q.body)
		hash = hex.EncodeToString(sum[:])
	}
	r.Header.Set("X-Amz-Content-Sha256", hash)
	if s.requestPayer {
		r.Header.Set("X-Amz-Request-Payer", "requester")
	}
	if s.creds != nil {
		creds, err := s.creds.Retrieve(ctx)
		if err == nil {
			err = s.signer.SignHTTP(ctx, creds, r, hash, "s3", s.region, clock.Real{}.Now())
		}
		if err != nil {
			cancel(nil)
			return nil, nil, credentialsError{err}
		}
	}
	// An upload may take 4 s per MB longer.
	watchdog := time.AfterFunc(s3Idle+time.Duration(len(q.body))*4*time.Microsecond, func() { cancel(errIdle) })
	resp, err := s.client.Do(r)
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
func (s *S3) wait(ctx context.Context, d time.Duration) (time.Duration, error) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-t.C:
	}
	return min(s.backoff+rand.N(2*d-s.backoff+1), 15*time.Second), nil
}

// send retries what may pass by itself: a failed connection, 408, 429 and 5xx.
func (s *S3) send(ctx context.Context, q *s3Request) (*http.Response, []byte, error) {
	start, pause := clock.MonoNow(), s.backoff
	for retries := 0; ; retries++ {
		resp, body, err := s.try(ctx, q)
		status, again := 0, false
		var why string
		var noCreds credentialsError
		switch {
		case ctx.Err() != nil:
			if resp != nil {
				_ = resp.Body.Close()
			}
			return nil, nil, ctx.Err()
		case errors.As(err, &noCreds):
			return nil, nil, &S3Error{msg: "Generic S3 error: " + err.Error(), err: err}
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
		if !again || retries == s3Retries || took > s3RetryFor {
			after := ""
			if retries > 0 {
				after = fmt.Sprintf(", after %d retries, max_retries: %d, retry_timeout: %s ", retries, s3Retries, seconds(s3RetryFor))
			}
			return nil, nil, &S3Error{Status: status, err: err,
				msg: fmt.Sprintf("Error performing %s %s in %s%s - %s", q.method, s.url(q.path, q.query), seconds(took), after, why)}
		}
		if pause, err = s.wait(ctx, pause); err != nil {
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

// named puts the text of the status before a failed request on an object.
func named(path string, err error) error {
	var e *S3Error
	if !errors.As(err, &e) || strings.HasPrefix(e.msg, "Generic ") {
		return err
	}
	text := "Generic S3 error: %[2]s"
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
	}
	return &S3Error{Status: e.Status, err: e.err, msg: fmt.Sprintf(text, path, e.msg)}
}

func genericS3(what string, err error) error {
	var e *S3Error
	if errors.As(err, &e) && !strings.HasPrefix(e.msg, "Generic ") {
		return &S3Error{Status: e.Status, err: e.err, msg: "Generic S3 error: " + what + ": " + e.msg}
	}
	return err
}

// object sends a request on the object of key.
func (s *S3) object(ctx context.Context, key string, q *s3Request) (*http.Response, []byte, error) {
	path, err := objectPath(key)
	if err != nil {
		return nil, nil, err
	}
	q.path = path
	resp, body, err := s.send(ctx, q)
	return resp, body, named(path, err)
}

func missing(key string, err error) error {
	var e *S3Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return &NotFoundError{Key: key}
	}
	return err
}

func parseXML(what string, body []byte, v any) error {
	if err := xml.Unmarshal(body, v); err != nil {
		return &S3Error{msg: "Generic S3 error: Got invalid " + what + " response: " + err.Error(), err: err}
	}
	return nil
}

// Put stores data under key, replacing what was there.
func (s *S3) Put(ctx context.Context, key string, data []byte) error {
	if len(data) > putPart {
		return s.multipart(ctx, key, new(bytes.Buffer), bytes.NewReader(data), putPart)
	}
	return s.putObject(ctx, key, data)
}

func (s *S3) putObject(ctx context.Context, key string, data []byte) error {
	_, _, err := s.object(ctx, key, &s3Request{method: http.MethodPut, header: s.encryption, body: data})
	return err
}

// PutStream stores what r yields, holding one part in memory.
func (s *S3) PutStream(ctx context.Context, key string, r io.Reader) error {
	err := s.putStream(ctx, key, r)
	if err != nil {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), s3Cleanup)
		defer cancel()
		if cerr := s.Delete(clean, key); cerr != nil {
			slog.WarnContext(ctx, "Failed to delete partially uploaded object "+key+" from storage", "error", cerr)
		}
	}
	return err
}

func (s *S3) putStream(ctx context.Context, key string, r io.Reader) error {
	var part bytes.Buffer
	switch _, err := io.CopyN(&part, r, streamPart); {
	case errors.Is(err, io.EOF):
		return s.putObject(ctx, key, part.Bytes())
	case err != nil:
		return err
	}
	return s.multipart(ctx, key, &part, r, streamPart)
}

type completedPart struct {
	ETag       string
	PartNumber int
}

// multipart stores part, which may be filled already, and what follows in r in parts of size bytes.
func (s *S3) multipart(ctx context.Context, key string, part *bytes.Buffer, r io.Reader, size int64) (err error) {
	_, body, err := s.object(ctx, key, &s3Request{method: http.MethodPost, query: url.Values{"uploads": {""}}, header: s.encryption})
	if err != nil {
		return err
	}
	var upload struct {
		XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
		UploadID string   `xml:"UploadId"`
	}
	if err := parseXML("multipart", body, &upload); err != nil {
		return err
	}
	id := url.Values{"uploadId": {upload.UploadID}}
	defer func() {
		if err == nil {
			return
		}
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), s3Cleanup)
		defer cancel()
		if _, _, aerr := s.object(clean, key, &s3Request{method: http.MethodDelete, query: id}); aerr != nil {
			slog.WarnContext(ctx, "Failed to abort the upload of "+key, "error", aerr)
		}
	}()
	list := struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		NS      string   `xml:"xmlns,attr"`
		Part    []completedPart
	}{NS: s3Namespace}
	for n := 1; ; n++ {
		if _, err := io.CopyN(part, r, size-int64(part.Len())); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if part.Len() == 0 {
			break
		}
		resp, _, err := s.object(ctx, key, &s3Request{method: http.MethodPut, header: s.keyHeader(), body: part.Bytes(),
			query: url.Values{"partNumber": {strconv.Itoa(n)}, "uploadId": id["uploadId"]}})
		if err != nil {
			return err
		}
		list.Part = append(list.Part, completedPart{resp.Header.Get("Etag"), n})
		part.Reset()
	}
	done, err := xml.Marshal(list)
	if err != nil {
		return err
	}
	if _, body, err = s.object(ctx, key, &s3Request{method: http.MethodPost, query: id, body: done, bodyFails: true}); err != nil {
		return err
	}
	return parseXML("multipart", body, &struct {
		XMLName xml.Name `xml:"CompleteMultipartUploadResult"`
	}{})
}

func (s *S3) keyHeader() http.Header {
	if s.customerKey {
		return s.encryption.Clone()
	}
	return http.Header{}
}

// Get is the whole file.
func (s *S3) Get(ctx context.Context, key string) ([]byte, error) {
	var b bytes.Buffer
	if err := s.CopyTo(ctx, key, &b); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// GetMany is every key's file.
func (s *S3) GetMany(ctx context.Context, keys []string) (map[string][]byte, error) {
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
			data, err := s.Get(ctx, key)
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
func (s *S3) CopyTo(ctx context.Context, key string, w io.Writer) error {
	out := &taggedWriter{w: w}
	etag, size, pause := "", int64(0), s.backoff
	for failures := 0; ; {
		h, from := s.keyHeader(), out.n
		if etag != "" {
			h.Set("Range", fmt.Sprintf("bytes=%d-%d", from, size-1))
		}
		resp, _, err := s.object(ctx, key, &s3Request{method: http.MethodGet, header: h, stream: true})
		if err != nil {
			return missing(key, err)
		}
		if etag == "" {
			etag, size = resp.Header.Get("Etag"), resp.ContentLength
		} else if resp.StatusCode != http.StatusPartialContent || resp.Header.Get("Etag") != etag ||
			!strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", from)) {
			_ = resp.Body.Close()
			return &S3Error{msg: "Generic S3 error: the object " + key + " changed or cannot be read from the middle after its download broke off"}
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
			failures, pause = 0, s.backoff
		}
		if failures++; etag == "" || size < 0 || failures > s3Retries {
			return &S3Error{msg: "Generic S3 error: HTTP error: request or response body error: " + err.Error(), err: err}
		}
		if pause, err = s.wait(ctx, pause); err != nil {
			return err
		}
	}
}

// Size is the file's length in bytes.
func (s *S3) Size(ctx context.Context, key string) (int64, error) {
	resp, _, err := s.object(ctx, key, &s3Request{method: http.MethodHead, header: s.keyHeader()})
	if err != nil {
		return 0, missing(key, err)
	}
	return resp.ContentLength, nil
}

// Delete removes the file; a missing one is no error.
func (s *S3) Delete(ctx context.Context, key string) error {
	path, err := objectPath(key)
	if err != nil {
		return err
	}
	return s.deleteAll(ctx, []string{path})
}

func (s *S3) deleteAll(ctx context.Context, paths []string) error {
	if s.singleDelete {
		for _, p := range paths {
			if _, _, err := s.object(ctx, p, &s3Request{method: http.MethodDelete}); err != nil {
				return err
			}
		}
		return nil
	}
	type object struct{ Key string }
	list := struct {
		XMLName xml.Name `xml:"Delete"`
		NS      string   `xml:"xmlns,attr"`
		Object  []object
	}{NS: s3Namespace}
	for _, p := range paths {
		list.Object = append(list.Object, object{p})
	}
	body, err := xml.Marshal(list)
	if err != nil {
		return err
	}
	// Servers differ in which of the two digests they insist on.
	sum, md := sha256.Sum256(body), md5.Sum(body)
	_, answer, err := s.send(ctx, &s3Request{method: http.MethodPost, query: url.Values{"delete": {""}}, body: body, bodyFails: true,
		header: http.Header{
			"Content-Type":          {"application/xml"},
			"Content-Md5":           {base64.StdEncoding.EncodeToString(md[:])},
			"X-Amz-Checksum-Sha256": {base64.StdEncoding.EncodeToString(sum[:])},
		}})
	if err != nil {
		return named(strings.Join(paths, ","), err)
	}
	var result struct {
		XMLName xml.Name `xml:"DeleteResult"`
		Error   []struct{ Key, Code, Message string }
	}
	if err := parseXML("DeleteObjects", answer, &result); err != nil {
		return err
	}
	if len(result.Error) > 0 {
		e := result.Error[0]
		return &S3Error{msg: fmt.Sprintf("Generic S3 error: DeleteObjects request failed for key %s: %s (code: %s)", e.Key, e.Message, e.Code)}
	}
	return nil
}

// DeletePrefix removes every file below prefix and counts them.
func (s *S3) DeletePrefix(ctx context.Context, prefix string) (int64, error) {
	path, err := objectPath(prefix)
	if err != nil {
		return 0, err
	}
	var n int64
	query := url.Values{"list-type": {"2"}, "prefix": {path + "/"}}
	for {
		_, body, err := s.send(ctx, &s3Request{method: http.MethodGet, query: query})
		if err != nil {
			return n, genericS3("Error performing list request", err)
		}
		var page struct {
			XMLName               xml.Name `xml:"ListBucketResult"`
			Contents              []struct{ Key string }
			NextContinuationToken string
		}
		if err := parseXML("list", body, &page); err != nil {
			return n, err
		}
		paths := make([]string, len(page.Contents))
		for i, o := range page.Contents {
			paths[i] = o.Key
		}
		for len(paths) > 0 {
			batch := paths[:min(len(paths), listPage)]
			if err := s.deleteAll(ctx, batch); err != nil {
				return n, err
			}
			n += int64(len(batch))
			paths = paths[len(batch):]
		}
		if page.NextContinuationToken == "" {
			return n, nil
		}
		query.Set("continuation-token", page.NextContinuationToken)
	}
}

// Copy stores the file of one key under another too.
func (s *S3) Copy(ctx context.Context, from, to string) error {
	pr, pw := io.Pipe()
	go func() { _ = pw.CloseWithError(s.CopyTo(ctx, from, pw)) }()
	err := s.PutStream(ctx, to, pr)
	_ = pr.CloseWithError(err)
	return err
}

// DownloadURL is a signed address of the file that works for an hour, without a key of this server.
func (s *S3) DownloadURL(ctx context.Context, key string) (string, error) {
	path, err := objectPath(key)
	if err != nil {
		return "", err
	}
	if s.creds == nil {
		return s.url(path, nil), nil
	}
	creds, err := s.creds.Retrieve(ctx)
	if err != nil {
		return "", &S3Error{msg: "Generic S3 error: " + err.Error(), err: err}
	}
	query := url.Values{"X-Amz-Expires": {strconv.Itoa(int(downloadURLFor.Seconds()))}}
	if s.requestPayer {
		query.Set("x-amz-request-payer", "requester")
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url(path, query), nil)
	if err != nil {
		return "", err
	}
	signed, _, err := s.signer.PresignHTTP(ctx, creds, r, unsignedBody, "s3", s.region, clock.Real{}.Now())
	return signed, err
}
