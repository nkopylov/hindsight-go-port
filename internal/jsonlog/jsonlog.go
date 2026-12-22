// Package jsonlog writes log records as the reference's JSON lines (HINDSIGHT_API_LOG_FORMAT=json).
package jsonlog

import (
	"context"
	"io"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/nkopylov/hindsight-go-port/internal/db/fq"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Handler is a slog.Handler; attributes go into the message as " key=value".
type Handler struct {
	w      io.Writer
	mu     *sync.Mutex
	level  slog.Level
	fields []string
	attrs  string
	group  string
}

// New writes records of level and above to w with only the named fields, or with all when there are none.
func New(w io.Writer, level slog.Level, fields []string) *Handler {
	return &Handler{w: w, mu: &sync.Mutex{}, level: level, fields: fields}
}

func (h *Handler) Enabled(_ context.Context, l slog.Level) bool { return l >= h.level }

func (h *Handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	c := *h
	for _, a := range attrs {
		c.attrs += h.text(a)
	}
	return &c
}

func (h *Handler) WithGroup(name string) slog.Handler {
	c := *h
	c.group += name + "."
	return &c
}

func (h *Handler) text(a slog.Attr) string {
	return " " + h.group + a.Key + "=" + a.Value.Resolve().String()
}

func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	msg := r.Message + h.attrs
	r.Attrs(func(a slog.Attr) bool {
		msg += h.text(a)
		return true
	})
	entry := pyjson.NewOrderedMap()
	set := func(k, v string) {
		if len(h.fields) == 0 || slices.Contains(h.fields, k) {
			entry.Set(k, strings.ToValidUTF8(v, "\uFFFD"))
		}
	}
	set("severity", severity(r.Level))
	set("message", msg)
	set("timestamp", pyfmt.Isoformat(r.Time.UTC()))
	set("logger", loggerName(r.PC))
	if tenant := fq.CurrentSchema(ctx); tenant != "" {
		set("tenant", tenant)
	}
	line, err := pyjson.Dumps(entry, pyjson.Options{EnsureASCII: true})
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	_, err = io.WriteString(h.w, line+"\n")
	return err
}

func severity(l slog.Level) string {
	switch {
	case l < slog.LevelInfo:
		return "DEBUG"
	case l < slog.LevelWarn:
		return "INFO"
	case l < slog.LevelError:
		return "WARNING"
	case l < slog.LevelError+4:
		return "ERROR"
	}
	return "CRITICAL"
}

const module = "github.com/nkopylov/hindsight-go-port/"

// loggerName is hindsight_api and the package that logged; a line of the standard log package has no
// caller and is the root logger's.
func loggerName(pc uintptr) string {
	if pc == 0 {
		return "root"
	}
	f, _ := runtime.CallersFrames([]uintptr{pc}).Next()
	slash := strings.LastIndexByte(f.Function, '/') + 1
	pkg, _, _ := strings.Cut(f.Function[slash:], ".")
	path := f.Function[:slash] + pkg
	if own, ok := strings.CutPrefix(path, module+"internal/"); ok {
		return "hindsight_api." + strings.ReplaceAll(own, "/", ".")
	}
	if pkg == "main" {
		return "hindsight_api.main"
	}
	return strings.ReplaceAll(path, "/", ".")
}
