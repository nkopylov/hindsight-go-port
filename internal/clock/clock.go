// Package clock is the only place that reads wall-clock time (14 §11). File reads the harness clock
// file, the one libfaketime gives Python and Postgres: "YYYY-MM-DD hh:mm:ss[.ffffff]", UTC.
package clock

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// EnvFile names the clock file a Go server reads when run under the harness.
const EnvFile = "HINDSIGHT_GO_CLOCK_FILE"

// Clock returns the current wall-clock instant.
type Clock interface {
	Now() time.Time
}

// Real is the system clock.
type Real struct{}

func (Real) Now() time.Time { return time.Now() }

// Fixed is a settable clock for tests.
type Fixed struct {
	mu sync.Mutex
	t  time.Time
}

func NewFixed(t time.Time) *Fixed { return &Fixed{t: t} }

func (f *Fixed) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.t
}

func (f *Fixed) Set(t time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.t = t
}

func (f *Fixed) Advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.t = f.t.Add(d)
}

// File follows the harness clock file. It re-reads the file whenever its mtime, size or identity
// changes, so a writer that replaces the file (WriteFile) is seen on the next Now.
type File struct {
	path string

	mu   sync.Mutex
	info os.FileInfo
	t    time.Time
}

// NewFile reads the clock file once so a missing or malformed file fails at startup.
func NewFile(path string) (*File, error) {
	f := &File{path: path}
	if _, err := f.Read(); err != nil {
		return nil, err
	}
	return f, nil
}

// FromEnv returns a File clock when EnvFile is set and Real otherwise.
func FromEnv() (Clock, error) {
	if p := os.Getenv(EnvFile); p != "" {
		return NewFile(p)
	}
	return Real{}, nil
}

// Now panics if the file becomes unreadable: a harness run cannot continue on a guessed time.
func (f *File) Now() time.Time {
	t, err := f.Read()
	if err != nil {
		panic(err)
	}
	return t
}

// Read returns the file's instant, re-parsing only when the file changed.
func (f *File) Read() (time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	info, err := os.Stat(f.path)
	if err != nil {
		return time.Time{}, fmt.Errorf("clock file: %w", err)
	}
	if f.info != nil && os.SameFile(f.info, info) && info.ModTime().Equal(f.info.ModTime()) && info.Size() == f.info.Size() {
		return f.t, nil
	}
	data, err := os.ReadFile(f.path)
	if err != nil {
		return time.Time{}, fmt.Errorf("clock file: %w", err)
	}
	t, err := Parse(string(data))
	if err != nil {
		return time.Time{}, fmt.Errorf("clock file %s: %w", f.path, err)
	}
	f.info, f.t = info, t
	return t, nil
}

const (
	layoutSeconds = "2006-01-02 15:04:05"
	layoutMicros  = "2006-01-02 15:04:05.000000"
)

// Parse reads the clock-file format; surrounding whitespace is ignored, the value is UTC.
func Parse(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	layout := layoutSeconds
	if strings.Contains(s, ".") {
		layout = layoutMicros
	}
	t, err := time.ParseInLocation(layout, s, time.UTC)
	if err != nil {
		return time.Time{}, fmt.Errorf("want %q or %q: %w", layoutSeconds, layoutMicros, err)
	}
	return t, nil
}

// Format renders t in UTC; microseconds appear only when non-zero (libfaketime parses both).
func Format(t time.Time) string {
	t = t.UTC()
	if t.Nanosecond() != 0 {
		return t.Truncate(time.Microsecond).Format(layoutMicros)
	}
	return t.Format(layoutSeconds)
}

// WriteFile replaces the clock file atomically, so readers never see a partial line.
func WriteFile(path string, t time.Time) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".clock-*")
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	buf.WriteString(Format(t))
	buf.WriteByte('\n')
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// MonoNow and Since measure durations on the monotonic clock; their values are never timestamps.
func MonoNow() time.Time { return time.Now() }

func Since(start time.Time) time.Duration { return time.Since(start) }
