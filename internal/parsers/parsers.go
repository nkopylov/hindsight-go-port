// Package parsers turns an uploaded file into Markdown with a named parser, or the first of an
// ordered chain that yields text.
package parsers

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/worker/pyerrors"
)

// Parser converts one file. An error of class UnsupportedFileTypeError is a file type it refuses.
type Parser interface {
	Name() string
	Convert(ctx context.Context, data []byte, filename string) (string, error)
}

// Registry holds the parsers this server has the settings for.
type Registry struct{ parsers []Parser }

// New registers markitdown, then iris and llama_parse when their credentials are set. Image OCR
// switched on without its settings is an error.
func New(s *config.StaticConfig) (*Registry, error) {
	md, err := newMarkitdown(s)
	if err != nil {
		return nil, err
	}
	r := &Registry{parsers: []Parser{md}}
	if t, o := s.FileParserIrisToken, s.FileParserIrisOrgID; t != nil && o != nil {
		r.parsers = append(r.parsers, newIris(*t, *o))
	}
	if k := s.FileParserLlamaParseAPIKey; k != nil {
		r.parsers = append(r.parsers, newLlamaParse(*k))
	}
	return r, nil
}

// Names are the registered parsers in order.
func (r *Registry) Names() []string {
	out := make([]string, len(r.parsers))
	for i, p := range r.parsers {
		out[i] = p.Name()
	}
	return out
}

func (r *Registry) get(name string) (Parser, error) {
	for _, p := range r.parsers {
		if p.Name() == name {
			return p, nil
		}
	}
	return nil, &pyerrors.Error{Class: "ValueError",
		Msg: fmt.Sprintf("Parser '%s' not found. Available: %s", name, pyval.ReprStrings(r.Names()))}
}

// Convert tries the named parsers in order and returns the first non-blank text; the last error
// when none gives any.
func (r *Registry) Convert(ctx context.Context, chain []string, data []byte, filename string) (text, parser string, err error) {
	err = runtimeError("No parsers available for '%s'", filename)
	for _, name := range chain {
		p, unknown := r.get(name)
		if unknown != nil {
			return "", "", unknown
		}
		text, err = p.Convert(ctx, data, filename)
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		switch {
		case err == nil && pyfmt.Strip(text) != "":
			return text, name, nil
		case err == nil:
			err = runtimeError("Parser '%s' returned no content for '%s'", name, filename)
			slog.WarnContext(ctx, fmt.Sprintf("Parser '%s' returned empty content for '%s', trying next", name, filename))
		case pyerrors.IsInstance(err, "UnsupportedFileTypeError"):
			slog.WarnContext(ctx, fmt.Sprintf("Parser '%s' does not support '%s', trying next: %v", name, filename, err))
		default:
			slog.WarnContext(ctx, fmt.Sprintf("Parser '%s' failed for '%s', trying next: %v", name, filename, err))
		}
	}
	return "", "", err
}

func runtimeError(format string, args ...any) error {
	return &pyerrors.Error{Class: "RuntimeError", Msg: fmt.Sprintf(format, args...)}
}

func unsupported(msg string) error {
	return &pyerrors.Error{Class: "UnsupportedFileTypeError", Msg: msg}
}
