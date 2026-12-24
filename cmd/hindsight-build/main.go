// Command hindsight-build builds the server with plugins of one's own compiled in:
//
//	hindsight-build --with github.com/mycompany/hs-auth@v1.2.0 --with ../my-plugin
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
)

const module = "github.com/nkopylov/hindsight-go-port"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprintf(os.Stderr, "hindsight-build: %v\n", err)
			os.Exit(1)
		}
	}
}

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(v string) error { *l = append(*l, v); return nil }

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("hindsight-build", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var with list
	fs.Var(&with, "with", "a plugin: a package `path[@version]`, or a directory with a go.mod; repeat for several")
	server := fs.String("server", "", "the server's `version` (default: that of hindsight-build), or a directory with its source")
	out := fs.String("o", ".", "the `directory` for hindsight-api and hindsight-admin")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q; name plugins with --with", fs.Arg(0))
	}
	if *server == "" {
		*server = "latest"
		if b, ok := debug.ReadBuildInfo(); ok && strings.HasPrefix(b.Main.Version, "v") && !strings.Contains(b.Main.Version, "+dirty") {
			*server = b.Main.Version
		}
	}
	outDir, err := filepath.Abs(*out)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "hindsight-build-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	b := &builder{ctx: ctx, dir: dir, stderr: stderr}
	if err := b.run("mod", "init", "hindsight-custom"); err != nil {
		return err
	}
	imports, err := b.require(*server, with)
	if err != nil {
		return err
	}
	for name, call := range map[string]string{"hindsight-api": "Main", "hindsight-admin": "AdminMain"} {
		src := "package main\n\nimport (\n\t\"" + module + "/server\"\n"
		for _, p := range imports {
			src += "\t_ \"" + p + "\"\n"
		}
		src += ")\n\nfunc main() { server." + call + "() }\n"
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, name, "main.go"), []byte(src), 0o644); err != nil {
			return err
		}
	}
	if err := b.run("mod", "tidy"); err != nil {
		return err
	}
	version, err := b.output("list", "-m", "-f", "{{.Version}}", module)
	if err != nil {
		return err
	}
	flags := "-s -w"
	if v := strings.TrimPrefix(version, "v"); v != "" && !strings.HasPrefix(v, "0.0.0") {
		flags += " -X " + module + "/internal/version.Build=" + v + "+plugins"
	}
	if err := b.run("build", "-trimpath", "-ldflags", flags, "-o", outDir+string(filepath.Separator), "./hindsight-api", "./hindsight-admin"); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "Built %s and hindsight-admin with %d plugin(s)\n", filepath.Join(outDir, "hindsight-api"), len(imports))
	return nil
}

type builder struct {
	ctx    context.Context
	dir    string
	stderr io.Writer
}

func (b *builder) command(args ...string) *exec.Cmd {
	c := exec.CommandContext(b.ctx, "go", args...)
	c.Dir, c.Stderr = b.dir, b.stderr
	c.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	if os.Getenv("CGO_ENABLED") == "" {
		c.Env = append(c.Env, "CGO_ENABLED=0")
	}
	return c
}

func (b *builder) run(args ...string) error {
	if err := b.command(args...).Run(); err != nil {
		return fmt.Errorf("go %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

func (b *builder) output(args ...string) (string, error) {
	out, err := b.command(args...).Output()
	if err != nil {
		return "", fmt.Errorf("go %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}

var moduleLine = regexp.MustCompile(`(?m)^module\s+"?([^\s"]+)"?`)

// replace points the module in dir at its source and returns its path.
func (b *builder) replace(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	mod, err := os.ReadFile(filepath.Join(abs, "go.mod"))
	if err != nil {
		return "", err
	}
	m := moduleLine.FindSubmatch(mod)
	if m == nil {
		return "", fmt.Errorf("%s has no module line", filepath.Join(abs, "go.mod"))
	}
	path := string(m[1])
	return path, b.run("mod", "edit", "-replace", path+"="+abs, "-require", path+"@v0.0.0")
}

// isDir is whether a source is a directory: like the go command, only a path that starts with . or / can be one.
func isDir(s string) bool { return strings.HasPrefix(s, ".") || filepath.IsAbs(s) }

// require adds the server and the plugins to go.mod and returns the packages to import.
func (b *builder) require(server string, with []string) ([]string, error) {
	if isDir(server) {
		path, err := b.replace(server)
		if err != nil {
			return nil, err
		}
		if path != module {
			return nil, fmt.Errorf("%s is the module %s, not the server", server, path)
		}
	}
	var imports, get []string
	for _, w := range with {
		if isDir(w) {
			path, err := b.replace(w)
			if err != nil {
				return nil, err
			}
			imports = append(imports, path)
			continue
		}
		path, version, ok := strings.Cut(w, "@")
		if !ok {
			version = "latest"
		}
		imports, get = append(imports, path), append(get, path+"@"+version)
	}
	if !isDir(server) {
		get = append(get, module+"@"+server)
	}
	if len(get) == 0 {
		return imports, nil
	}
	return imports, b.run(append([]string{"get"}, get...)...)
}
