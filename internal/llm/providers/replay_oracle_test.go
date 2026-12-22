//go:build oracle

package providers_test

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"testing"

	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle"
	"github.com/nkopylov/hindsight-go-port/internal/harness/oracle/oracletest"
)

type dict = map[string]any

func pick[T any](r *rand.Rand, xs ...T) T { return xs[r.IntN(len(xs))] }

const p = "HINDSIGHT_API_LLM_"

func genText(r *rand.Rand) string {
	return pick(r, `{"facts": []}`, `{"facts": []}`, `{"a": [1, 2`, "```json\n{\"a\": 1}\n```", "Sure! {\"a\": 1} done", "", "[1, 2]", "not json", "null",
		"{\"a\": \"x\ny\"}", "Ünïcödé ✓ ответ", "  answer  ", "<think>plan</think>{\"a\": 1}", "plan</think>\n{\"a\": 1}", "42")
}

var replyHeaders = []dict{nil, nil, {"Retry-After": "30"}, {"Retry-After": "7200"}, {"x-ratelimit-reset-tokens": "2h"}, {"Content-Type": "text/plain"}}

func genFailure(r *rand.Rand, statuses []int, bodies ...any) dict {
	out := dict{"status": pick(r, statuses...), "body": pick(r, bodies...)}
	if h := pick(r, replyHeaders...); h != nil {
		out["headers"] = h
	}
	return out
}

