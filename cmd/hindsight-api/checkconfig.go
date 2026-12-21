package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/dotenv"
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
// call: with the .env of the working directory or above it. With --env-file the environment is those files only,
// later files winning, as systemd's EnvironmentFile= lines do, and a .env counts only with --working-dir.
func runCheckConfig(args, environ []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("hindsight-api check-config", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var files stringList
	fs.Var(&files, "env-file", "Environment file (KEY=VALUE lines), repeatable; replaces the process environment")
	wd := fs.String("working-dir", "", "Working directory of the server: its .env, there or in a directory above, overrides the environment")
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
	if *wd == "" && len(files) == 0 {
		*wd = "."
	}
	if *wd != "" {
		var f *dotenv.File
		var err error
		if environ, f, err = dotenv.Apply(*wd, environ); err != nil {
			_, _ = fmt.Fprintf(stderr, "check-config: %v\n", err)
			return 1
		}
		if f != nil {
			_, _ = fmt.Fprintf(stderr, "check-config: the server reads %s\n", f)
		}
	}
	if err := checkEnviron(environ, stderr); err != nil {
		_, _ = fmt.Fprintf(stderr, "check-config: %v\n", err)
		return 1
	}
	for _, w := range config.Ignored(environ) {
		_, _ = fmt.Fprintf(stderr, "check-config: warning: %s\n", w)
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
	if _, err := parseFlags(nil, environ, cfg, stderr); err != nil {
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
	v, _ := lookup(environ, key)
	return v
}

func lookup(environ []string, key string) (string, bool) {
	for _, kv := range slices.Backward(environ) {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			return v, true
		}
	}
	return "", false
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
