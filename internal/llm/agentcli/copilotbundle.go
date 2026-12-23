package agentcli

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// copilotVersion is the runtime the Copilot SDK 1.0.35 pins.
	copilotVersion  = "1.0.112"
	copilotReleases = "https://github.com/github/copilot-cli/releases/download"
	copilotWrapper  = "copilot-runtime"
	copilotMarker   = ".hostless-runtime-assets-v2"
)

// copilotProgram is the command that starts the runtime: COPILOT_CLI_PATH, else the pinned version in the
// SDK's cache directory, downloaded when it is not there.
func copilotProgram(ctx context.Context) ([]string, error) {
	program := os.Getenv("COPILOT_CLI_PATH")
	if program == "" {
		wrapper, err := copilotBundle(ctx)
		return []string{wrapper}, err
	}
	switch {
	case strings.Contains(program, "/") && !filepath.IsAbs(program):
		program = filepath.Join(os.TempDir(), program) // the directory it starts in
		fallthrough
	case filepath.IsAbs(program):
		if _, err := os.Stat(program); err != nil {
			return nil, runtimeError("Copilot CLI not found at " + program)
		}
	default:
		found, err := exec.LookPath(program)
		if err != nil {
			return nil, runtimeError("Copilot CLI not found at " + program)
		}
		program = found
	}
	if strings.HasSuffix(program, ".js") {
		return []string{"node", program}, nil
	}
	return []string{program}, nil
}

// copilotProgramPossible refuses a configuration that can never start: no program and no download.
func copilotProgramPossible() error {
	if os.Getenv("COPILOT_CLI_PATH") != "" {
		return nil
	}
	dir, err := copilotBundleDir()
	if err != nil || bundleComplete(dir) {
		return err
	}
	if slices.Contains([]string{"1", "true", "yes"}, strings.ToLower(os.Getenv("COPILOT_SKIP_CLI_DOWNLOAD"))) {
		return runtimeError("Copilot runtime bundle is not cached in " + dir + " and automatic downloads are disabled.")
	}
	return nil
}

func copilotPlatform() (string, error) {
	arch := map[string]string{"amd64": "x64", "arm64": "arm64"}[runtime.GOARCH]
	switch {
	case arch == "":
	case runtime.GOOS == "darwin":
		return "darwin-" + arch, nil
	case runtime.GOOS == "linux":
		if out, _ := exec.Command("ldd", "--version").CombinedOutput(); strings.Contains(strings.ToLower(string(out)), "musl") {
			return "linuxmusl-" + arch, nil
		}
		return "linux-" + arch, nil
	}
	return "", runtimeError("Unsupported Copilot runtime platform: " + runtime.GOOS + "/" + runtime.GOARCH)
}

func copilotBundleDir() (string, error) {
	platform, err := copilotPlatform()
	if err != nil {
		return "", err
	}
	root := os.Getenv("COPILOT_CLI_EXTRACT_DIR")
	if root == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			return "", err
		}
		root = filepath.Join(cache, "github-copilot-sdk", "cli", copilotVersion)
	}
	return filepath.Join(root, "prebuilds", platform), nil
}

func bundleComplete(dir string) bool {
	return !slices.ContainsFunc([]string{copilotWrapper, "runtime.node", copilotMarker}, func(name string) bool {
		fi, err := os.Stat(filepath.Join(dir, name))
		return err != nil || !fi.Mode().IsRegular() || fi.Size() == 0
	})
}

// download is the one download of the process; it outlives the call that waits for it.
var download struct {
	sync.Mutex
	done chan struct{}
	err  error
}

func copilotBundle(ctx context.Context) (string, error) {
	dir, err := copilotBundleDir()
	if err != nil {
		return "", err
	}
	if bundleComplete(dir) {
		return filepath.Join(dir, copilotWrapper), nil
	}
	download.Lock()
	if download.done == nil {
		done := make(chan struct{})
		download.done = done
		go func() {
			err := installBundle(dir)
			download.Lock()
			download.err, download.done = err, nil
			download.Unlock()
			close(done)
		}()
	}
	done := download.done
	download.Unlock()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-done:
	}
	download.Lock()
	defer download.Unlock()
	return filepath.Join(dir, copilotWrapper), download.err
}

