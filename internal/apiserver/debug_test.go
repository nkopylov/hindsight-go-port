package apiserver

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

func TestDebugListener(t *testing.T) {
	addr, stop, err := startDebug([]string{envDebugAddr + "=127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	resp, err := http.Get("http://" + addr + "/debug/vars")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var vars struct {
		Runtime map[string]float64 `json:"runtime"`
		Mem     map[string]any     `json:"memstats"`
	}
	if err := json.Unmarshal(b, &vars); err != nil {
		t.Fatalf("/debug/vars: %v\n%s", err, b)
	}
	for _, k := range []string{"goroutines", "gogc_percent", "gomemlimit_bytes", "heap_objects_bytes", "total_bytes", "gc_cycles"} {
		if _, ok := vars.Runtime[k]; !ok {
			t.Errorf("runtime.%s missing: %v", k, vars.Runtime)
		}
	}
	if vars.Mem["HeapAlloc"] == nil {
		t.Error("memstats.HeapAlloc missing")
	}
	resp, err = http.Get("http://" + addr + "/debug/pprof/heap?debug=1")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("/debug/pprof/heap: %d", resp.StatusCode)
	}

	if addr, _, err := startDebug(nil); err != nil || addr != "" {
		t.Errorf("unset: addr %q, err %v", addr, err)
	}
}
