package errmap

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

func TestInternal(t *testing.T) {
	nul := &pgconn.PgError{Code: "22021", Message: `invalid byte sequence for encoding "UTF8": 0x00`}
	cases := []struct {
		err        error
		status     int
		detail     string
		retryAfter string
	}{
		{&OperationValidationError{Reason: "Bank 'x' not found", Status: 404}, 404, "Bank 'x' not found", ""},
		{fmt.Errorf("wrapped: %w", &OperationValidationError{Reason: "r", Status: 404}), 500,
			"wrapped: Operation validation failed: r", ""},
		{fmt.Errorf("retain: %w", &StoreWriteUnavailable{Msg: "bank frozen"}), 503, "bank frozen", "30"},
		{&StoreWriteUnavailable{Msg: "m", RetryAfter: 7}, 503, "m", "7"},
		{fmt.Errorf("x: %w", &pgconn.PgError{Code: "HS503", Message: "reembed in progress"}), 503, "reembed in progress", "30"},
		{&pgconn.PgError{Code: "22000", Message: "expected 1536 dimensions, not 384"}, 503, "expected 1536 dimensions, not 384", "30"},
		{errors.New("different vector dimensions 3 and 2"), 503, "different vector dimensions 3 and 2", "30"},
		{fmt.Errorf("insert: %w", nul), 400, `Input contains text that cannot be stored: invalid byte sequence for encoding "UTF8": 0x00`, ""},
		{&pgconn.PgError{Code: "22P05", Message: "m"}, 400, "Input contains text that cannot be stored: m", ""},
		{&SurrogateEncodeError{Char: 0xd800, Pos: 3, End: 4}, 400,
			`Input contains text that cannot be stored: 'utf-8' codec can't encode character '\ud800' in position 3: surrogates not allowed`, ""},
		{errors.Join(errors.New("a"), &ProviderContentPolicyError{Msg: "refused"}), 422, "refused", ""},
		{fmt.Errorf("retain: %w", &llm.ContentPolicyError{Msg: "Fact extraction refused", Err: errors.New("blocked")}), 422,
			"Fact extraction refused", ""},
		{errors.New("boom"), 500, "boom", ""},
		{&pgconn.PgError{Code: "23505", Message: "duplicate key"}, 500, "duplicate key", ""},
	}
	for _, c := range cases {
		e := Internal(c.err, "test")
		ra := ""
		for _, h := range e.Headers {
			if h[0] == "Retry-After" {
				ra = h[1]
			}
		}
		if e.Status != c.status || e.Detail != c.detail || ra != c.retryAfter {
			t.Errorf("Internal(%v) = %d %q Retry-After %q, want %d %q %q", c.err, e.Status, e.Detail, ra, c.status, c.detail, c.retryAfter)
		}
	}
	if Expected(errors.New("boom")) != nil || Expected(&OperationValidationError{Reason: "r", Status: 403}) != nil {
		t.Error("Expected must leave server bugs and refusals to the caller")
	}
	if e := Expected(fmt.Errorf("w: %w", nul)); e == nil || e.Status != 400 {
		t.Errorf("Expected(22021) = %v", e)
	}
}

func TestSurrogateRange(t *testing.T) {
	got := (&SurrogateEncodeError{Char: 0xdc00, Pos: 2, End: 5}).Error()
	if got != "'utf-8' codec can't encode characters in position 2-4: surrogates not allowed" {
		t.Error(got)
	}
}

func TestWrite(t *testing.T) {
	for _, c := range []struct {
		e      *HTTPError
		body   string
		header string
	}{
		{New(404, "Bank 'ü' not found"), `{"detail":"Bank 'ü' not found"}`, ""},
		{New(503, "busy", [2]string{"Retry-After", "2"}), `{"detail":"busy"}`, "2"},
		{New(204, "gone"), "", ""},
		{New(422, []any{"a", 1.5}), `{"detail":["a",1.5]}`, ""},
	} {
		w := httptest.NewRecorder()
		Write(w, c.e)
		if w.Code != c.e.Status || w.Body.String() != c.body || w.Header().Get("Retry-After") != c.header {
			t.Errorf("%v: %d %q %v", c.e, w.Code, w.Body, w.Header())
		}
		if c.body != "" && w.Header().Get("Content-Type") != "application/json" {
			t.Errorf("%v: content-type %q", c.e, w.Header().Get("Content-Type"))
		}
	}
	w := httptest.NewRecorder()
	WriteEscaped(w, fmt.Errorf("x: %w", &StoreWriteUnavailable{Msg: "frozen"}))
	if w.Code != 503 || w.Header().Get("Retry-After") != "30" || w.Body.String() != `{"detail":"frozen"}` {
		t.Errorf("escaped store unavailable: %d %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	WriteEscaped(w, errors.New("boom"))
	if w.Code != 500 || w.Body.String() != "Internal Server Error" {
		t.Errorf("escaped error: %d %s", w.Code, w.Body)
	}
}