func installBundle(dir string) error {
	platform := filepath.Base(dir)
	asset := "github-copilot-" + copilotVersion + "-" + platform + ".tgz"
	base := strings.TrimRight(os.Getenv("COPILOT_CLI_DOWNLOAD_BASE_URL"), "/")
	if base == "" {
		base = copilotReleases
	}
	base += "/v" + copilotVersion + "/"

	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(parent, ".runtime-bundle-")
	if err != nil {
		return err
	}
	atShutdown(func() { _ = os.RemoveAll(staging) })
	defer func() { _ = os.RemoveAll(staging) }()

	var sums strings.Builder
	if err := fetch(base+"SHA256SUMS.txt", 30*time.Second, func() (io.Writer, error) { sums.Reset(); return &sums, nil }); err != nil {
		return runtimeError("Failed to download checksums from " + base + "SHA256SUMS.txt: " + err.Error() + "\n\n" +
			"If you are in an offline or firewalled environment, set COPILOT_CLI_PATH to point to a manually-installed binary.")
	}
	want := checksum(sums.String(), asset)
	if want == "" {
		return runtimeError("SHA256SUMS.txt does not contain " + asset + ".")
	}
	pkg, err := os.Create(filepath.Join(staging, ".package"))
	if err != nil {
		return err
	}
	defer func() { _ = pkg.Close() }()
	hash := sha256.New()
	if err := fetch(base+asset, 10*time.Minute, func() (io.Writer, error) {
		hash.Reset()
		if err := pkg.Truncate(0); err != nil {
			return nil, err
		}
		_, err := pkg.Seek(0, io.SeekStart)
		return io.MultiWriter(pkg, hash), err
	}); err != nil {
		return err
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != want {
		return runtimeError(fmt.Sprintf("Checksum mismatch for %s:\n  expected: %s\n  actual:   %s", asset, want, got))
	}
	if _, err := pkg.Seek(0, io.SeekStart); err != nil {
		return err
	}
	bundle := filepath.Join(staging, "bundle")
	if err := unpackBundle(pkg, platform, bundle); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(bundle, copilotMarker), []byte("1\n"), 0o644); err != nil {
		return err
	}
	if !bundleComplete(bundle) {
		return runtimeError("Copilot runtime wrapper and runtime.node must both be non-empty.")
	}
	if err := os.Chmod(filepath.Join(bundle, copilotWrapper), 0o755); err != nil {
		return err
	}
	if bundleComplete(dir) { // another process was faster
		return nil
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.Rename(bundle, dir); err != nil && !bundleComplete(dir) {
		return err
	}
	return nil
}

var checksumLine = regexp.MustCompile(`(?m)^\s*([0-9a-fA-F]{64})\s+\*?(\S+)\s*$`)

func checksum(sums, asset string) string {
	for _, m := range checksumLine.FindAllStringSubmatch(sums, -1) {
		if m[2] == asset {
			return strings.ToLower(m[1])
		}
	}
	return ""
}

// fetch downloads url into the writer target makes for each of the three tries.
func fetch(url string, timeout time.Duration, target func() (io.Writer, error)) (err error) {
	client := &http.Client{Timeout: timeout}
	for try := range 3 {
		if try > 0 {
			time.Sleep(time.Second << (try - 1))
		}
		var w io.Writer
		if w, err = target(); err != nil {
			return err
		}
		if err = fetchOnce(client, url, w); err == nil {
			return nil
		}
	}
	return runtimeError("Failed to download from " + url + ": " + err.Error())
}

func fetchOnce(client *http.Client, url string, w io.Writer) error {
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return errors.New("HTTP Error " + resp.Status)
	}
	_, err = io.Copy(w, resp.Body)
	return err
}

// bundleSkips are the parts of the package that belong to its interactive program.
var bundleSkips = []string{"app.js", "assets", "changelog.json", "cli-main.js", "copilot", "copilot.exe", "copilot-sdk",
	"foundry-local-sdk", "index.js", "LICENSE.md", "napi-oop-runtime", "npm-loader.js", "package.json", "preloads", "pvrecorder",
	"queries", "README.md", "sdk", "sea-loader.js", "webview"}

// bundlePath is where a package entry goes, "" for one that is left out.
func bundlePath(name, platform string) (string, error) {
	unsafe := runtimeError("Unsafe runtime package path: " + name)
	if strings.Contains(name, `\`) {
		return "", unsafe
	}
	parts := strings.Split(path.Clean(name), "/")
	if slices.Contains(strings.Split(name, "/"), "..") {
		return "", unsafe
	}
	if parts[0] != "package" || len(parts) < 2 {
		return "", nil
	}
	parts = parts[1:]
	top, file := parts[0], parts[len(parts)-1]
	if slices.Contains(bundleSkips, top) || slices.Contains(parts, "mediaremote-adapter") || file == "cli-native.node" ||
		strings.HasPrefix(file, "copilot-runtime-bin") ||
		(strings.HasPrefix(top, "tree-sitter") && strings.HasSuffix(top, ".wasm")) ||
		(strings.HasPrefix(top, "voice-") && strings.HasSuffix(top, ".js")) {
		return "", nil
	}
	if top == "prebuilds" {
		if len(parts) < 3 || parts[1] != platform {
			return "", nil
		}
		parts = parts[2:]
	}
	return filepath.Join(parts...), nil
}

func unpackBundle(r io.Reader, platform, dir string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	for tr := tar.NewReader(gz); ; {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		rel, err := bundlePath(h.Name, platform)
		if err != nil {
			return err
		}
		if rel == "" || h.Typeflag == tar.TypeDir {
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return runtimeError("Unsupported runtime package entry: " + h.Name)
		}
		if err := unpackFile(tr, filepath.Join(dir, rel), h.FileInfo().Mode().Perm()); err != nil {
			return err
		}
	}
}

func unpackFile(r io.Reader, to string, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	return errors.Join(err, f.Close())
}
