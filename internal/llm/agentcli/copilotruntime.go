package agentcli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
)

// copilotProtocol is the protocol version of the SDK; it takes no other.
const copilotProtocol = 3

// copilotRuntime is the runtime all calls of one URL share: a program of our own when url is empty.
type copilotRuntime struct {
	url string
	// addr is the host and port of url.
	addr string
	home scratch
	// starting is held (one slot) by the caller that starts the runtime.
	starting chan struct{}

	mu   sync.Mutex
	conn *rpcConn
}

var copilotRuntimes struct {
	sync.Mutex
	byURL map[string]*copilotRuntime
}

func sharedCopilot(url string) (*copilotRuntime, error) {
	copilotRuntimes.Lock()
	defer copilotRuntimes.Unlock()
	if rt := copilotRuntimes.byURL[url]; rt != nil {
		return rt, nil
	}
	rt := &copilotRuntime{url: url, home: scratch{prefix: "hindsight-github-copilot-"}, starting: make(chan struct{}, 1)}
	if url != "" {
		addr, err := copilotAddr(url)
		if err != nil {
			return nil, err
		}
		rt.addr = addr
	} else {
		if _, err := copilotAccount(); err != nil {
			return nil, err
		}
		if err := copilotProgramPossible(); err != nil {
			return nil, err
		}
	}
	if copilotRuntimes.byURL == nil {
		copilotRuntimes.byURL = map[string]*copilotRuntime{}
	}
	copilotRuntimes.byURL[url] = rt
	return rt, nil
}

// copilotAddr is the TCP address of a runtime URL: "host:port", "http://host:port" or a port.
func copilotAddr(url string) (string, error) {
	fail := func(msg string) (string, error) { return "", openaicompat.PyError("ValueError", msg) }
	if strings.HasPrefix(strings.ToLower(url), "https://") {
		return fail("HTTPS runtime connections are not supported: this transport uses plaintext TCP, not TLS")
	}
	addr := strings.TrimPrefix(url, "http://")
	if _, err := strconv.Atoi(addr); err == nil {
		addr = ":" + addr
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fail("Invalid cli_url format: " + url)
	}
	if n, err := strconv.Atoi(port); err != nil || n <= 0 || n > 65535 {
		return fail("Invalid port in cli_url: " + url)
	}
	if host == "" {
		host = "localhost"
	}
	return net.JoinHostPort(host, port), nil
}

// copilotAccount is the file that names the signed-in account, nil when a token in the environment replaces it.
// It holds no credential: the runtime finds that in the system's keychain or in gh's login.
func copilotAccount() ([]byte, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	source := filepath.Join(home, ".copilot", "config.json")
	data, err := os.ReadFile(source)
	if err == nil {
		return data, nil
	}
	if slices.ContainsFunc([]string{"COPILOT_GITHUB_TOKEN", "GH_TOKEN", "GITHUB_TOKEN"}, func(n string) bool { return os.Getenv(n) != "" }) {
		slog.Info("No Copilot account metadata at " + source + "; authenticating from the token environment instead")
		return nil, nil
	}
	return nil, &llm.UnavailableError{Msg: "GitHub Copilot account metadata was not found at " + source + ". " + copilotSignIn}
}

// started is the connection to the running runtime, started when there is none.
func (rt *copilotRuntime) started(ctx context.Context) (*rpcConn, error) {
	select {
	case rt.starting <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-rt.starting }()
	rt.mu.Lock()
	conn := rt.conn
	rt.mu.Unlock()
	if conn != nil {
		select {
		case <-conn.closed:
		default:
			return conn, nil
		}
	}
	conn, err := rt.connect(ctx)
	if err != nil {
		return nil, err
	}
	if err := handshake(ctx, conn); err != nil {
		conn.kill()
		return nil, err
	}
	rt.mu.Lock()
	rt.conn = conn
	rt.mu.Unlock()
	return conn, nil
}

