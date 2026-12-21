package dotenv

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestApply(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wd := filepath.Join(root, "srv", "app")
	write(t, filepath.Join(root, ".env"), "FAR=1\n")
	write(t, filepath.Join(root, "srv", ".env"), strings.Join([]string{
		"\ufeff# comment", "export A=new", "B = 'it\\'s' # c", `C="x\ny ${A} ${NONE:-d}"`, "SAME=s", "D=a#b #c", "EMPTY=",
		"bare", "not a pair", "E=${OLD}", "M=\"two", "lines\"", "",
	}, "\r\n"))
	if err := os.MkdirAll(filepath.Join(wd, ".env"), 0o755); err != nil { // a directory is not a .env
		t.Fatal(err)
	}
	got, f, err := Apply(wd, []string{"A=old", "OLD=o", "SAME=s", "KEEP=k"})
	if err != nil {
		t.Fatal(err)
	}
	want := "OLD=o|KEEP=k|A=new|B=it's|C=x\ny new d|SAME=s|D=a#b|EMPTY=|E=o|M=two\nlines"
	if s := strings.Join(got, "|"); s != want {
		t.Errorf("got  %q\nwant %q", s, want)
	}
	if f.Path != filepath.Join(root, "srv", ".env") || strings.Join(f.Overrides, ",") != "A" || len(f.BadLines) != 1 || f.BadLines[0] != 9 {
		t.Errorf("file: %+v", f)
	}
	if s := f.String(); strings.Contains(s, "new") || !strings.Contains(s, "replaces these values of the environment: A") {
		t.Errorf("String: %s", s)
	}
	env := []string{"A=old", "PYTHON_DOTENV_DISABLED=True"}
	if got, f, err := Apply(wd, env); err != nil || f != nil || len(got) != 2 {
		t.Errorf("disabled: %v %v %v", got, f, err)
	}
	write(t, filepath.Join(root, "srv", ".env"), "A=\xff\n")
	if _, _, err := Apply(wd, nil); err == nil {
		t.Error("not UTF-8: no error")
	}
}
