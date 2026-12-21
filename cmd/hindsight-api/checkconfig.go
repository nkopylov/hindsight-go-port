package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/handlers"
	"github.com/nkopylov/hindsight-go-port/internal/llm/providers"
	"github.com/nkopylov/hindsight-go-port/internal/queue"
	"github.com/nkopylov/hindsight-go-port/internal/rerank"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// runCheckConfig loads the configuration the way startup does, without a database or a network
// call. With --env-file the environment is those files only, later files winning, as systemd's
// EnvironmentFile= lines do. With --working-dir a .env in that directory or above is an error:
// the Python server would read it, this one does not (DV-18).
func runCheckConfig(args, environ []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("hindsight-api check-config", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var files stringList
	fs.Var(&files, "env-file", "Environment file (KEY=VALUE lines), repeatable; replaces the process environment")
	wd := fs.String("working-dir", "", "Service working directory: fail if a .env is found there or above")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "check-config: unrecognized arguments: %v\n", fs.Args())
		return 2
	}
	if len(files) > 0 {
		environ = nil
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "check-config: %v\n", err)
				return 1
			}
			kv, err := parseEnvFile(b)
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "check-config: %s: %v\n", f, err)
				return 1
			}
			environ = append(environ, kv...)
		}
	}
	if err := checkEnviron(environ, stderr); err != nil {
		_, _ = fmt.Fprintf(stderr, "check-config: %v\n", err)
		return 1
	}
	if *wd != "" {
		path, names, err := findDotenv(*wd)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "check-config: %v\n", err)
			return 1
		}
		if path != "" {
			_, _ = fmt.Fprintf(stderr, "check-config: %s would override the environment of the Python server and is not read by this one; "+
				"move its keys into an EnvironmentFile=: %s\n", path, strings.Join(names, ", "))
			return 1
		}
	}
	_, _ = fmt.Fprintf(stdout, "check-config: ok (%d variables)\n", len(environ))
	return 0
}

func checkEnviron(environ []string, stderr io.Writer) error {
	cfg, err := loadConfig(environ)
	if err != nil {
		return err
	}
	if _, err := claimFilter(environ, &cfg.Static); err != nil {
		return err
	}
	if _, err := deferJitter(environ); err != nil {
		return err
	}
	if _, err := parseFlags(nil, cfg, stderr); err != nil {
		return err
	}
	if _, err := apikey.FromEnv(environ, cfg.Static.DatabaseSchema); err != nil {
		return err
	}
	if err := checkModels(cfg, nil); err != nil {
		return err
	}
	if _, err := embeddings.FromConfig(&cfg.Static, environ); err != nil {
		return err
	}
	if _, err := rerank.FromConfig(&cfg.Static, cfg.Bank.EnableReranking); err != nil {
		return err
	}
	if v := lastValue(environ, handlers.EnvServeMCP); cfg.Static.MCPEnabled && v != "" {
		if _, err := strconv.ParseBool(v); err != nil {
			return fmt.Errorf("%s=%q is not a boolean", handlers.EnvServeMCP, v)
		}
	}
	return nil
}

// checkModels refuses LLM and tokenizer settings that would stop the server, or fail its tasks, only after the
// schema was migrated. A worker with a narrowed claim (allow) leaves consolidation and refresh to the worker it
// shares the queue with (wireConsolidation).
func checkModels(cfg *config.Config, allow *queue.Allow) error {
	if _, _, _, err := providers.New(cfg, nil, clock.Real{}, nil); err != nil {
		return err
	}
	ops := []string{providers.Retain, providers.Reflect}
	if allow == nil {
		ops = append(ops, providers.Consolidation)
		if providers.RefreshOverride(&cfg.Static) {
			ops = append(ops, providers.MentalModelRefresh)
		}
	}
	for _, op := range ops {
		if _, _, _, err := providers.New(providers.ForOperation(cfg, op), nil, clock.Real{}, nil); err != nil {
			return fmt.Errorf("HINDSIGHT_API_%s_LLM_PROVIDER: %w", strings.ToUpper(op), err)
		}
	}
	if _, err := tokenizer.Get(cfg.Static.TokenizerEncoding); err != nil {
		return fmt.Errorf("HINDSIGHT_API_TOKENIZER_ENCODING: %w", err)
	}
	return nil
}

func lastValue(environ []string, key string) string {
	v := ""
	for _, kv := range environ {
		if k, val, ok := strings.Cut(kv, "="); ok && k == key {
			v = val
		}
	}
	return v
}

// parseEnvFile reads KEY=VALUE lines; '#' and ';' start comment lines, lines without '=' are
// skipped, and one pair of surrounding quotes is removed from a value.
func parseEnvFile(b []byte) ([]string, error) {
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		out = append(out, k+"="+v)
	}
	return out, sc.Err()
}

// findDotenv is the .env the Python server would load from cwd dir: the first one found walking
// up to the root, with the names it sets.
func findDotenv(dir string) (string, []string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", nil, err
	}
	for {
		p := filepath.Join(dir, ".env")
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			b, err := os.ReadFile(p)
			if err != nil {
				return p, nil, err
			}
			kv, err := parseEnvFile(b)
			if err != nil {
				return p, nil, err
			}
			names := make([]string, 0, len(kv))
			for _, e := range kv {
				k, _, _ := strings.Cut(e, "=")
				names = append(names, strings.TrimSpace(strings.TrimPrefix(k, "export ")))
			}
			return p, names, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", nil, nil
		}
		dir = parent
	}
}
