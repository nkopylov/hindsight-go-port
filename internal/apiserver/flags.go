package apiserver

import (
	"flag"
	"fmt"
	"io"
	"slices"

	"github.com/nkopylov/hindsight-go-port/internal/config"
)

const (
	defaultHost       = "0.0.0.0"
	defaultDaemonPort = 8888
	defaultProxies    = "127.0.0.1,::1"
)

var logLevels = []string{"critical", "error", "warning", "info", "debug", "trace"}

type options struct {
	host        string
	port        int
	logLevel    string
	workers     int
	accessLog   bool
	sslKeyfile  string
	sslCertfile string
	daemon      bool
	proxies     string // whose X-Forwarded-* headers count; "" for nobody
}

// parseFlags reads the command line over the configured defaults. Flags that only make sense
// for a multi-process server are accepted and ignored with a warning. A daemon listens on 127.0.0.1:8888 unless
// the address was chosen; HINDSIGHT_API_PORT does not count as chosen, as in the original.
func parseFlags(args, environ []string, cfg *config.Config, stderr io.Writer) (options, error) {
	s := &cfg.Static
	o := options{host: defaultHost, port: s.Port, logLevel: s.LogLevel, workers: s.Workers, accessLog: s.AccessLog}
	if s.Host != nil {
		o.host = *s.Host
	}
	fs := flag.NewFlagSet("hindsight-api", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.host, "host", o.host, "Host to bind to (env: HINDSIGHT_API_HOST)")
	fs.IntVar(&o.port, "port", o.port, "Port to bind to (env: HINDSIGHT_API_PORT)")
	fs.StringVar(&o.logLevel, "log-level", o.logLevel, "Log level: critical, error, warning, info, debug, trace (env: HINDSIGHT_API_LOG_LEVEL)")
	reload := fs.Bool("reload", false, "Accepted and ignored")
	fs.IntVar(&o.workers, "workers", o.workers, "Accepted and ignored: one process serves all requests (env: HINDSIGHT_API_WORKERS)")
	fs.BoolFunc("access-log", "Enable access log (env: HINDSIGHT_API_ACCESS_LOG)", func(string) error { o.accessLog = true; return nil })
	fs.BoolFunc("no-access-log", "Disable access log (overrides env and default)", func(string) error { o.accessLog = false; return nil })
	proxyHeaders := fs.Bool("proxy-headers", false, "Take the client address and scheme from X-Forwarded-For and X-Forwarded-Proto")
	forwarded := fs.String("forwarded-allow-ips", "", "Comma-separated addresses and networks trusted with proxy headers, or * (default "+defaultProxies+", env: FORWARDED_ALLOW_IPS)")
	fs.StringVar(&o.sslKeyfile, "ssl-keyfile", "", "SSL key file")
	fs.StringVar(&o.sslCertfile, "ssl-certfile", "", "SSL certificate file")
	fs.BoolVar(&o.daemon, "daemon", false, fmt.Sprintf("Run in the background on port %d; output goes to HINDSIGHT_API_DAEMON_LOG (default ~/.hindsight/daemon.log)", defaultDaemonPort))
	idle := fs.Int("idle-timeout", 0, "Deprecated and ignored")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if fs.NArg() > 0 {
		return o, fmt.Errorf("unrecognized arguments: %v", fs.Args())
	}
	if !slices.Contains(logLevels, o.logLevel) {
		return o, fmt.Errorf("argument --log-level: invalid choice: '%s' (choose from %v)", o.logLevel, logLevels)
	}
	if o.daemon || lastValue(environ, envDaemonChild) == "1" {
		explicit := map[string]bool{}
		fs.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
		if !explicit["port"] {
			o.port = defaultDaemonPort
		}
		if !explicit["host"] && s.Host == nil {
			o.host = "127.0.0.1"
		}
	}
	if *idle != 0 {
		_, _ = fmt.Fprintf(stderr, "--idle-timeout %d is ignored: the daemon no longer auto-exits when idle.\n", *idle)
	}
	if o.workers > 1 {
		_, _ = fmt.Fprintf(stderr, "--workers %d is ignored: this server runs one process\n", o.workers)
	}
	if *reload {
		_, _ = fmt.Fprintln(stderr, "--reload is ignored")
	}
	switch {
	case *proxyHeaders && *forwarded != "":
		o.proxies = *forwarded
	case *proxyHeaders:
		o.proxies = defaultProxies
		if v, ok := lookup(environ, "FORWARDED_ALLOW_IPS"); ok {
			o.proxies = v
		}
	case *forwarded != "":
		_, _ = fmt.Fprintln(stderr, "--forwarded-allow-ips has no effect without --proxy-headers")
	}
	return o, nil
}
