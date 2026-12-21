package version

import (
	"os"
	"strings"
	"testing"
)

func TestWebUIVersion(t *testing.T) {
	for _, file := range []string{"allinone.Dockerfile", "docker-compose.yml"} {
		b, err := os.ReadFile("../../" + file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "hindsight-control-plane:"+API+"@sha256:") {
			t.Errorf("%s does not use the web UI of Hindsight %s", file, API)
		}
	}
}