func handshake(ctx context.Context, conn *rpcConn) error {
	hello, err := conn.request(ctx, "connect", llm.Object("supportedTaskKinds", []any{"agent", "client", "shell"}))
	var rpc *rpcError
	if errors.As(err, &rpc) && rpc.code == methodNotFound {
		hello, err = conn.request(ctx, "ping", llm.Object("message", nil))
	}
	if llm.PyClassOf(err) == "ProcessExitedError" {
		err = runtimeError(err.Error())
	}
	if err != nil {
		return err
	}
	supported := fmt.Sprintf("SDK protocol version mismatch: SDK supports versions %d-%d, but server ", copilotProtocol, copilotProtocol)
	version, ok := laxInt(get(hello, "protocolVersion"))
	if !ok {
		return runtimeError(supported + "does not report a protocol version. Please update your server to ensure compatibility.")
	}
	if version != copilotProtocol {
		return runtimeError(fmt.Sprintf("%sreports version %d. Please update your SDK or server to ensure compatibility.", supported, version))
	}
	auth, err := conn.request(ctx, "auth.getStatus", llm.Object())
	if err != nil {
		return err
	}
	if signedIn, _ := get(auth, "isAuthenticated").(bool); !signedIn {
		return runtimeError("GitHub Copilot is not authenticated. " + copilotSignIn)
	}
	return nil
}

func (rt *copilotRuntime) connect(ctx context.Context) (*rpcConn, error) {
	if rt.url != "" {
		d := net.Dialer{Timeout: 10 * time.Second}
		sock, err := d.DialContext(ctx, "tcp", rt.addr)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, runtimeError("Failed to connect to CLI server at " + rt.addr + ": " + err.Error())
		}
		return newRPC(sock, sock, func() { _ = sock.Close() }, func() error { return errors.New("CLI process exited unexpectedly") }), nil
	}

	account, err := copilotAccount()
	if err != nil {
		return nil, err
	}
	home, err := rt.home.dir()
	if err != nil {
		return nil, err
	}
	if account != nil {
		if err := os.WriteFile(filepath.Join(home, "config.json"), account, 0o600); err != nil {
			return nil, err
		}
	}
	argv, err := copilotProgram(ctx)
	if err != nil {
		return nil, err
	}
	argv = append(argv, "--headless", "--no-auto-update", "--log-level", "info", "--session-idle-timeout", "300", "--stdio")
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = os.TempDir()
	cmd.Env = environ([]string{"COPILOT_RUNTIME_PROCESS_FILE_LOGGING=1", "COPILOT_HOME=" + home})
	cmd.WaitDelay = time.Second
	stderr := &tail{}
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := start(cmd); err != nil {
		return nil, err
	}
	var once sync.Once
	kill := func() { once.Do(func() { _ = killGroup(cmd) }) }
	return newRPC(stdout, stdin, kill, func() error {
		_ = reap(cmd)
		once.Do(func() {}) // its process group may be another's from now on
		msg := fmt.Sprintf("CLI process exited with code %d", exitCode(cmd))
		if s := strings.TrimSpace(stderr.String()); s != "" {
			msg += "\nstderr: " + s
		}
		return errors.New(msg)
	}), nil
}

// invalidate ends a runtime that failed or hangs; the next call starts another. A newer one is left alone.
func (rt *copilotRuntime) invalidate(conn *rpcConn, reason string) {
	rt.mu.Lock()
	current := rt.conn == conn
	if current {
		rt.conn = nil
	}
	rt.mu.Unlock()
	if current {
		slog.Warn("Resetting shared GitHub Copilot runtime: " + reason)
		conn.kill()
	}
}

func stopCopilot() {
	copilotRuntimes.Lock()
	defer copilotRuntimes.Unlock()
	for _, rt := range copilotRuntimes.byURL {
		rt.stop()
	}
	copilotRuntimes.byURL = nil
}

func (rt *copilotRuntime) stop() {
	rt.mu.Lock()
	conn := rt.conn
	rt.conn = nil
	rt.mu.Unlock()
	if conn == nil {
		return
	}
	defer conn.kill()
	if rt.url != "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), exitGrace)
	defer cancel()
	if _, err := conn.request(ctx, "runtime.shutdown", llm.Object()); err != nil {
		return
	}
	_ = conn.w.Close()
	select {
	case <-conn.closed:
	case <-ctx.Done():
	}
}

// tail keeps the end of what is written to it.
type tail struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (t *tail) Write(p []byte) (int, error) {
	const most = 16 * 1024
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf.Write(p)
	if n := t.buf.Len() - most; n > 0 {
		t.buf.Next(n)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return text(t.buf.Bytes())
}
