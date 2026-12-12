//go:build driver

package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestDriverClaim runs the claim cycles of testdata/drive/queue/q13-claim.json on Python and Go
// with the exact-queue-pools profile: claimed tasks, per-step SQL and dumps must agree.
func TestDriverClaim(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	bin := filepath.Join(t.TempDir(), "hsrun")
	build := exec.Command("go", "build", "-o", bin, "./cmd/hsrun")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build hsrun: %v\n%s", err, out)
	}
	work := filepath.Join(root, "out", "p47-claim-driver")
	if err := os.RemoveAll(work); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "drive", "--a", "python", "--b", "go", "--profile", "exact-queue-pools",
		"--steps", filepath.Join(root, "testdata", "drive", "queue", "q13-claim.json"), "--out", work)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "identical: true, misses: 0") {
		t.Fatalf("drive q13-claim: %v\n%s", err, out)
	}
	_ = os.RemoveAll(work)
}
