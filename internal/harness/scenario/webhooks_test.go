package scenario

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/webhooks"
)

// TestReceiverVerifiesSignatures: header lines keep their case and order on receipt; the
// comparable form drops transport headers, orders the rest by name and replaces each MAC by
// whether it verifies over the raw body with a scenario secret.
func TestReceiverVerifiesSignatures(t *testing.T) {
	r, err := StartReceiver()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	r.AddSecret("s3cret")
	body := []byte(`{"event_id":"0b3c6f0e-8f53-4a0e-9d61-3f1d2f3c4b5a","n":1}`)
	send := func(secret string) {
		req, _ := http.NewRequest(http.MethodPost, r.URL+"?a=b", strings.NewReader(string(body)))
		req.Header["X-Hindsight-Event"] = []string{"retain.completed"}
		req.Header["content-type"] = []string{"application/json"}
		req.Header["X-Hindsight-Signature"] = []string{webhooks.Sign(secret, body)}
		req.Header["X-Hindsight-Signature-V2"] = []string{webhooks.SignV2(secret, body, 1772000000)}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != 200 || string(got) != "{\"ok\":true}\n" || resp.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("%d %q", resp.StatusCode, got)
		}
	}
	send("s3cret")
	send("other")
	ds := r.Take()
	if len(ds) != 2 || ds[0].Query != "a=b" || string(ds[0].Body) != string(body) {
		t.Fatalf("%+v", ds)
	}
	ok := plainJSON(r.normalized(ds[0]))
	want := `{"body_raw":"{\"event_id\":\"<id>\",\"n\":1}","headers":[["content-type","application/json"],` +
		`["x-hindsight-event","retain.completed"],["x-hindsight-signature","sha256=<hmac:ok>"],` +
		`["x-hindsight-signature-v2","t=1772000000,v1=<hmac:ok>"]],"method":"POST","path":"/hook","query":"a=b"}`
	if ok != want {
		t.Fatalf("got  %s\nwant %s", ok, want)
	}
	bad := plainJSON(r.normalized(ds[1])["headers"])
	if !strings.Contains(bad, "sha256=<hmac:bad>") || !strings.Contains(bad, "v1=<hmac:bad>") {
		t.Fatalf("%s", bad)
	}
}

func plainJSON(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSuffix(b.String(), "\n")
}
