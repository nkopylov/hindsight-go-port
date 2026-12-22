package bedrock

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

// awsEnv makes env the only AWS settings a test sees.
func awsEnv(t *testing.T, env map[string]string) {
	t.Helper()
	for _, kv := range os.Environ() {
		if k, v, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "AWS_") {
			t.Setenv(k, v)
			_ = os.Unsetenv(k)
		}
	}
	none := filepath.Join(t.TempDir(), "none")
	t.Setenv("AWS_CONFIG_FILE", none)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", none)
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	for k, v := range env {
		t.Setenv(k, v)
	}
}

// The signatures are botocore's for the same request, credentials and time.
func TestSignatures(t *testing.T) {
	const arn = "arn:aws:bedrock:eu-central-1:123456789012:application-inference-profile/abc"
	for _, c := range []struct{ model, session, signature string }{
		{"us.amazon.nova-2-lite-v1:0", "", "ee12f18eb346841ba461c231691cebfe2ab59698f7211427d667945345236509"},
		{arn, "", "c054e9abd7e49007c44d3e6510f3fe6d7e5b00a741f46d95e11d693b7a71d179"},
		{"us.amazon.nova-2-lite-v1:0", "session", "16258647816657589ccf1adedf6fadcf8ba96bda41e322814143daedc366ad7b"},
		{arn, "session", "08f554d80b007336de5823edabd30cb40a9dc547d4ade9e57ce0080aac376579"},
	} {
		awsEnv(t, map[string]string{"AWS_ACCESS_KEY_ID": "id", "AWS_SECRET_ACCESS_KEY": "secret", "AWS_SESSION_TOKEN": c.session, "AWS_REGION": "eu-central-1"})
		s, err := newSigner("", "")
		if err != nil {
			t.Fatal(err)
		}
		r, err := http.NewRequest(http.MethodPost, endpoint("", s.region, c.model), nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Content-Type", "application/json")
		if err := s.authorize(context.Background(), r, []byte(`{"inferenceConfig":{}}`), time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		if got := r.Header.Get("Authorization"); !strings.HasSuffix(got, "Signature="+c.signature) {
			t.Errorf("%s session %q: %s", c.model, c.session, got)
		}
	}
}

// Expiring credentials of the container endpoint are asked for again before the next request.
func TestCredentialsRefresh(t *testing.T) {
	asked := 0
	var ids []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/creds" {
			asked++
			_, _ = fmt.Fprintf(w, `{"AccessKeyId": "id-%d", "SecretAccessKey": "s", "Token": "t", "Expiration": %q}`, asked,
				clock.Real{}.Now().Add(time.Second).UTC().Format(time.RFC3339))
			return
		}
		_, id, _ := strings.Cut(r.Header.Get("Authorization"), "Credential=")
		id, _, _ = strings.Cut(id, "/")
		ids = append(ids, id)
		_, _ = io.WriteString(w, `{"output": {"message": {"role": "assistant", "content": [{"text": "ok"}]}}, "stopReason": "end_turn", "usage": {}}`)
	}))
	defer srv.Close()
	awsEnv(t, map[string]string{"AWS_CONTAINER_CREDENTIALS_FULL_URI": srv.URL + "/creds"})
	l, err := New(Options{Model: "amazon.nova-pro-v1:0", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := l.Call(context.Background(), llm.CallParams{Messages: []llm.Message{{Role: "user", Content: "hi"}}}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1100 * time.Millisecond)
	}
	if len(ids) != 2 || ids[0] == ids[1] {
		t.Errorf("requests signed with %v", ids)
	}
}

func TestNoCredentials(t *testing.T) {
	awsEnv(t, nil)
	l, err := New(Options{Model: "amazon.nova-pro-v1:0", BaseURL: "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = l.Call(context.Background(), llm.CallParams{Messages: []llm.Message{{Role: "user", Content: "hi"}}, MaxRetries: 3})
	if llm.PyClassOf(err) != "AuthenticationError" || llm.IsTransientRemoteError(err) {
		t.Errorf("%T %v", err, err)
	}
}

func TestEndpoint(t *testing.T) {
	for _, c := range []struct {
		model, base string
		env         map[string]string
		want        string
	}{
		{"m", "", nil, "https://bedrock-runtime.us-west-2.amazonaws.com/model/m/converse"},
		{"m", "", map[string]string{"AWS_DEFAULT_REGION": "us-east-2"}, "https://bedrock-runtime.us-east-2.amazonaws.com/model/m/converse"},
		{"m", "", map[string]string{"AWS_DEFAULT_REGION": "us-east-2", "AWS_REGION": "cn-north-1"}, "https://bedrock-runtime.cn-north-1.amazonaws.com.cn/model/m/converse"},
		{"m", "", map[string]string{"AWS_REGION": "us-east-2", "AWS_REGION_NAME": "eu-west-1"}, "https://bedrock-runtime.eu-west-1.amazonaws.com/model/m/converse"},
		{"bedrock/converse/ap-south-1/m:0", "", map[string]string{"AWS_REGION_NAME": "eu-west-1"}, "https://bedrock-runtime.ap-south-1.amazonaws.com/model/m%3A0/converse"},
		{"m", "http://proxy", nil, "http://proxy/model/m/converse"},
		{"m", "http://proxy", map[string]string{"AWS_BEDROCK_RUNTIME_ENDPOINT": "http://vpc"}, "http://vpc/model/m/converse"},
	} {
		awsEnv(t, c.env)
		l, err := New(Options{Model: c.model, BaseURL: c.base})
		if err != nil {
			t.Fatal(err)
		}
		if l.url != c.want {
			t.Errorf("%s %v: %s, want %s", c.model, c.env, l.url, c.want)
		}
	}
}

func TestRefusedSettings(t *testing.T) {
	awsEnv(t, nil)
	for _, model := range []string{"invoke/anthropic.claude-sonnet-4-6", "bedrock/mantle/openai.gpt-6-sol"} {
		if _, err := New(Options{Model: model}); err == nil {
			t.Errorf("%s was accepted", model)
		}
	}
	for _, extra := range []string{`{"aws_region_name": "x"}`, `{"thinking": {"type": "enabled"}}`} {
		c, err := config.Load([]string{"HINDSIGHT_API_LLM_PROVIDER=bedrock", "HINDSIGHT_API_LLM_EXTRA_BODY=" + extra})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := OptionsFromConfig(&c.Static); err == nil {
			t.Errorf("extra body %s was accepted", extra)
		}
	}
}
