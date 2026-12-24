package plugins

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/db/dburl"
	// The sign-in with a key per user, which Hindsight has as an extension.
	_ "github.com/nkopylov/hindsight-go-port/plugins/statickeys"
)

// Host is what a server gives its plugins.
type Host struct {
	// Handler and BasePath serve Client.
	Handler   http.Handler
	BasePath  string
	Pool      *pgxpool.Pool
	Provision func(ctx context.Context, schema string) error
}

func (h *Host) Client() *http.Client { return &http.Client{Transport: h} }

func (h *Host) Database() *pgxpool.Pool { return h.Pool }

func (h *Host) Migrate(ctx context.Context, schema string) error {
	if h.Provision == nil {
		return errors.New("this program does not migrate schemas for plugins")
	}
	return h.Provision(ctx, schema)
}

// RoundTrip answers a request with the server's handler.
func (h *Host) RoundTrip(r *http.Request) (*http.Response, error) {
	if h.Handler == nil {
		return nil, errors.New("this program does not serve the HTTP API")
	}
	in := r.Clone(r.Context())
	if in.Body == nil {
		in.Body = http.NoBody
	}
	defer func() { _ = in.Body.Close() }()
	in.URL.Path, in.URL.RawPath = h.BasePath+in.URL.Path, ""
	if r.URL.RawPath != "" {
		in.URL.RawPath = h.BasePath + r.URL.RawPath
	}
	if in.Host == "" {
		in.Host = in.URL.Host
	}
	in.RequestURI, in.RemoteAddr = in.URL.RequestURI(), "127.0.0.1:0"
	in.Proto, in.ProtoMajor, in.ProtoMinor = "HTTP/1.1", 1, 1
	w := &answer{header: http.Header{}}
	h.Handler.ServeHTTP(w, in)
	w.WriteHeader(http.StatusOK)
	return &http.Response{Status: http.StatusText(w.status), StatusCode: w.status, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: w.sent, Body: io.NopCloser(&w.body), ContentLength: int64(w.body.Len()), Request: r}, nil
}

type answer struct {
	header, sent http.Header
	status       int
	body         bytes.Buffer
}

func (a *answer) Header() http.Header { return a.header }

func (a *answer) WriteHeader(status int) {
	if a.status == 0 && status >= http.StatusOK {
		a.status, a.sent = status, a.header.Clone()
	}
}

func (a *answer) Write(b []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	return a.body.Write(b)
}

// AddSchemas adds to names the schemas of the tenants that a sign-in plugin names. The plugin is started for that, with
// the database at url, and stopped again.
func AddSchemas(ctx context.Context, auth apikey.Authenticator, url string, names []string) ([]string, error) {
	p, ok := auth.(*apikey.Plugin)
	if !ok {
		return names, nil
	}
	url, err := dburl.ToLibpqURL(url)
	if err != nil {
		return nil, err
	}
	pg, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	defer pg.Close()
	s := &Set{Tenant: p.Tenant}
	if err := s.Start(ctx, &Host{Pool: pg}); err != nil {
		return nil, err
	}
	defer s.Stop(ctx)
	list, err := apikey.List(ctx, auth)
	if err != nil {
		return nil, err
	}
	for _, t := range list {
		if t.Schema != "" && !slices.Contains(names, t.Schema) {
			names = append(names, t.Schema)
		}
	}
	return names, nil
}
