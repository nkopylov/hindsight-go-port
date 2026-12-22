package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestCheckSwitchNamesEverySetting(t *testing.T) {
	var out bytes.Buffer
	code := runCheckSwitch([]string{"--working-dir", t.TempDir()}, []string{
		"HINDSIGHT_API_DATABASE_URL=postgresql://x:secretpw@127.0.0.1:1/x",
		"HINDSIGHT_API_LLM_PROVIDER=litellm",
		"HINDSIGHT_API_REFLECT_LLM_PROVIDER=litellmrouter",
		"HINDSIGHT_API_EMBEDDINGS_PROVIDER=cohere",
		"HINDSIGHT_API_EMBEDDINGS_COHERE_API_KEY=secretkey",
		"HINDSIGHT_API_RETAIN_LLM_API_KEY=azure-entra",
		"HINDSIGHT_API_LLM_1_PROVIDER=chatgpt",
		`HINDSIGHT_API_LLM_STRATEGY={"mode":"failover"}`,
	}, &out, &out)
	got := out.String()
	if code != 1 {
		t.Errorf("exit %d", code)
	}
	for _, w := range []string{"litellm", "HINDSIGHT_API_REFLECT_LLM_PROVIDER: ", "cohere", "HINDSIGHT_API_RETAIN_LLM_API_KEY=azure-entra",
		"STOP  HINDSIGHT_API_LLM_1_PROVIDER: ", "LOSE  HINDSIGHT_API_EMBEDDINGS_COHERE_API_KEY", "note  not checked: ", "Not yet: solve the 5 STOP above first."} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q", w)
		}
	}
	if strings.Contains(got, "secret") {
		t.Error("prints a secret")
	}
	if t.Failed() {
		t.Log(got)
	}
}
