package middleware

import (
	"bytes"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/klauspost/compress/gzip"
)

var gzipWriters = sync.Pool{New: func() any {
	zw, _ := gzip.NewWriterLevel(nil, gzip.DefaultCompression)
	return zw
}}

var excludedContentTypes = map[string]bool{
	"application/grpc": true, "application/gzip": true, "application/x-gzip": true, "application/zip": true,
	"audio/*": true, "font/woff": true, "font/woff2": true, "image/avif": true, "image/gif": true,
	"image/jpeg": true, "image/png": true, "image/webp": true, "text/event-stream": true, "video/*": true,
}

type bufferWriter struct {
	w      http.ResponseWriter
	header http.Header
	status int
	direct bool // the response goes to w as it comes
	body   bytes.Buffer
}

func (b *bufferWriter) Header() http.Header { return b.header }

func (b *bufferWriter) WriteHeader(code int) {
	if b.status != 0 {
		return
	}
	b.status = code
	if b.direct = passThrough(b); b.direct {
		b.send()
	}
}

func (b *bufferWriter) send() {
	for k, v := range b.header {
		b.w.Header()[k] = v
	}
	b.w.WriteHeader(b.status)
}

func (b *bufferWriter) Write(p []byte) (int, error) {
	b.WriteHeader(http.StatusOK)
	if b.direct {
		return b.w.Write(p)
	}
	return b.body.Write(p)
}

// GZip compresses complete responses of at least minSize bytes when Accept-Encoding
// contains "gzip"; such a response gets "Vary: Accept-Encoding" whether or not it is compressed.
// A response that already has Content-Encoding, a 206 and excluded media types pass untouched, as they are written. A
// negative minSize turns the middleware off.
func GZip(minSize int) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if minSize < 0 {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			buf := &bufferWriter{w: w, header: http.Header{}}
			next.ServeHTTP(buf, r)
			buf.WriteHeader(http.StatusOK)
			if buf.direct {
				return
			}
			body := buf.body.Bytes()
			if len(body) >= minSize {
				addVary(buf.header, "Accept-Encoding")
				if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
					var z bytes.Buffer
					zw := gzipWriters.Get().(*gzip.Writer)
					zw.Reset(&z)
					_, _ = zw.Write(body)
					_ = zw.Close()
					gzipWriters.Put(zw)
					body = z.Bytes()
					buf.header.Set("Content-Encoding", "gzip")
					buf.header.Set("Content-Length", strconv.Itoa(len(body)))
				}
			}
			buf.send()
			_, _ = w.Write(body)
		})
	}
}

func passThrough(b *bufferWriter) bool {
	if len(b.header.Values("Content-Encoding")) > 0 || b.status == http.StatusPartialContent {
		return true
	}
	mt, _, _ := strings.Cut(b.header.Get("Content-Type"), ";")
	mt = strings.ToLower(strings.TrimSpace(mt))
	major, _, _ := strings.Cut(mt, "/")
	return excludedContentTypes[mt] || excludedContentTypes[major+"/*"] ||
		(strings.HasPrefix(mt, "application/grpc+") && excludedContentTypes["application/grpc"])
}

func addVary(h http.Header, v string) {
	if len(h.Values("Vary")) > 0 {
		h.Set("Vary", h.Get("Vary")+", "+v)
		return
	}
	h.Set("Vary", v)
}
