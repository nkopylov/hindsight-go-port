package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

type countingAuth struct {
	calls  int
	schema string
	err    error
}

func (c *countingAuth) Authenticate(context.Context, *string) (apikey.Caller, error) {
	c.calls++
	return apikey.Caller{Schema: c.schema}, c.err
}

func (c *countingAuth) Tenants() []apikey.Tenant { return []apikey.Tenant{{Schema: c.schema}} }

func newTestEngine(a apikey.Authenticator) *Engine {
	return &Engine{auth: a, Names: fq.Names{Configured: "public"}}
}

func TestAuthenticateRequiresContext(t *testing.T) {
	e := newTestEngine(&countingAuth{schema: "public"})
	_, err := e.Authenticate(context.Background(), nil)
	var ae *apikey.AuthenticationError
	if !errors.As(err, &ae) || err.Error() != "Authentication failed: RequestContext is required" {
		t.Fatalf("err %v", err)
	}
}

func TestAuthenticateSetsAndCachesSchema(t *testing.T) {
	a := &countingAuth{schema: "tenant_a"}
	e := newTestEngine(a)
	rc := &RequestContext{}
	for range 3 {
		ctx, err := e.Authenticate(context.Background(), rc)
		if err != nil {
			t.Fatal(err)
		}
		if got := e.Names.Schema(ctx); got != "tenant_a" {
			t.Fatalf("schema in context %q", got)
		}
	}
	if a.calls != 1 {
		t.Fatalf("authenticator called %d times, want 1 per request context", a.calls)
	}
}

func TestAuthenticateFailureIsNotCached(t *testing.T) {
	a := &countingAuth{err: &apikey.AuthenticationError{Reason: "Invalid API key"}}
	e := newTestEngine(a)
	rc := &RequestContext{}
	for range 2 {
		if _, err := e.Authenticate(context.Background(), rc); err == nil || err.Error() != "Authentication failed: Invalid API key" {
			t.Fatalf("err %v", err)
		}
	}
	if a.calls != 2 {
		t.Fatalf("calls %d", a.calls)
	}
}

func TestAuthenticateInternalSkipsExtension(t *testing.T) {
	a := &countingAuth{err: errors.New("must not be called")}
	e := newTestEngine(a)
	in := fq.WithSchema(context.Background(), "tenant_b")
	for _, rc := range []*RequestContext{{Internal: true}, {MCPAuthenticated: true}} {
		ctx, err := e.Authenticate(in, rc)
		if err != nil || e.Names.Schema(ctx) != "tenant_b" {
			t.Fatalf("rc %+v: schema %q err %v", rc, e.Names.Schema(ctx), err)
		}
	}
	if a.calls != 0 {
		t.Fatalf("calls %d", a.calls)
	}
}

func TestHealthNotInitialized(t *testing.T) {
	e := newTestEngine(apikey.None{Schema: "public"})
	got, err := pyjson.Dumps(e.HealthCheck(context.Background()), pyjson.Options{Separators: &[2]string{",", ":"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"status":"unhealthy","reason":"not_initialized"}`; got != want {
		t.Fatalf("health %s, want %s", got, want)
	}
}

func TestErrorTexts(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		{&ErrValidation{Status: 404, Reason: "Bank 'x' not found"}, "Operation validation failed: Bank 'x' not found"},
		{&ErrValue{Msg: "bad"}, "bad"},
		{BankNotFound("x"), "Operation validation failed: Bank 'x' not found"},
	} {
		if c.err.Error() != c.want {
			t.Errorf("%T: %q, want %q", c.err, c.err.Error(), c.want)
		}
	}
	var ve *ErrValidation
	if !errors.As(BankNotFound("x"), &ve) || ve.Status != 404 {
		t.Fatal("BankNotFound is not a 404 ErrValidation")
	}
}
