package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/harness/pgctl"
	"github.com/nkopylov/hindsight-go-port/internal/harness/proc"
)

// C6 (12 reembed GUC, 14 §7.1, 17 §3.9): embedding_model_id() and the hindsight.embedding_model
// value the server's connections carry, for the harness provider (openai + base URL, H-1) and the
// prod provider (openrouter). Expected: the same value, so H-1 does not change the GUC.

// c6OpenRouter turns exact-mock's embeddings into prod's (17 §1); the key falls back to LLM_API_KEY.
var c6OpenRouter = map[string]string{
	"HINDSIGHT_API_EMBEDDINGS_PROVIDER":         "openrouter",
	"HINDSIGHT_API_EMBEDDINGS_OPENROUTER_MODEL": "openai/text-embedding-3-small",
	"HINDSIGHT_API_EMBEDDINGS_OPENAI_MODEL":     "",
	"HINDSIGHT_API_EMBEDDINGS_OPENAI_BASE_URL":  "",
	"HINDSIGHT_API_EMBEDDINGS_OPENAI_API_KEY":   "",
}

type c6Variant struct {
	Name string `json:"name"`
	// In-process: create_embeddings_from_env() + initialize() with the startup probe (c6_embedding_model.py).
	InProcess json.RawMessage `json:"in_process"`
	// Live server: values of set_config('hindsight.embedding_model', …) in the Postgres log.
	ServerGUC []string          `json:"server_guc"`
	ServerEnv map[string]string `json:"server_env_overrides,omitempty"`
}

type c6Details struct {
	Profile  string       `json:"profile"`
	Variants []*c6Variant `json:"variants"`
}

func c6(ctx context.Context, e *env) (*result, error) {
	l, err := startLive(ctx, e, "exact-mock", nil, "log_statement = 'all'\n")
	if err != nil {
		return nil, err
	}
	defer l.close()
	logPath := filepath.Join(e.runDir, "postgres.log")
	d := c6Details{Profile: "exact-mock"}

	// The live openrouter server must not reach openrouter.ai: the dimension is given (no probe),
	// no request embeds anything, and HTTPS goes to a dead proxy should anything try.
	live := map[string]string{"HINDSIGHT_API_EMBEDDINGS_OPENAI_DIMENSIONS": "1536", "HTTPS_PROXY": "http://127.0.0.1:9"}
	for k, v := range c6OpenRouter {
		live[k] = v
	}
	for i, v := range []struct {
		name               string
		inProcess, serverO map[string]string
	}{
		{"openai+base_url (harness, H-1)", nil, nil},
		{"openrouter (prod)", c6OpenRouter, live},
	} {
		cv := &c6Variant{Name: v.name, ServerEnv: v.serverO}
		if cv.InProcess, err = refHelper(ctx, e, l, "exact-mock", v.inProcess, "c6_embedding_model.py", l.cap.URL+"/v1"); err != nil {
			return nil, fmt.Errorf("%s: %w", v.name, err)
		}
		if i > 0 {
			from := fileSize(logPath)
			if err := l.restart(ctx, "python-openrouter", "exact-mock", v.serverO); err != nil {
				return nil, fmt.Errorf("%s: %w", v.name, err)
			}
			if cv.ServerGUC, err = c6Bank(ctx, l, logPath, from); err != nil {
				return nil, err
			}
		} else if cv.ServerGUC, err = c6Bank(ctx, l, logPath, 0); err != nil {
			return nil, err
		}
		d.Variants = append(d.Variants, cv)
	}

	ids := map[string]bool{}
	ok := true
	for _, v := range d.Variants {
		var ip struct {
			ID string `json:"embedding_model_id"`
		}
		if err := json.Unmarshal(v.InProcess, &ip); err != nil {
			return nil, err
		}
		ids[ip.ID] = true
		ok = ok && len(v.ServerGUC) == 1
		for _, g := range v.ServerGUC {
			ids[g] = true
		}
	}
	ok = ok && len(ids) == 1
	keys := make([]string, 0, len(ids))
	for k := range ids {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	sum := fmt.Sprintf("embedding_model_id / hindsight.embedding_model over both providers (in-process and live): %s", strings.Join(keys, ", "))
	return &result{Expected: ok, Summary: sum, Details: d}, nil
}

// c6Bank makes the server use a pool connection and returns the distinct embedding-model GUC values
// sent since byte offset from of the log.
func c6Bank(ctx context.Context, l *live, logPath string, from int64) ([]string, error) {
	if _, err := l.must2xx(ctx, http.MethodPut, "/v1/default/banks/c6", `{}`); err != nil {
		return nil, err
	}
	if _, err := l.must2xx(ctx, http.MethodGet, "/v1/default/banks/c6/config", ""); err != nil {
		return nil, err
	}
	recs, err := readLog(logPath, from)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for i, r := range recs {
		s, ok := statement(r)
		if !ok || !strings.HasPrefix(strings.TrimSpace(s), "SELECT set_config(") {
			continue
		}
		for j := i + 1; j < len(recs) && recs[j].PID == r.PID; j++ {
			if recs[j].Level == "DETAIL" {
				p := params(recs[j])
				for _, c := range setConfigCall.FindAllStringSubmatch(s, -1) {
					if p["$"+c[1]] == "hindsight.embedding_model" {
						seen[p["$"+c[2]]] = true
					}
				}
				break
			}
			if recs[j].Level == "LOG" {
				break
			}
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	slices.Sort(out)
	return out, nil
}

// refHelper runs harness/checks/<script> with the reference interpreter under the server env of
// profile (expanded for l) with overrides, and returns the last line of its output.
func refHelper(ctx context.Context, e *env, l *live, profile string, overrides map[string]string, script string, args ...string) (json.RawMessage, error) {
	prof, err := proc.LoadProfile(filepath.Join(e.root, "harness", "profiles"), profile)
	if err != nil {
		return nil, err
	}
	port, err := pgctl.FreePort()
	if err != nil {
		return nil, err
	}
	vals, err := prof.Expand(map[string]string{
		"HSRUN_PORT": strconv.Itoa(port), "HSRUN_DATABASE_URL": l.pg.DatabaseURL(), "HSRUN_PROXY_URL": l.cap.URL,
		"HSRUN_FLASHRANK_CACHE": filepath.Join(e.root, "runs", "cache", "flashrank"),
	})
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, e.refPy, append([]string{"-I", filepath.Join(e.root, "harness", "checks", script)}, args...)...)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, applyOverrides(vals, overrides)...)
	cmd.Dir = e.runDir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %s", script, err, stderr.String())
	}
	lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	return lines[len(lines)-1], nil
}
