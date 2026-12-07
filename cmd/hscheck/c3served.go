package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

// C3served (plan P1.16): the bytes the reference serves at /openapi.json, /docs,
// /docs/oauth2-redirect and /redoc, with HINDSIGHT_API_BASE_PATH unset and set to /hs, plus the
// response headers with and without Accept-Encoding: gzip. Writes testdata/openapi/served*.{json,html}
// and copies the unprefixed variants into internal/httpapi/docs/assets (the Go server embeds them).

type servedFile struct {
	base, path, file string
}

var servedFiles = []servedFile{
	{"", "/openapi.json", "served.json"},
	{"", "/docs", "served-docs.html"},
	{"", "/docs/oauth2-redirect", "served-oauth2-redirect.html"},
	{"", "/redoc", "served-redoc.html"},
	{"/hs", "/openapi.json", "served-hs.json"},
	{"/hs", "/docs", "served-docs-hs.html"},
	{"/hs", "/docs/oauth2-redirect", "served-oauth2-redirect-hs.html"},
	{"/hs", "/redoc", "served-redoc-hs.html"},
}

var embeddedCopies = map[string]string{"served.json": "openapi.json", "served-docs.html": "docs.html",
	"served-oauth2-redirect.html": "oauth2-redirect.html", "served-redoc.html": "redoc.html"}

type servedHeaders struct {
	Request string            `json:"request"`
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Bytes   int               `json:"bytes"`
}

var rawClient = &http.Client{Transport: &http.Transport{DisableCompression: true}}

func fetchRaw(ctx context.Context, url string, gz bool) (*servedHeaders, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, nil, err
	}
	if gz {
		req.Header.Set("Accept-Encoding", "gzip")
	}
	resp, err := rawClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, err
	}
	h := &servedHeaders{Status: resp.StatusCode, Headers: map[string]string{}, Bytes: len(body)}
	for _, k := range []string{"Content-Type", "Content-Length", "Content-Encoding", "Vary"} {
		if v := resp.Header.Values(k); len(v) > 0 {
			h.Headers[k] = v[0]
		}
	}
	return h, body, nil
}

func c3served(ctx context.Context, e *env) (*result, error) {
	outDir := filepath.Join(e.root, "testdata", "openapi")
	assets := filepath.Join(e.root, "internal", "httpapi", "docs", "assets")
	for _, d := range []string{outDir, assets} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return nil, err
		}
	}
	var headers []*servedHeaders
	bodies := map[string][]byte{}
	l, err := startLive(ctx, e, "exact-mock", nil, "")
	if err != nil {
		return nil, err
	}
	defer l.close()
	for _, base := range []string{"", "/hs"} {
		if base != "" {
			if err := l.restart(ctx, "python-hs", "exact-mock", map[string]string{"HINDSIGHT_API_BASE_PATH": base}); err != nil {
				return nil, err
			}
		}
		for _, f := range servedFiles {
			if f.base != base {
				continue
			}
			for _, gz := range []bool{false, true} {
				h, body, err := fetchRaw(ctx, l.ref.BaseURL+base+f.path, gz)
				if err != nil {
					return nil, err
				}
				h.Request = fmt.Sprintf("GET %s%s gzip=%t", base, f.path, gz)
				headers = append(headers, h)
				if h.Status != http.StatusOK {
					return nil, fmt.Errorf("%s: status %d", h.Request, h.Status)
				}
				if !gz {
					bodies[f.file] = body
				}
			}
		}
	}
	if !bytes.Equal(bodies["served-oauth2-redirect.html"], bodies["served-oauth2-redirect-hs.html"]) {
		return nil, fmt.Errorf("oauth2-redirect differs with a base path")
	}
	delete(bodies, "served-oauth2-redirect-hs.html")
	for name, body := range bodies {
		if err := os.WriteFile(filepath.Join(outDir, name), body, 0o644); err != nil {
			return nil, err
		}
		if dst, ok := embeddedCopies[name]; ok {
			if err := os.WriteFile(filepath.Join(assets, dst), body, 0o644); err != nil {
				return nil, err
			}
		}
	}
	hj, err := json.MarshalIndent(headers, "", " ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(outDir, "served-headers.json"), append(hj, '\n'), 0o644); err != nil {
		return nil, err
	}
	sum := fmt.Sprintf("captured %d documents (openapi.json %d bytes, with /hs %d bytes)", len(bodies),
		len(bodies["served.json"]), len(bodies["served-hs.json"]))
	return &result{Expected: true, Summary: sum, Details: headers}, nil
}
