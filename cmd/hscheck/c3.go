package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/nkopylov/hindsight-go-port/internal/harness/jcs"
)

// C3 (13 §5.1, 17 F1, D3): the openapi.json the reference serves with the prod FastAPI 0.165.0
// against the committed hindsight-docs/static/openapi.json, both through JCS (semantic) and with
// key order kept (json.Indent of each; what a byte-serving Go would have to reproduce).

type c3Compare struct {
	Committed    string `json:"committed"`
	SemanticSame bool   `json:"semantic_equal"`  // JCS bytes equal
	OrderSame    bool   `json:"key_order_equal"` // json.Indent forms equal
	DiffFile     string `json:"diff_file,omitempty"`
	DiffLines    int    `json:"diff_lines,omitempty"`
}

type c3Details struct {
	Profile      string       `json:"profile"`
	ServedBytes  int          `json:"served_bytes"`
	ServedSHA256 string       `json:"served_jcs_sha256"`
	Compare      []*c3Compare `json:"compare"`
}

func c3(ctx context.Context, e *env) (*result, error) {
	l, err := startLive(ctx, e, "exact-mock", nil, "")
	if err != nil {
		return nil, err
	}
	x, err := l.must2xx(ctx, http.MethodGet, "/openapi.json", "")
	l.close()
	if err != nil {
		return nil, err
	}
	served := []byte(x.Body)
	sj, err := jcs.Canonicalize(served)
	if err != nil {
		return nil, err
	}
	d := c3Details{Profile: "exact-mock", ServedBytes: len(served), ServedSHA256: sha256hex(sj)}
	if err := os.WriteFile(filepath.Join(e.runDir, "served.json"), served, 0o644); err != nil {
		return nil, err
	}

	tagFile, err := exec.CommandContext(ctx, "git", "-C", filepath.Join(e.root, "reference"), "show",
		"v1.3.0:hindsight-docs/static/openapi.json").Output()
	if err != nil {
		return nil, fmt.Errorf("git show v1.3.0 openapi.json: %w", err)
	}
	if err := os.WriteFile(filepath.Join(e.runDir, "committed-v1.3.0.json"), tagFile, 0o644); err != nil {
		return nil, err
	}
	headFile, err := os.ReadFile(filepath.Join(e.root, "reference", "hindsight-docs", "static", "openapi.json"))
	if err != nil {
		return nil, err
	}
	outDir := filepath.Join(e.root, "testdata", "openapi")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	for _, c := range []struct {
		name, label, diff string
		data              []byte
	}{
		{"v1.3.0", "reference@v1.3.0:hindsight-docs/static/openapi.json", "served-vs-committed.diff", tagFile},
		{"47831d5", "reference/hindsight-docs/static/openapi.json (submodule 47831d5)", "served-vs-committed-47831d5.diff", headFile},
	} {
		cmp := &c3Compare{Committed: c.label}
		cj, err := jcs.Canonicalize(c.data)
		if err != nil {
			return nil, err
		}
		cmp.SemanticSame = bytes.Equal(sj, cj)
		si, ci, err := indentBoth(served, c.data)
		if err != nil {
			return nil, err
		}
		cmp.OrderSame = bytes.Equal(si, ci)
		path := filepath.Join(outDir, c.diff)
		_ = os.Remove(path)
		if !cmp.SemanticSame || !cmp.OrderSame {
			a, b := ci, si
			if !cmp.SemanticSame {
				// key order aside: diff the JCS forms, indented
				if a, b, err = indentBoth(cj, sj); err != nil {
					return nil, err
				}
			}
			diff, err := unifiedDiff(e.runDir, c.label, a, "GET /openapi.json (1.3.0 wheel, FastAPI 0.165.0)", b)
			if err != nil {
				return nil, err
			}
			if err := os.WriteFile(path, diff, 0o644); err != nil {
				return nil, err
			}
			cmp.DiffFile, _ = filepath.Rel(e.root, path)
			cmp.DiffLines = bytes.Count(diff, []byte("\n"))
		}
		d.Compare = append(d.Compare, cmp)
	}
	tag := d.Compare[0]
	ok := tag.SemanticSame && tag.OrderSame
	sum := fmt.Sprintf("served vs v1.3.0 committed: semantic equal %t, key order equal %t; vs 47831d5: semantic equal %t, key order equal %t",
		tag.SemanticSame, tag.OrderSame, d.Compare[1].SemanticSame, d.Compare[1].OrderSame)
	return &result{Expected: ok, Summary: sum, Details: d}, nil
}

func indentBoth(a, b []byte) ([]byte, []byte, error) {
	var x, y bytes.Buffer
	if err := json.Indent(&x, a, "", "  "); err != nil {
		return nil, nil, err
	}
	if err := json.Indent(&y, b, "", "  "); err != nil {
		return nil, nil, err
	}
	return append(x.Bytes(), '\n'), append(y.Bytes(), '\n'), nil
}

// unifiedDiff runs diff -u on two temporary files in dir.
func unifiedDiff(dir, labelA string, a []byte, labelB string, b []byte) ([]byte, error) {
	fa, fb := filepath.Join(dir, "diff-a.json"), filepath.Join(dir, "diff-b.json")
	if err := os.WriteFile(fa, a, 0o644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(fb, b, 0o644); err != nil {
		return nil, err
	}
	out, err := exec.Command("diff", "-u", "--label", labelA, "--label", labelB, fa, fb).Output()
	if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
		err = nil
	}
	return out, err
}
