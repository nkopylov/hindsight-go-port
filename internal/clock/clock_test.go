package clock

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

var t0 = time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)

func TestParseFormat(t *testing.T) {
	cases := []struct {
		in   string
		want time.Time
	}{
		{"2026-03-01 09:00:00", t0},
		{"2026-03-01 09:00:00\n", t0},
		{"  2026-03-01 09:00:00.250000 ", t0.Add(250 * time.Millisecond)},
	}
	for _, c := range cases {
		got, err := Parse(c.in)
		if err != nil || !got.Equal(c.want) || got.Location() != time.UTC {
			t.Errorf("Parse(%q) = %v, %v; want %v UTC", c.in, got, err, c.want)
		}
	}
	for _, bad := range []string{"", "2026-03-01T09:00:00Z", "@2026-03-01 09:00:00", "2026-03-01 09:00"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%q) accepted", bad)
		}
	}
	if got := Format(t0); got != "2026-03-01 09:00:00" {
		t.Errorf("Format = %q", got)
	}
	if got := Format(t0.Add(1500 * time.Microsecond).In(time.FixedZone("x", 3600))); got != "2026-03-01 09:00:00.001500" {
		t.Errorf("Format = %q", got)
	}
}

func TestFixed(t *testing.T) {
	f := NewFixed(t0)
	f.Advance(24 * time.Hour)
	if !f.Now().Equal(t0.Add(24 * time.Hour)) {
		t.Fatal(f.Now())
	}
	f.Set(t0)
	if !f.Now().Equal(t0) {
		t.Fatal(f.Now())
	}
}

func TestFileFollowsRewrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "clock.txt")
	if err := WriteFile(path, t0); err != nil {
		t.Fatal(err)
	}
	f, err := NewFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !f.Now().Equal(t0) {
		t.Fatalf("got %v", f.Now())
	}
	for i := 1; i <= 50; i++ {
		want := t0.Add(time.Duration(i) * time.Second)
		if err := WriteFile(path, want); err != nil {
			t.Fatal(err)
		}
		if got := f.Now(); !got.Equal(want) {
			t.Fatalf("step %d: got %v want %v", i, got, want)
		}
	}
	data, _ := os.ReadFile(path)
	if string(data) != "2026-03-01 09:00:50\n" {
		t.Fatalf("file %q", data)
	}
}

func TestFileErrors(t *testing.T) {
	dir := t.TempDir()
	if _, err := NewFile(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("missing file accepted")
	}
	bad := filepath.Join(dir, "bad")
	if err := os.WriteFile(bad, []byte("tomorrow\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFile(bad); err == nil {
		t.Fatal("malformed file accepted")
	}
}

func TestFromEnv(t *testing.T) {
	t.Setenv(EnvFile, "")
	if c, err := FromEnv(); err != nil {
		t.Fatal(err)
	} else if _, ok := c.(Real); !ok {
		t.Fatalf("got %T", c)
	}
	path := filepath.Join(t.TempDir(), "clock.txt")
	if err := WriteFile(path, t0); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvFile, path)
	c, err := FromEnv()
	if err != nil || !c.Now().Equal(t0) {
		t.Fatalf("FromEnv: %v %v", c, err)
	}
}
