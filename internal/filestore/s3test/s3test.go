// Package s3test is an S3 server for tests: one bucket, named "bucket", in memory. It checks no signature.
package s3test

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Server is the bucket. Before answers a request itself by returning true.
type Server struct {
	*httptest.Server
	Before func(w http.ResponseWriter, r *http.Request) bool

	mu      sync.Mutex
	Objects map[string][]byte
	Parts   map[int][]byte // of the last upload in parts
	Log     []string       // method and URL of each request
	Headers []http.Header
}

// New starts an empty bucket.
func New(t testing.TB) *Server {
	f := &Server{Objects: map[string][]byte{}, Parts: map[int][]byte{}}
	f.Server = httptest.NewServer(f)
	t.Cleanup(f.Close)
	return f
}

func (f *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Log, f.Headers = append(f.Log, r.Method+" "+r.URL.RequestURI()), append(f.Headers, r.Header)
	if f.Before != nil && f.Before(w, r) {
		return
	}
	key, q := strings.TrimPrefix(r.URL.Path, "/bucket/"), r.URL.Query()
	switch {
	case r.Method == http.MethodPost && q.Has("delete"):
		var list struct{ Object []struct{ Key string } }
		_ = xml.Unmarshal(body, &list)
		for _, o := range list.Object {
			delete(f.Objects, o.Key)
		}
		_, _ = io.WriteString(w, `<DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"></DeleteResult>`)
	case r.Method == http.MethodPost && q.Has("uploads"):
		clear(f.Parts)
		_, _ = io.WriteString(w, "<InitiateMultipartUploadResult><UploadId>u+1</UploadId></InitiateMultipartUploadResult>")
	case r.Method == http.MethodPost && q.Get("uploadId") == "u+1":
		var all []byte
		for n := 1; f.Parts[n] != nil; n++ {
			all = append(all, f.Parts[n]...)
		}
		f.Objects[key] = all
		_, _ = io.WriteString(w, "<CompleteMultipartUploadResult/>")
	case r.Method == http.MethodPut && q.Has("partNumber"):
		n, _ := strconv.Atoi(q.Get("partNumber"))
		f.Parts[n] = body
		w.Header().Set("ETag", fmt.Sprintf(`"p%d"`, n))
	case r.Method == http.MethodPut:
		f.Objects[key] = body
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	case q.Get("list-type") == "2":
		var found []string
		for k := range f.Objects {
			if strings.HasPrefix(k, q.Get("prefix")) {
				found = append(found, k)
			}
		}
		slices.Sort(found)
		next := ""
		if len(found) > 2 {
			found, next = found[:2], "<NextContinuationToken>a b+c</NextContinuationToken>"
		}
		_, _ = io.WriteString(w, "<ListBucketResult>"+next)
		for _, k := range found {
			_, _ = fmt.Fprintf(w, "<Contents><Key>%s</Key></Contents>", k)
		}
		_, _ = io.WriteString(w, "</ListBucketResult>")
	case f.Objects[key] == nil:
		http.Error(w, "<Error><Code>NoSuchKey</Code></Error>", http.StatusNotFound)
	default:
		w.Header().Set("ETag", `"e"`)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(f.Objects[key]))
	}
}

// Requests is a copy of Log.
func (f *Server) Requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.Log)
}

// Environ are the settings that keep Hindsight's files in the bucket.
func (f *Server) Environ() []string {
	return []string{"HINDSIGHT_API_FILE_STORAGE_TYPE=s3", "HINDSIGHT_API_FILE_STORAGE_S3_BUCKET=bucket", "HINDSIGHT_API_FILE_STORAGE_S3_ENDPOINT=" + f.URL,
		"HINDSIGHT_API_FILE_STORAGE_S3_ACCESS_KEY_ID=test-key", "HINDSIGHT_API_FILE_STORAGE_S3_SECRET_ACCESS_KEY=test-secret"}
}

// Put stores an object.
func (f *Server) Put(key, data string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Objects[key] = []byte(data)
}

// Keys are the stored keys, sorted.
func (f *Server) Keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Sorted(maps.Keys(f.Objects))
}
