package apiserver

import (
	"expvar"
	"net"
	"net/http"
	"net/http/pprof"
	"runtime/metrics"
	"strings"
)

// envDebugAddr turns on a separate listener with pprof and expvar (tools/hsload); unset, nothing listens.
const envDebugAddr = "HINDSIGHT_GO_DEBUG_ADDR"

var runtimeSamples = []struct{ key, metric string }{
	{"goroutines", "/sched/goroutines:goroutines"},
	{"gogc_percent", "/gc/gogc:percent"},
	{"gomemlimit_bytes", "/gc/gomemlimit:bytes"},
	{"heap_goal_bytes", "/gc/heap/goal:bytes"},
	{"heap_objects_bytes", "/memory/classes/heap/objects:bytes"},
	{"heap_released_bytes", "/memory/classes/heap/released:bytes"},
	{"total_bytes", "/memory/classes/total:bytes"},
	{"gc_cycles", "/gc/cycles/total:gc-cycles"},
}

func init() {
	expvar.Publish("runtime", expvar.Func(func() any {
		s := make([]metrics.Sample, len(runtimeSamples))
		for i, r := range runtimeSamples {
			s[i].Name = r.metric
		}
		metrics.Read(s)
		out := make(map[string]uint64, len(s))
		for i, r := range runtimeSamples {
			if s[i].Value.Kind() == metrics.KindUint64 {
				out[r.key] = s[i].Value.Uint64()
			}
		}
		return out
	}))
}

// startDebug serves /debug/pprof/ and /debug/vars on $HINDSIGHT_GO_DEBUG_ADDR and returns the bound address.
func startDebug(environ []string) (string, func(), error) {
	addr := ""
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && k == envDebugAddr {
			addr = v
		}
	}
	if addr == "" {
		return "", func() {}, nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return "", nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	mux.Handle("/debug/vars", expvar.Handler())
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	return ln.Addr().String(), func() { _ = srv.Close() }, nil
}
