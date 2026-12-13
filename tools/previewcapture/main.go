// Command previewcapture records the reference's POST /prompts/preview answers for a matrix of
// bank configurations into testdata/golden/preview/<variant>/NNN-<case>.json, the early prompt
// gate of phases 2, 4 and 5. It runs under a python,python pair: every case is captured on both
// sides, and the two captures must be byte-equal. -check compares with the files on disk instead
// of writing them. The retain event date and the reflect current time in the prompts are the
// pair's frozen harness clock (T0, 2026-03-01 09:00:00 UTC). scripts/gate/previewcapture.sh runs
// every variant.
//
//	go run ./cmd/hsrun pair --profile p1-ref --server python,python [--set K=V ...] -- \
//	    go run ./tools/previewcapture [-variant base] [-check]
//
// -operation X checks the port instead: under a python,go pair only side B is captured, and the
// cases of operation X (and the banks they need) are compared with the files on disk.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Step is one setup request, sent before the bank's previews.
type Step struct {
	Method string          `json:"method"`
	Path   string          `json:"path"` // relative to /v1/default/banks/<bank>
	JSON   json.RawMessage `json:"json,omitempty"`
}

// Case is one recorded preview with the setup that produced it.
type Case struct {
	Name     string          `json:"name"`
	Bank     string          `json:"bank"`
	Setup    []Step          `json:"setup"`
	Request  json.RawMessage `json:"request"`
	Status   int             `json:"status"`
	Response json.RawMessage `json:"response"`
}

func main() {
	out := flag.String("out", "testdata/golden/preview", "golden directory")
	variant := flag.String("variant", "base", "subdirectory: the server env this run was started with")
	check := flag.Bool("check", false, "compare with the golden files instead of writing them")
	operation := flag.String("operation", "", "check side B's answers for this operation against the files on disk")
	flag.Parse()
	var err error
	if *operation != "" {
		err = checkOperation(filepath.Join(*out, *variant), *operation)
	} else {
		err = run(filepath.Join(*out, *variant), *check)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "previewcapture:", err)
		os.Exit(1)
	}
}

func run(dir string, check bool) error {
	if os.Getenv("HSRUN_A_KIND") != "python" || os.Getenv("HSRUN_B_KIND") != "python" {
		return errors.New("run under hsrun pair --server python,python")
	}
	ctx := context.Background()
	client := &http.Client{Timeout: 2 * time.Minute}
	a, err := capture(ctx, client, os.Getenv("HSRUN_A_URL"))
	if err != nil {
		return fmt.Errorf("side A: %w", err)
	}
	b, err := capture(ctx, client, os.Getenv("HSRUN_B_URL"))
	if err != nil {
		return fmt.Errorf("side B: %w", err)
	}
	for i := range a {
		if !bytes.Equal(a[i], b[i]) {
			return fmt.Errorf("case %s differs between the two reference servers", fileName(i, matrix()[i].Name))
		}
	}
	if check {
		return compare(dir, a)
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for i, data := range a {
		if err := os.WriteFile(filepath.Join(dir, fileName(i, matrix()[i].Name)), data, 0o644); err != nil {
			return err
		}
	}
	fmt.Printf("previewcapture: %d cases, both servers equal -> %s\n", len(a), dir)
	return nil
}

// checkOperation captures side B's answers for the cases of one operation and compares them with
// the files on disk.
func checkOperation(dir, operation string) error {
	keep := func(c Case) bool {
		var r struct {
			Operation string `json:"operation"`
		}
		return json.Unmarshal(c.Request, &r) == nil && r.Operation == operation
	}
	got, err := captureCases(context.Background(), &http.Client{Timeout: 2 * time.Minute}, os.Getenv("HSRUN_B_URL"), keep, true)
	if err != nil {
		return fmt.Errorf("side B: %w", err)
	}
	var bad []string
	n := 0
	for i, c := range matrix() {
		data, ok := got[i]
		if !ok {
			continue
		}
		n++
		name := fileName(i, c.Name)
		old, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !bytes.Equal(old, data) {
			bad = append(bad, name)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%d of %d %s cases differ from %s: %s", len(bad), n, operation, dir, strings.Join(bad, ", "))
	}
	fmt.Printf("previewcapture: %d %s cases equal to %s\n", n, operation, dir)
	return nil
}

func compare(dir string, got [][]byte) error {
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return err
	}
	if len(files) != len(got) {
		return fmt.Errorf("%s holds %d files, the matrix has %d cases", dir, len(files), len(got))
	}
	var bad []string
	for i, data := range got {
		name := fileName(i, matrix()[i].Name)
		old, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !bytes.Equal(old, data) {
			bad = append(bad, name)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%d of %d cases differ from %s: %s", len(bad), len(got), dir, strings.Join(bad, ", "))
	}
	fmt.Printf("previewcapture: %d cases equal to %s\n", len(got), dir)
	return nil
}

func fileName(i int, name string) string { return fmt.Sprintf("%03d-%s.json", i, name) }

// capture runs the whole matrix against one server and returns each case file's bytes.
func capture(ctx context.Context, client *http.Client, base string) ([][]byte, error) {
	byIndex, err := captureCases(ctx, client, base, func(Case) bool { return true }, false)
	if err != nil {
		return nil, err
	}
	files := make([][]byte, len(byIndex))
	for i := range files {
		files[i] = byIndex[i]
	}
	return files, nil
}

// captureCases runs the cases keep selects, with the setup of their banks, and returns each case
// file's bytes by matrix index; with skipUnported a setup step the server answers 501 is skipped.
func captureCases(ctx context.Context, client *http.Client, base string, keep func(Case) bool, skipUnported bool) (map[int][]byte, error) {
	if base == "" {
		return nil, errors.New("no server URL")
	}
	done := map[string]bool{}
	files := map[int][]byte{}
	for i, c := range matrix() {
		if !keep(c) {
			continue
		}
		if !done[c.Bank] {
			done[c.Bank] = true
			for _, s := range c.Setup {
				status, body, err := send(ctx, client, s.Method, base+bankPath(c.Bank)+s.Path, s.JSON)
				if err != nil {
					return nil, err
				}
				if status/100 != 2 && (!skipUnported || status != http.StatusNotImplemented) {
					return nil, fmt.Errorf("%s setup %s %s: %d %s", c.Name, s.Method, s.Path, status, body)
				}
			}
		}
		status, body, err := send(ctx, client, http.MethodPost, base+bankPath(c.Bank)+"/prompts/preview", c.Request)
		if err != nil {
			return nil, err
		}
		c.Status, c.Response = status, asJSON(body)
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", " ")
		if err := enc.Encode(c); err != nil {
			return nil, fmt.Errorf("%s: %w", c.Name, err)
		}
		files[i] = buf.Bytes()
	}
	return files, nil
}

func bankPath(bank string) string { return "/v1/default/banks/" + url.PathEscape(bank) }

func send(ctx context.Context, client *http.Client, method, target string, body json.RawMessage) (int, []byte, error) {
	var rd io.Reader = http.NoBody
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, b, err
}

// asJSON keeps a JSON body as is and stores any other body as a JSON string.
func asJSON(body []byte) json.RawMessage {
	if json.Valid(body) {
		return json.RawMessage(body)
	}
	return json.RawMessage(mustJSON(string(body)))
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
