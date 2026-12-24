// Package docs serves /openapi.json, /docs, /docs/oauth2-redirect and /redoc with the bytes the
// reference serves. assets/ is written by `go run ./cmd/hscheck c3served` (copies of
// testdata/openapi/served*.{json,html} without a base path); a base path is spliced in the way the
// reference does it.
package docs

import (
	"bytes"
	_ "embed"
	"fmt"
	"net/http"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/router"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// The four bodies, read-only.
var (
	//go:embed assets/openapi.json
	openAPI []byte
	//go:embed assets/docs.html
	swagger []byte
	//go:embed assets/oauth2-redirect.html
	oauth2Redirect []byte
	//go:embed assets/redoc.html
	redoc []byte
)

const htmlType = "text/html; charset=utf-8"

// Documents holds the four bodies for one base path.
type Documents struct {
	OpenAPI, Swagger, OAuth2Redirect, ReDoc []byte
}

func splice(doc []byte, old, new string) ([]byte, error) {
	if bytes.Count(doc, []byte(old)) != 1 {
		return nil, fmt.Errorf("docs: %q does not occur exactly once", old)
	}
	return bytes.Replace(doc, []byte(old), []byte(new), 1), nil
}

// Build returns the documents for basePath (HINDSIGHT_API_BASE_PATH): with a base path, openapi.json
// gains a trailing "servers" entry and the HTML pages point below it.
func Build(basePath string) (*Documents, error) {
	root := strings.TrimRight(basePath, "/")
	d := &Documents{OpenAPI: openAPI, Swagger: swagger, OAuth2Redirect: oauth2Redirect, ReDoc: redoc}
	if root == "" {
		return d, nil
	}
	url, err := pyjson.Dumps(root, pyjson.Options{})
	if err != nil {
		return nil, err
	}
	if !bytes.HasSuffix(d.OpenAPI, []byte("}")) || bytes.Contains(d.OpenAPI, []byte(`"servers":`)) {
		return nil, fmt.Errorf("docs: openapi.json snapshot has an unexpected shape")
	}
	d.OpenAPI = append(bytes.Clone(d.OpenAPI[:len(d.OpenAPI)-1]), `,"servers":[{"url":`+url+`}]}`...)
	if d.Swagger, err = splice(d.Swagger, "url: '/openapi.json',", "url: '"+root+"/openapi.json',"); err != nil {
		return nil, err
	}
	if d.Swagger, err = splice(d.Swagger, "window.location.origin + '/docs/oauth2-redirect'",
		"window.location.origin + '"+root+"/docs/oauth2-redirect'"); err != nil {
		return nil, err
	}
	if d.ReDoc, err = splice(d.ReDoc, `<redoc spec-url="/openapi.json">`, `<redoc spec-url="`+root+`/openapi.json">`); err != nil {
		return nil, err
	}
	return d, nil
}

func serve(contentType string, body []byte) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		errmap.WriteBody(w, http.StatusOK, contentType, body)
	})
}

// Register installs the four handlers on rt for basePath.
func Register(rt *router.Router, basePath string) error {
	d, err := Build(basePath)
	if err != nil {
		return err
	}
	for _, h := range []struct {
		path string
		h    http.Handler
	}{
		{"/openapi.json", serve("application/json", d.OpenAPI)},
		{"/docs", serve(htmlType, d.Swagger)},
		{"/docs/oauth2-redirect", serve(htmlType, d.OAuth2Redirect)},
		{"/redoc", serve(htmlType, d.ReDoc)},
	} {
		if err := rt.Handle(http.MethodGet, h.path, h.h); err != nil {
			return err
		}
	}
	return nil
}
