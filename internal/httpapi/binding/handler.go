package binding

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/httpapi/errmap"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/middleware"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/router"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Options are the route-specific steps around binding.
type Options struct {
	// Before runs after routing, before anything is read: bank alias resolution (it may rewrite
	// params) and the knowledge-bank refusal. An error is the response.
	Before func(r *http.Request, params map[string]string) error
	// Dependency runs each dependency whose parameters validated, in FastAPI's order.
	Dependency Hook
	// Spool keeps a large body in a file while it is handled, in place of memory; h must not keep any of it.
	Spool bool
}

// Handle serves route index (as in httpapi.Routes): Before, the X-Ignored-Params scan, body and
// parameter binding, then h with the bound values; failures are answered as the reference does.
func Handle(index int, opts Options, h func(http.ResponseWriter, *http.Request, *Bound)) (http.Handler, error) {
	rs, err := Route(index)
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m, _ := router.FromContext(r.Context())
		params := make(map[string]string, len(m.Params))
		for k, v := range m.Params {
			params[k] = v
		}
		if opts.Before != nil {
			if err := opts.Before(r, params); err != nil {
				errmap.WriteEscaped(w, err)
				return
			}
		}
		var body []byte
		var err error
		if opts.Spool {
			var free func()
			if body, free, err = spool(r.Body); err == nil {
				defer free()
			}
		} else {
			body, err = io.ReadAll(r.Body)
		}
		if err != nil {
			errmap.Write(w, errParseBody)
			return
		}
		req := &Request{Method: r.Method, RawQuery: r.URL.RawQuery, Header: r.Header, PathParams: params, Body: body}
		ignored, err := rs.Ignored(req)
		if err != nil {
			errmap.WriteEscaped(w, err)
			return
		}
		if len(ignored) > 0 {
			middleware.SetIgnoredParams(r.Context(), strings.Join(ignored, ", "))
		}
		bound, err := rs.Bind(req, opts.Dependency)
		if err != nil {
			WriteError(w, r, err)
			return
		}
		bound.Body = body
		h(w, r, bound)
	}), nil
}

// WriteError answers a binding failure: the 422 document, an HTTP error, or the plain 500.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	var ve *ValidationError
	if errors.As(err, &ve) {
		body := pyjson.NewOrderedMap()
		body.Set("detail", ve.Detail())
		if !encodable(body) {
			middleware.SetIgnoredParams(r.Context(), "")
			errmap.WriteBody(w, http.StatusInternalServerError, "text/plain; charset=utf-8", []byte("Internal Server Error"))
			return
		}
		errmap.WriteJSON(w, http.StatusUnprocessableEntity, body)
		return
	}
	if errors.Is(err, ErrUncaught) {
		errmap.WriteBody(w, http.StatusInternalServerError, "text/plain; charset=utf-8", []byte("Internal Server Error"))
		return
	}
	errmap.WriteEscaped(w, err)
}

// Model returns the validated model bound to parameter name.
func (b *Bound) Model(name string) (*Model, bool) {
	m, ok := b.Values[name].(*Model)
	return m, ok
}

// DecodeModel decodes the fields the request set on model parameter name into dst (an apireq
// struct) and applies its schema defaults, so dst tells a left-out field from an explicit null.
func (b *Bound) DecodeModel(name string, dst any) error {
	m, ok := b.Model(name)
	if !ok {
		return fmt.Errorf("binding: %s is not a model", name)
	}
	s, err := pyjson.Dumps(m.SetFields(), pyjson.Options{Separators: &[2]string{",", ":"}})
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(s), dst); err != nil {
		return err
	}
	if d, ok := dst.(interface{ ApplyDefaults() }); ok {
		d.ApplyDefaults()
	}
	return nil
}
