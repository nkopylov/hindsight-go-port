package fakellm

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

var (
	namedTurn  = regexp.MustCompile("Call `([^`]+)` now")
	toolResult = regexp.MustCompile("(?m)^Result of `[^`]+`:\n(.*)$")
	handle     = regexp.MustCompile(`^[fop]\d+$`)
)

const (
	freeTurn   = "Decide your next step: call exactly ONE"
	dateHeader = "## Current Date and Time\n"
)

// WithReflect is Handler that also answers the turns of a reflect conversation (a mental-model
// refresh included): each named search runs with the question as its query, a free turn says
// answer_ready, and done lists the text of every memory the searches returned, sorted, and cites
// them all. Without it such a turn gets the minimal value of its schema, an empty answer.
func (s *Server) WithReflect() http.Handler {
	next := http.HandlerFunc(s.serve)
	return allAPIs(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			next.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		var req chatRequest
		if json.Unmarshal(body, &req) == nil {
			if content, ok := reflectAnswer(&req); ok {
				s.logf("chat reflect")
				writeJSON(w, http.StatusOK, s.completion(&req, sha256.Sum256(body), content, "stop"))
				return
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r)
	}))
}

func reflectAnswer(req *chatRequest) (string, bool) {
	users := req.role("user")
	if len(users) == 0 {
		return "", false
	}
	last := users[len(users)-1]
	name, free := "", strings.LastIndex(last, freeTurn)
	if m := namedTurn.FindAllStringSubmatchIndex(last, -1); len(m) > 0 && m[len(m)-1][0] > free {
		name = last[m[len(m)-1][2]:m[len(m)-1][3]]
	} else if free < 0 {
		return "", false
	}
	texts, ids := evidence(users)
	args := pyjson.NewOrderedMap()
	sch, _ := extractSchema(req)
	wrapped := name == "" || sch.node != nil && sch.prop("call").node != nil
	switch name {
	case "":
		name = "answer_ready"
		args.Set("answer_found", len(texts) > 0)
	case "done":
		answer := "Nothing is known about this."
		if len(texts) > 0 {
			answer = "## Known facts\n\n- " + strings.Join(texts, "\n- ")
		}
		args.Set("answer_found", len(texts) > 0)
		field := "answer"
		if sch.node != nil && sch.prop("markdown").node != nil {
			field = "markdown"
		}
		args.Set(field, answer)
		for _, f := range []struct{ name, prefix string }{{"memory_ids", "f"}, {"mental_model_ids", "p"}, {"observation_ids", "o"}} {
			cited := []any{}
			for _, id := range ids {
				if strings.HasPrefix(id, f.prefix) {
					cited = append(cited, id)
				}
			}
			args.Set(f.name, cited)
		}
	default:
		prompt := users[0]
		if strings.HasPrefix(prompt, dateHeader) {
			_, prompt, _ = strings.Cut(prompt, "\n\n")
		}
		question, _, _ := strings.Cut(prompt, "\n")
		args.Set("query", question)
		args.Set("reason", "hsfakellm")
	}
	if wrapped {
		args = dict("call", dict("name", name, "arguments", args))
	}
	out, err := pyjson.Dumps(args, pyjson.Options{})
	return out, err == nil
}

// evidence is the sorted distinct texts of the memories in the tool results, and their handles.
func evidence(users []string) (texts, ids []string) {
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case []any:
			for _, e := range x {
				walk(e)
			}
		case obj:
			if id := getStr(x, "id"); handle.MatchString(id) && !slices.Contains(ids, id) {
				ids = append(ids, id)
				if t := getStr(x, "text"); t != "" && !slices.Contains(texts, t) {
					texts = append(texts, t)
				}
			}
			for _, e := range x.All() {
				walk(e)
			}
		}
	}
	for _, u := range users {
		for _, m := range toolResult.FindAllStringSubmatch(u, -1) {
			if v, err := pyjson.LoadsString(m[1]); err == nil {
				walk(v)
			}
		}
	}
	slices.Sort(texts)
	return texts, ids
}
