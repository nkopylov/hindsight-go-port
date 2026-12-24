// Package s3test is an S3 and Google Cloud Storage server for tests: one bucket, named "bucket", in memory. It checks no
// signature.
package s3test

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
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
	listed  string // the last key of the last page
	Objects map[string][]byte
	Parts   map[int][]byte // of the last upload in parts
	Log     []string       // method and URL of each request
	Headers []http.Header
	Bodies  [][]byte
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
	f.Bodies = append(f.Bodies, body)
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
		_, _ = io.WriteString(w, "<InitiateMultipartUploadResult><Bucket>bucket</Bucket><Key>k</Key><UploadId>u+1</UploadId></InitiateMultipartUploadResult>")
	case r.Method == http.MethodPost && q.Get("uploadId") == "u+1":
		var all []byte
		for n := 1; f.Parts[n] != nil; n++ {
			all = append(all, f.Parts[n]...)
		}
		f.Objects[key] = all
		w.Header().Set("ETag", `"e"`)
		_, _ = io.WriteString(w, "<CompleteMultipartUploadResult><ETag>e</ETag></CompleteMultipartUploadResult>")
	case r.Method == http.MethodPut && q.Has("partNumber"):
		n, _ := strconv.Atoi(q.Get("partNumber"))
		f.Parts[n] = body
		w.Header().Set("ETag", fmt.Sprintf(`"p%d"`, n))
	case r.Method == http.MethodPut:
		f.Objects[key] = body
		w.Header().Set("ETag", `"e"`)
	case r.Method == http.MethodDelete && f.Objects[key] == nil && !q.Has("uploadId") && r.Header.Get("X-Amz-Content-Sha256") == "":
		http.Error(w, "<Error><Code>NoSuchKey</Code></Error>", http.StatusNotFound) // S3 says nothing
	case r.Method == http.MethodDelete:
		if !q.Has("uploadId") {
			delete(f.Objects, key)
		}
		w.WriteHeader(http.StatusNoContent)
	case q.Get("list-type") == "2":
		if !q.Has("continuation-token") {
			f.listed = ""
		}
		var found []string
		for k := range f.Objects {
			if strings.HasPrefix(k, q.Get("prefix")) && k > f.listed {
				found = append(found, k)
			}
		}
		slices.Sort(found)
		next := ""
		if len(found) > 2 {
			found, next = found[:2], "<NextContinuationToken>a b+c</NextContinuationToken>"
			f.listed = found[1]
		}
		_, _ = io.WriteString(w, "<ListBucketResult>"+next)
		for _, k := range found {
			_, _ = fmt.Fprintf(w, "<Contents><Key>%s</Key><Size>%d</Size><LastModified>2026-12-24T07:00:00.000Z</LastModified><ETag>e</ETag></Contents>", k, len(f.Objects[k]))
		}
		_, _ = io.WriteString(w, "</ListBucketResult>")
	case f.Objects[key] == nil:
		http.Error(w, "<Error><Code>NoSuchKey</Code></Error>", http.StatusNotFound)
	default:
		w.Header().Set("ETag", `"e"`)
		content := bytes.NewReader(f.Objects[key])
		f.mu.Unlock() // a copy writes while it reads
		http.ServeContent(w, r, "", time.Unix(1_800_000_000, 0), content)
		f.mu.Lock()
	}
}

// Take returns the requests so far and forgets them.
func (f *Server) Take() (log []string, headers []http.Header, bodies [][]byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	log, headers, bodies = f.Log, f.Headers, f.Bodies
	f.Log, f.Headers, f.Bodies = nil, nil, nil
	return log, headers, bodies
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

// GCSEnviron are the settings for Google Cloud Storage. key is that of a service account.
func (f *Server) GCSEnviron(key string) []string {
	return []string{"HINDSIGHT_API_FILE_STORAGE_TYPE=gcs", "HINDSIGHT_API_FILE_STORAGE_GCS_BUCKET=bucket",
		"HINDSIGHT_API_FILE_STORAGE_GCS_SERVICE_ACCOUNT_KEY=" + key, "GOOGLE_BASE_URL=" + f.URL, "GOOGLE_ALLOW_HTTP=true"}
}

// ServiceAccount is a new key file of a service account that does not exist.
func ServiceAccount(t testing.TB) string {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(map[string]string{"type": "service_account", "project_id": "p", "private_key_id": "kid", "client_id": "1",
		"client_email": "files@p.iam.gserviceaccount.com", "token_uri": "http://127.0.0.1:1/token",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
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
