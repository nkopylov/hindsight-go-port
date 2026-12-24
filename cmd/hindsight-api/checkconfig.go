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
	"github.com/nkopylov/hindsight-go-port/internal/decision"
	"github.com/nkopylov/hindsight-go-port/internal/dotenv"
	"github.com/nkopylov/hindsight-go-port/internal/embeddings"
	"github.com/nkopylov/hindsight-go-port/internal/filestore"
	"github.com/nkopylov/hindsight-go-port/internal/httpapi/handlers"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/embed"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/kb"
	"github.com/nkopylov/hindsight-go-port/internal/knowledge/media"
	"github.com/nkopylov/hindsight-go-port/internal/llm/providers"
	"github.com/nkopylov/hindsight-go-port/internal/queue"
	"github.com/nkopylov/hindsight-go-port/internal/rerank"
	"github.com/nkopylov/hindsight-go-port/internal/tokenizer"
)

type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// runCheckConfig loads the configuration the way startup does, without a database or a network call.
func runCheckConfig(args, environ []string, stdout, stderr io.Writer) int {
	environ, code := serverEnviron("check-config", args, environ, stderr)
	if code != 0 || environ == nil {
		return code
	}
	if err := errors.Join(checkEnviron(environ, stderr)...); err != nil {
		_, _ = fmt.Fprintf(stderr, "check-config: %v\n", err)
		return 1
	}
	for _, w := range ignoredSettings(environ) {
		_, _ = fmt.Fprintf(stderr, "check-config: warning: %s\n", w)
	}
	// The default embedder is not available either: only one that was chosen is worth a warning.
	if cfg, err := loadConfig(environ); err == nil && cfg.Static.EnableKB && lastValue(environ, "HINDSIGHT_API_KB_EMBEDDINGS_PROVIDER") != "" {
		if err := embed.Check(&cfg.Static, environ); err != nil {
			_, _ = fmt.Fprintf(stderr, "check-config: warning: %v\n", err)
		} else if e, err := embed.New(&cfg.Static, environ, nil); err == nil && (e.Modalities()[kb.Audio] || e.Modalities()[kb.Video]) && !media.HasFFmpeg() {
			_, _ = fmt.Fprintln(stderr, "check-config: warning: knowledge banks refuse audio and video files: ffmpeg and ffprobe are not on the PATH of this machine")
		}
	}
	_, _ = fmt.Fprintf(stdout, "check-config: ok (%d variables)\n", len(environ))
	return 0
}

// ignoredSettings are the warnings about settings in environ, which the server accepts, without an effect here.
func ignoredSettings(environ []string) []string {
	out := config.Ignored(environ)
	if cfg, err := loadConfig(environ); err == nil {
		files, _ := filestore.Check(&cfg.Static, environ)
		out = append(out, files...)
	}
	return out
}

// serverEnviron is the environment the server would run with: environ with the .env of the working directory or above
// it. With --env-file the environment is those files only, later files winning, as systemd's EnvironmentFile= lines do,
// and a .env counts only with --working-dir. It is nil when there is nothing left to do but return the exit code.
func serverEnviron(cmd string, args, environ []string, stderr io.Writer) ([]string, int) {
	fs := flag.NewFlagSet("hindsight-api "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	var files stringList
	fs.Var(&files, "env-file", "Environment file (KEY=VALUE lines), repeatable; replaces the process environment")
	wd := fs.String("working-dir", "", "Working directory of the server: its .env, there or in a directory above, overrides the environment")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, 0
		}
		return nil, 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "%s: unrecognized arguments: %v\n", cmd, fs.Args())
		return nil, 2
	}
	if len(files) > 0 {
		environ = nil
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "%s: %v\n", cmd, err)
				return nil, 1
			}
			kv, err := parseEnvFile(b)
			if err != nil {
				_, _ = fmt.Fprintf(stderr, "%s: %s: %v\n", cmd, f, err)
				return nil, 1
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
			_, _ = fmt.Fprintf(stderr, "%s: %v\n", cmd, err)
			return nil, 1
		}
		if f != nil {
			_, _ = fmt.Fprintf(stderr, "%s: the server reads %s\n", cmd, f)
		}
	}
	if environ == nil {
		environ = []string{}
	}
	return environ, 0
}

// checkEnviron returns every setting the server would refuse; only what stops the parsing hides the rest.
func checkEnviron(environ []string, stderr io.Writer) (errs []error) {
	cfg, err := loadConfig(environ)
	if err != nil {
		return []error{err}
	}
	add := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	_, err = claimFilter(environ, &cfg.Static)
	add(err)
	_, err = deferJitter(environ)
	add(err)
	_, err = parseFlags(nil, environ, cfg, stderr)
	add(err)
	_, err = apikey.FromEnv(environ, cfg.Static.DatabaseSchema)
	add(err)
	errs = append(errs, checkModels(cfg, nil)...)
	_, err = filestore.Check(&cfg.Static, environ)
	add(err)
	_, err = embeddings.FromConfig(&cfg.Static, environ)
	add(err)
	dm, err := decision.FromConfig(&cfg.Static)
	add(err)
	_, err = rerank.ForRecall(&cfg.Static, cfg.Bank.EnableReranking, dm.Recall)
	add(err)
	if v := lastValue(environ, handlers.EnvServeMCP); cfg.Static.MCPEnabled && v != "" {
		if _, err := strconv.ParseBool(v); err != nil {
			add(fmt.Errorf("%s=%q is not a boolean", handlers.EnvServeMCP, v))
		}
	}
	return errs
}

// checkModels refuses LLM and tokenizer settings that would stop the server, or fail its tasks, only after the
// schema was migrated. A worker with a narrowed claim (allow) leaves consolidation and refresh to the worker it
// shares the queue with (wireConsolidation).
func checkModels(cfg *config.Config, allow *queue.Allow) (errs []error) {
	if _, _, _, err := providers.New(cfg, nil, clock.Real{}, nil); err != nil {
		errs = append(errs, err)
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
			if err = fmt.Errorf("HINDSIGHT_API_%s_LLM_PROVIDER: %w", strings.ToUpper(op), err); !slices.ContainsFunc(errs, func(e error) bool {
				return strings.HasSuffix(err.Error(), ": "+e.Error())
			}) {
				errs = append(errs, err)
			}
		}
	}
	for _, op := range append([]string{providers.Default}, ops...) {
		if err := providers.CheckChain(cfg, op); err != nil && !slices.ContainsFunc(errs, func(e error) bool { return e.Error() == err.Error() }) {
			errs = append(errs, err)
		}
	}
	if err := providers.CheckRoutes(cfg); err != nil {
		errs = append(errs, err)
	}
	if s := &cfg.Static; len(errs) == 0 && s.RetainBatchEnabled && !s.SkipLLMVerification && s.LLMProvider != "none" {
		retain, err := providers.LLM(cfg, providers.Retain, clock.Real{}, nil)
		if err == nil {
			err = retain.CheckBatch()
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	if _, err := tokenizer.Get(cfg.Static.TokenizerEncoding); err != nil {
		errs = append(errs, fmt.Errorf("HINDSIGHT_API_TOKENIZER_ENCODING: %w", err))
	}
	return errs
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
