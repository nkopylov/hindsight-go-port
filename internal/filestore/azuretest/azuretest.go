// Package azuretest is an Azure Blob Storage server for tests: the account "acct" with one container, named "bucket", in
// memory. It checks no signature.
package azuretest

import (
	"bufio"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Key is the key of the account.
const Key = "a2tra2tra2tra2tra2tra2tra2tra2tra2tra2tra2s="

// Server is the container. Before answers a request itself by returning true.
type Server struct {
	*httptest.Server
	Before func(w http.ResponseWriter, r *http.Request) bool

	mu      sync.Mutex
	Objects map[string][]byte
	Blocks  map[string][]byte
	Log     []string // method and URL of each request
	Headers []http.Header
	Bodies  [][]byte
}

// New starts an empty container.
func New(t testing.TB) *Server {
	f := &Server{Objects: map[string][]byte{}, Blocks: map[string][]byte{}}
	f.Server = httptest.NewServer(f)
	t.Cleanup(f.Close)
	return f
}

// Token is what the server gives out as an access token.
const Token = `{"access_token":"tok","expires_in":3600,"expires_on":"4102444800","token_type":"Bearer","resource":"r"}`

const delegationKey = xml.Header + "<UserDelegationKey><SignedOid>oid</SignedOid><SignedTid>tid</SignedTid><SignedStart>2026-12-24T07:00:00Z</SignedStart>" +
	"<SignedExpiry>2026-12-24T19:00:00Z</SignedExpiry><SignedService>b</SignedService><SignedVersion>2023-11-03</SignedVersion><Value>" + Key + "</Value></UserDelegationKey>"

func (f *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Log, f.Headers, f.Bodies = append(f.Log, r.Method+" "+r.URL.RequestURI()), append(f.Headers, r.Header), append(f.Bodies, body)
	if f.Before != nil && f.Before(w, r) {
		return
	}
	key, q := strings.TrimPrefix(r.URL.Path, "/acct/bucket/"), r.URL.Query()
	w.Header().Set("X-Ms-Request-Id", "r")
	created := func() {
		w.Header().Set("ETag", `"e"`)
		w.Header().Set("Last-Modified", time.Unix(1_800_000_000, 0).UTC().Format(http.TimeFormat))
		w.WriteHeader(http.StatusCreated)
	}
	switch comp := q.Get("comp"); {
	case strings.HasSuffix(r.URL.Path, "/token"):
		_, _ = io.WriteString(w, Token)
	case comp == "userdelegationkey":
		_, _ = io.WriteString(w, delegationKey)
	case comp == "batch":
		f.batch(w, r, body)
	case comp == "block":
		f.Blocks[q.Get("blockid")] = body
		w.WriteHeader(http.StatusCreated)
	case comp == "blocklist":
		var list struct{ Uncommitted []string }
		_ = xml.Unmarshal(body, &list)
		var all []byte
		for _, id := range list.Uncommitted {
			all = append(all, f.Blocks[id]...)
		}
		clear(f.Blocks)
		f.Objects[key] = all
		created()
	case comp == "list":
		var found []string
		for k := range f.Objects {
			if strings.HasPrefix(k, q.Get("prefix")) && k > q.Get("marker") {
				found = append(found, k)
			}
		}
		slices.Sort(found)
		next := ""
		if len(found) > 200 {
			found, next = found[:200], found[199]
		}
		_, _ = io.WriteString(w, xml.Header+"<EnumerationResults><Blobs>")
		for _, k := range found {
			_, _ = fmt.Fprintf(w, "<Blob><Name>%s</Name><Properties><Last-Modified>Thu, 24 Dec 2026 07:00:00 GMT</Last-Modified><Etag>e</Etag>"+
				"<Content-Length>%d</Content-Length><Content-Type>a/b</Content-Type></Properties></Blob>", k, len(f.Objects[k]))
		}
		_, _ = fmt.Fprintf(w, "</Blobs><NextMarker>%s</NextMarker></EnumerationResults>", next)
	case r.Method == http.MethodPut:
		f.Objects[key] = body
		created()
	case f.Objects[key] == nil:
		w.Header().Set("X-Ms-Error-Code", "BlobNotFound")
		http.Error(w, "<Error><Code>BlobNotFound</Code></Error>", http.StatusNotFound)
	default:
		w.Header().Set("ETag", `"e"`)
		content := bytes.NewReader(f.Objects[key])
		f.mu.Unlock() // a copy writes while it reads
		http.ServeContent(w, r, "", time.Unix(1_800_000_000, 0), content)
		f.mu.Lock()
	}
}

// Boundary is what separates the parts of a batch. obstore does not quote it even if it has to.
func Boundary(h http.Header) string {
	_, b, _ := strings.Cut(h.Get("Content-Type"), "boundary=")
	return strings.Trim(b, `"`)
}

func (f *Server) batch(w http.ResponseWriter, r *http.Request, body []byte) {
	out := multipart.NewWriter(w)
	w.Header().Set("Content-Type", "multipart/mixed; boundary="+out.Boundary())
	w.WriteHeader(http.StatusAccepted)
	for in := multipart.NewReader(bytes.NewReader(body), Boundary(r.Header)); ; {
		part, err := in.NextRawPart()
		if err != nil {
			break
		}
		status := "404 The specified blob does not exist."
		if one, err := http.ReadRequest(bufio.NewReader(part)); err != nil {
			status = "400 " + err.Error()
		} else if key := strings.TrimPrefix(one.URL.Path, "/acct/bucket/"); f.Objects[key] != nil {
			delete(f.Objects, key)
			status = "202 Accepted"
		}
		answer, _ := out.CreatePart(textproto.MIMEHeader{"Content-Type": {"application/http"}, "Content-Id": part.Header["Content-Id"]})
		_, _ = io.WriteString(answer, "HTTP/1.1 "+status+"\r\nx-ms-request-id: r\r\nContent-Length: 0\r\n\r\n")
	}
	_ = out.Close()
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

// Environ are the settings that keep Hindsight's files in the container.
func (f *Server) Environ() []string {
	return []string{"HINDSIGHT_API_FILE_STORAGE_TYPE=azure", "HINDSIGHT_API_FILE_STORAGE_AZURE_CONTAINER=bucket",
		"HINDSIGHT_API_FILE_STORAGE_AZURE_ACCOUNT_NAME=acct", "HINDSIGHT_API_FILE_STORAGE_AZURE_ACCOUNT_KEY=" + Key,
		"AZURE_STORAGE_ENDPOINT=" + f.URL + "/acct", "AZURE_ALLOW_HTTP=true"}
}

// Put stores a blob.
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
