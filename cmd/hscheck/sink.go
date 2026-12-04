package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"net"
	"net/http"
)

// sink is a keyless upstream for checks that only need the reference to start: /v1/embeddings
// answers 1536-dim vectors derived from sha256 of each text (as hsrun's check-clock sink) and
// /v1/chat/completions answers "ok", which is all the startup LLM verification asks for.
type sink struct {
	srv *http.Server
	URL string
}

func startSink() (*sink, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/embeddings", sinkEmbeddings)
	mux.HandleFunc("POST /v1/chat/completions", sinkChat)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": map[string]string{"type": "hscheck_sink", "message": "hscheck sink serves embeddings and a fixed chat answer only"},
		})
	})
	s := &sink{srv: &http.Server{Handler: mux}, URL: "http://" + ln.Addr().String()}
	go func() { _ = s.srv.Serve(ln) }()
	return s, nil
}

func (s *sink) Close() error { return s.srv.Close() }

func sinkChat(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model string `json:"model"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	writeJSON(w, http.StatusOK, map[string]any{
		"id": "chatcmpl-hscheck", "object": "chat.completion", "created": 0, "model": req.Model,
		"choices": []map[string]any{{"index": 0, "finish_reason": "stop",
			"message": map[string]any{"role": "assistant", "content": "ok"}}},
		"usage": map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
	})
}

const sinkDims = 1536

func sinkEmbeddings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Model          string          `json:"model"`
		Input          json.RawMessage `json:"input"`
		EncodingFormat string          `json:"encoding_format"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"message": err.Error()}})
		return
	}
	var texts []string
	if err := json.Unmarshal(req.Input, &texts); err != nil {
		var one string
		if err := json.Unmarshal(req.Input, &one); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"message": "input: want string or list of strings"}})
			return
		}
		texts = []string{one}
	}
	data := make([]map[string]any, len(texts))
	for i, t := range texts {
		v := sinkVector(t)
		var emb any = v
		if req.EncodingFormat != "float" {
			buf := make([]byte, 4*len(v))
			for j, f := range v {
				binary.LittleEndian.PutUint32(buf[4*j:], math.Float32bits(f))
			}
			emb = base64.StdEncoding.EncodeToString(buf)
		}
		data[i] = map[string]any{"object": "embedding", "index": i, "embedding": emb}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object": "list", "data": data, "model": req.Model,
		"usage": map[string]int{"prompt_tokens": len(texts), "total_tokens": len(texts)},
	})
}

func sinkVector(text string) []float32 {
	v := make([]float32, sinkDims)
	var norm float64
	for blk := 0; blk*8 < sinkDims; blk++ {
		var ctr [4]byte
		binary.BigEndian.PutUint32(ctr[:], uint32(blk))
		h := sha256.Sum256(append(ctr[:], text...))
		for k := 0; k < 8 && blk*8+k < sinkDims; k++ {
			x := float64(int32(binary.BigEndian.Uint32(h[4*k:]))) / math.MaxInt32
			v[blk*8+k] = float32(x)
			norm += x * x
		}
	}
	for i := range v {
		v[i] = float32(float64(v[i]) / math.Sqrt(norm))
	}
	return v
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