func genFormat(r *rand.Rand) any {
	return pick[any](r, nil, nil, dict{"kind": "retain"}, dict{"kind": "consolidation", "fact_ids": []any{"F1", "F2"}}, dict{"kind": "dedup"},
		dict{"kind": "delta"}, dict{"kind": "structured", "schema": dict{"type": "object", "properties": dict{
			"title": dict{"type": "string", "description": "A \"short\" title", "maxLength": 80}, "tags": dict{"type": "array", "items": dict{"type": "string"}},
			"score": dict{"type": "integer", "minimum": 0, "maximum": 10}, "any": dict{"type": "object"},
		}, "required": []any{"title"}}})
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func genArgs(r *rand.Rand, env dict, reply func(*rand.Rand) dict) dict {
	var msgs []any
	if r.IntN(4) > 0 {
		msgs = append(msgs, message{"system", pick(r, "You extract facts.", "Return json")})
	}
	for range 1 + r.IntN(3) {
		msgs = append(msgs, message{pick(r, "user", "user", "assistant"), pick(r, "hi", "Привет 🧠\n", "Return json", " padded ")})
	}
	args := dict{"env": env, "messages": msgs, "max_retries": r.IntN(4), "scope": pick(r, "memory", "retain_extract_facts", "reflect"),
		"max_backoff": pick(r, 1.5, 60, 100000)}
	if f := genFormat(r); f != nil {
		args["format"] = f
		args["strict"] = r.IntN(2) == 0
	}
	replies := make([]any, 1+r.IntN(4))
	for i := range replies {
		switch r.IntN(25) {
		case 0:
			replies[i] = dict{"fail": "disconnect"}
		case 1:
			replies[i] = dict{"fail": "timeout"}
		default:
			replies[i] = reply(r)
		}
	}
	args["replies"] = replies
	if r.IntN(2) == 0 {
		args["max_completion_tokens"] = pick(r, 100, 20000, 64000)
	}
	if r.IntN(2) == 0 {
		args["temperature"] = pick(r, 0.1, 0, 1)
	}
	return args
}

var openAIErrors = []any{
	dict{"error": dict{"message": "slow down", "type": "rate_limit"}}, "plain text failure", "", dict{"detail": dict{"retry_after": 7200}},
	dict{"error": dict{"message": "Try again in 5 hours"}}, []any{1, 2}, dict{"error": dict{"code": "tool_use_failed", "failed_generation": `{"name": "done"}`}},
}

func genResponsesReply(r *rand.Rand) dict {
	if r.IntN(3) == 0 {
		return genFailure(r, []int{400, 401, 403, 404, 409, 422, 429, 429, 500, 503}, openAIErrors...)
	}
	var output []any
	for range r.IntN(3) + 1 {
		part := pick(r, dict{"type": "output_text", "text": genText(r)}, dict{"type": "output_text", "text": genText(r)}, dict{"type": "refusal", "refusal": "no"})
		item := dict{"type": "message", "role": "assistant", "content": []any{part}}
		if phase := pick(r, "", "", "commentary", "final_answer"); phase != "" {
			item["phase"] = phase
		}
		output = append(output, pick(r, item, item, item, dict{"type": "reasoning", "summary": []any{}}))
	}
	body := dict{"status": "completed", "output": output, "usage": pick[any](r, nil, dict{"input_tokens": 9, "output_tokens": 5, "total_tokens": 14},
		dict{"input_tokens": 90, "output_tokens": 40, "total_tokens": 130, "input_tokens_details": dict{"cached_tokens": 64}, "output_tokens_details": dict{"reasoning_tokens": 30}},
		dict{"input_tokens": 1, "output_tokens": 2, "output_tokens_details": dict{"reasoning_tokens": 3}})}
	if r.IntN(5) == 0 {
		body["status"] = "incomplete"
		body["incomplete_details"] = pick[any](r, dict{"reason": "max_output_tokens"}, dict{"reason": "content_filter"}, dict{"reason": "other"}, nil)
	}
	return dict{"body": body}
}

func genResponsesEnv(r *rand.Rand) dict {
	env := dict{p + "PROVIDER": "openai-responses", p + "API_KEY": "k", p + "BASE_URL": pick(r, "{url}/v1", "{url}/v1/", "{url}/v1?api-version=1&x=a+b")}
	for k, vs := range map[string][]string{
		"MODEL": {"gpt-6-sol", "o3-mini", "gpt-4.1", "GPT-5"}, "REASONING_EFFORT": {"low", "none"}, "OPENAI_SERVICE_TIER": {"flex"},
		"CACHE_AFFINITY": {"auto", "openai_prompt_cache_key", "xai_conv_id"}, "STRICT_SCHEMA": {"true"},
		"EXTRA_BODY": {`{"text": {"verbosity": "low"}, "store": true}`, `{"prompt_cache_key": "mine", "reasoning": {"summary": "auto"}, "text": 1}`},
	} {
		if r.IntN(3) == 0 {
			env[p+k] = pick(r, vs...)
		}
	}
	return env
}

func genChatReply(r *rand.Rand) dict {
	if r.IntN(3) == 0 {
		return genFailure(r, []int{400, 401, 403, 404, 409, 422, 429, 429, 500, 503}, openAIErrors...)
	}
	return dict{"body": dict{"choices": []any{dict{"index": 0, "message": dict{"role": "assistant", "content": genText(r)},
		"finish_reason": pick(r, "stop", "stop", "stop", "length", "content_filter")}}, "usage": dict{"prompt_tokens": 9, "completion_tokens": 5, "total_tokens": 14}}}
}

func genFireworksEnv(r *rand.Rand) dict {
	env := dict{p + "PROVIDER": "fireworks", p + "API_KEY": "k", p + "BASE_URL": "{url}/inference/v1"}
	for k, vs := range map[string][]string{
		"MODEL":            {"accounts/fireworks/models/gpt-oss-120b", "accounts/fireworks/models/deepseek-r1", "accounts/me/deployedModels/x"},
		"REASONING_EFFORT": {"low", "none"}, "EXTRA_BODY": {`{"top_k": 5, "user": "me"}`}, "OPENAI_COMPATIBLE_JSON_MODE": {"false"},
	} {
		if r.IntN(3) == 0 {
			env[p+k] = pick(r, vs...)
		}
	}
	return env
}

func genVertexReply(r *rand.Rand) dict {
	if r.IntN(3) == 0 {
		return genFailure(r, []int{400, 401, 403, 404, 429, 429, 500, 503}, dict{"error": dict{"code": 429, "message": "slow down", "status": "RESOURCE_EXHAUSTED"}},
			"plain text failure", "", []any{dict{"error": dict{"code": 400, "message": "no", "status": "INVALID_ARGUMENT"}}})
	}
	body := dict{"candidates": []any{dict{"content": dict{"role": "model", "parts": []any{dict{"text": genText(r)}}},
		"finishReason": pick(r, "STOP", "STOP", "STOP", "MAX_TOKENS", "SAFETY")}}, "usageMetadata": dict{"promptTokenCount": 9, "candidatesTokenCount": 5,
		"totalTokenCount": 20, "cachedContentTokenCount": pick(r, 0, 4), "thoughtsTokenCount": 6}}
	if r.IntN(8) == 0 {
		body = dict{"promptFeedback": dict{"blockReason": pick(r, "PROHIBITED_CONTENT", "SAFETY")}}
	}
	return dict{"body": body}
}

func genVertexArgs(r *rand.Rand) dict {
	env := dict{p + "PROVIDER": "vertexai", p + "VERTEXAI_PROJECT_ID": "my-project", "GOOGLE_VERTEX_BASE_URL": pick(r, "{url}", "{url}/", "{url}/proxy")}
	for k, vs := range map[string][]string{
		"MODEL": {"google/gemini-3.1-pro", "gemini-2.5-flash", "meta/llama-4", "publishers/google/models/x"}, "VERTEXAI_REGION": {"global", "eu", "asia-east1"},
		"REASONING_EFFORT": {"low", "none"}, "STRICT_SCHEMA": {"true"}, "GEMINI_SERVICE_TIER": {"flex"},
		"EXTRA_BODY": {`{"top_p": 0.5}`},
	} {
		if r.IntN(3) == 0 {
			env[p+k] = pick(r, vs...)
		}
	}
	file := dict{"type": "authorized_user", "client_id": "c", "client_secret": "s", "refresh_token": "r", "token_uri": "{url}/token"}
	if r.IntN(2) == 0 {
		file["quota_project_id"] = "billing"
	}
	if r.IntN(3) == 0 {
		env["GOOGLE_CLOUD_QUOTA_PROJECT"] = "env-billing"
	}
	env["GOOGLE_APPLICATION_CREDENTIALS"] = "{dir}/adc.json"
	args := genArgs(r, env, genVertexReply)
	args["files"] = dict{"adc.json": file}
	args["tokens"] = []any{dict{"access_token": "token-1", "expires_in": pick(r, 1, 3600), "token_type": "Bearer"},
		dict{"access_token": "token-2", "expires_in": 3600, "token_type": "Bearer"}}
	return args
}

// Random settings, calls and scripted upstreams through the reference provider and through this one, both built
// from the environment, give the same requests, sleeps, trace records, and result or error.
func TestOracleProviders(t *testing.T) {
	for name, gen := range map[string]func(*rand.Rand) dict{
		"openai-responses": func(r *rand.Rand) dict { return genArgs(r, genResponsesEnv(r), genResponsesReply) },
		"fireworks":        func(r *rand.Rand) dict { return genArgs(r, genFireworksEnv(r), genChatReply) },
		"vertexai":         genVertexArgs,
	} {
		t.Run(name, func(t *testing.T) {
			pool := oracletest.Pool(t, oracle.Options{})
			r, n := oracletest.Rand(t), oracletest.N()
			calls := make([]oracle.BatchCall, n)
			for i := range calls {
				calls[i] = oracle.BatchCall{Fn: "providers.call", Args: gen(r)}
			}
			res, err := pool.CallMany(context.Background(), calls, 20)
			if err != nil {
				t.Fatal(err)
			}
			mismatches := 0
			for i, want := range res {
				if want.Err != nil {
					t.Fatalf("case %d: %v", i, want.Err)
				}
				diffs := differences(t, runCall(t, decodeArgs(t, calls[i].Args)), decode(t, want.Raw))
				if len(diffs) == 0 {
					continue
				}
				if mismatches++; mismatches <= 5 {
					a, _ := json.Marshal(calls[i].Args)
					t.Errorf("case %d %s", i, a)
					for _, d := range diffs {
						t.Error(d)
					}
				}
			}
			t.Logf("target providers.call %s: %d cases, %d mismatches", name, n, mismatches)
		})
	}
}
