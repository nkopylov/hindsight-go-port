// Package decision asks a decision model: a model that answers typed questions (pick one of these, how likely is
// this, where on this scale) instead of writing text.
package decision

import (
	"fmt"
	"math/big"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
	"github.com/nkopylov/hindsight-go-port/internal/pyval"
	"github.com/nkopylov/hindsight-go-port/internal/remote"
)

// Question types.
const (
	Noul   = "noul"
	Choice = "choice"
	Score  = "score"
)

// Option is one answer a choice offers.
type Option struct{ Key, Description string }

// Part is one named part of a question's instructions.
type Part struct{ Name, Text string }

// Question is one typed question in the shape of the System One API.
type Question struct {
	Key  string
	Type string
	// Instructions, or Parts when they are given as named parts.
	Instructions string
	Parts        []Part
	// Options are the answers of a choice, Levels those of a score from lowest to highest.
	Options []Option
	Levels  []string
}

func (q *Question) instructions() any {
	if q.Parts == nil {
		return q.Instructions
	}
	m := pyjson.NewOrderedMap()
	for _, p := range q.Parts {
		m.Set(p.Name, p.Text)
	}
	return m
}

func (q *Question) systemOne() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	m.Set("type", q.Type)
	m.Set("instructions", q.instructions())
	switch {
	case q.Options != nil:
		c := pyjson.NewOrderedMap()
		for _, o := range q.Options {
			c.Set(o.Key, o.Description)
		}
		m.Set("criteria", c)
	case q.Levels != nil:
		m.Set("criteria", list(q.Levels))
	}
	return m
}

func list(l []string) []any {
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}

func textOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return dumps(v, false)
}

func (q *Question) gemini() *pyjson.OrderedMap {
	m := q.systemOne()
	m.Set("instructions", textOf(q.instructions()))
	return m
}

func (q *Question) openAI() *pyjson.OrderedMap {
	m := pyjson.NewOrderedMap()
	kind := q.Type
	if kind == Noul {
		kind = "predicate"
	}
	m.Set("type", kind)
	m.Set("name", q.Key)
	m.Set("instructions", textOf(q.instructions()))
	described := func(name, label, description string) *pyjson.OrderedMap {
		o := pyjson.NewOrderedMap()
		o.Set(name, label)
		if description == "" {
			description = label
		}
		o.Set("description", description)
		return o
	}
	switch q.Type {
	case Choice:
		l := make([]any, len(q.Options))
		for i, o := range q.Options {
			l[i] = described("value", o.Key, o.Description)
		}
		m.Set("choices", l)
	case Score:
		l := make([]any, len(q.Levels))
		for i, level := range q.Levels {
			l[i] = described("label", level, "")
		}
		m.Set("levels", l)
	}
	return m
}

// Probability is how likely one option of a choice, or one level of a score, is.
type Probability struct {
	Key string
	P   float64
}

// Answer fills the fields of its question's type.
type Answer struct {
	Choice        *string
	Probabilities []Probability
	Noul          *float64
	Score         *float64
	Confidence    *float64
}

// MostLikely is the key of the highest probability, the first of equal ones; false without any.
func (a Answer) MostLikely() (string, bool) {
	if len(a.Probabilities) == 0 {
		return "", false
	}
	best := a.Probabilities[0]
	for _, p := range a.Probabilities[1:] {
		if p.P > best.P {
			best = p
		}
	}
	return best.Key, true
}

// Answers are keyed by their questions.
type Answers struct {
	order       []string
	byKey       map[string]Answer
	InputTokens int64
	output      int64
}

// Get is the answer to the question key.
func (a *Answers) Get(key string) (Answer, bool) {
	v, ok := a.byKey[key]
	return v, ok
}

func (a *Answers) set(key string, v Answer) {
	if a.byKey == nil {
		a.byKey = map[string]Answer{}
	}
	if _, ok := a.byKey[key]; !ok {
		a.order = append(a.order, key)
	}
	a.byKey[key] = v
}

func (a *Answers) add(b *Answers) {
	for _, k := range b.order {
		a.set(k, b.byKey[k])
	}
	a.InputTokens += b.InputTokens
	a.output += b.output
}

// traced is the answers as the call log shows them: only the fields that are set.
func (a *Answers) traced() *pyjson.OrderedMap {
	answers := pyjson.NewOrderedMap()
	for _, k := range a.order {
		v := a.byKey[k]
		m := pyjson.NewOrderedMap()
		if v.Choice != nil {
			m.Set("choice", *v.Choice)
		}
		if len(v.Probabilities) > 0 {
			ps := pyjson.NewOrderedMap()
			for _, p := range v.Probabilities {
				ps.Set(p.Key, p.P)
			}
			m.Set("probabilities", ps)
		}
		for _, f := range []struct {
			name string
			v    *float64
		}{{"noul", v.Noul}, {"score", v.Score}, {"confidence", v.Confidence}} {
			if f.v != nil {
				m.Set(f.name, *f.v)
			}
		}
		answers.Set(k, m)
	}
	out := pyjson.NewOrderedMap()
	out.Set("answers", answers)
	usage := pyjson.NewOrderedMap()
	if a.InputTokens != 0 {
		usage.Set("input_tokens", a.InputTokens)
	}
	if a.output != 0 {
		usage.Set("output_tokens", a.output)
	}
	if usage.Len() > 0 {
		out.Set("usage", usage)
	}
	return out
}

// reader reads an answer body; the first field of another type than expected is its error.
type reader struct{ err error }

func (r *reader) fail(path string) {
	if r.err == nil {
		r.err = remote.Raise("ValidationError", "the decision model answered with an unexpected value in %s", path)
	}
}

func (r *reader) object(v any, path string) *pyjson.OrderedMap {
	if m, ok := v.(*pyjson.OrderedMap); ok {
		return m
	}
	r.fail(path)
	return pyjson.NewOrderedMap()
}

func (r *reader) number(v any, path string) *float64 {
	switch v := v.(type) {
	case nil:
		return nil
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
			return &f
		}
	case bool:
		f := 0.0
		if v {
			f = 1
		}
		return &f
	case float64:
		return &v
	default:
		if i, ok := pyval.BigInt(v); ok {
			f, _ := new(big.Float).SetInt(i).Float64()
			return &f
		}
	}
	r.fail(path)
	return nil
}

func (r *reader) text(v any, path string) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	if v != nil {
		r.fail(path)
	}
	return nil
}

func (r *reader) count(m *pyjson.OrderedMap, key, path string) int64 {
	v, ok := m.Get(key)
	if !ok {
		return 0
	}
	f := r.number(v, path)
	if f == nil {
		r.fail(path)
		return 0
	}
	return int64(*f)
}

func field(m *pyjson.OrderedMap, key string) any {
	v, _ := m.Get(key)
	return v
}

func (r *reader) usage(m *pyjson.OrderedMap, a *Answers, input string) {
	v, ok := m.Get("usage")
	if !ok {
		return
	}
	u := r.object(v, "usage")
	a.InputTokens = r.count(u, input, "usage."+input)
	if input == "input_tokens" {
		a.output = r.count(u, "output_tokens", "usage.output_tokens")
	}
}

func (r *reader) answers(m *pyjson.OrderedMap, a *Answers) {
	for key, v := range r.object(field(m, "answers"), "answers").All() {
		path := "answers." + key
		o := r.object(v, path)
		answer := Answer{Choice: r.text(field(o, "choice"), path+".choice"), Noul: r.number(field(o, "noul"), path+".noul"),
			Score: r.number(field(o, "score"), path+".score"), Confidence: r.number(field(o, "confidence"), path+".confidence")}
		if ps, ok := o.Get("probabilities"); ok {
			for k, p := range r.object(ps, path+".probabilities").All() {
				answer.Probabilities = append(answer.Probabilities, r.probability(k, p, path))
			}
		}
		a.set(key, answer)
	}
}

func (r *reader) probability(key string, v any, path string) Probability {
	p := r.number(v, path+".probabilities")
	if p == nil {
		r.fail(path + ".probabilities")
		return Probability{Key: key}
	}
	return Probability{key, *p}
}

// readAnswers reads the body of an answer in the provider's format.
func readAnswers(provider string, body any) (*Answers, error) {
	a, r := &Answers{}, &reader{}
	m := r.object(body, "the body")
	switch provider {
	case "openai":
		r.openAI(m, a)
	case "gemini":
		if f, ok := field(m, "prompt_feedback").(*pyjson.OrderedMap); ok {
			if reason := r.text(field(f, "block_reason"), "prompt_feedback.block_reason"); reason != nil && *reason != "" {
				return nil, &RefusedError{Msg: "decision model blocked the input: " + *reason}
			}
		}
		if _, ok := m.Get("answers"); ok {
			r.answers(m, a)
		}
		r.usage(m, a, "total_input_tokens")
	default:
		if provider == "cloudflare" {
			m = r.object(field(m, "result"), "result")
		}
		r.answers(m, a)
		r.usage(m, a, "input_tokens")
	}
	if r.err != nil {
		return nil, r.err
	}
	return a, nil
}

func (r *reader) openAI(m *pyjson.OrderedMap, a *Answers) {
	l, ok := field(m, "answers").([]any)
	if !ok {
		r.fail("answers")
	}
	for _, v := range l {
		o := r.object(v, "answers")
		name := r.text(field(o, "name"), "answers.name")
		if name == nil {
			r.fail("answers.name")
			return
		}
		path := "answers." + *name
		answer := Answer{Confidence: r.number(field(o, "confidence"), path+".confidence")}
		switch field(o, "type") {
		case "refusal":
			if r.err == nil {
				r.err = &RefusedError{Msg: "decision model refused to answer " + pyval.Repr(*name)}
			}
			return
		case "predicate":
			answer.Noul, answer.Confidence = r.number(field(o, "probability"), path+".probability"), nil
		case Choice:
			answer.Choice = r.text(field(o, "choice"), path+".choice")
			ps, _ := field(o, "probabilities").([]any)
			for _, p := range ps {
				po := r.object(p, path+".probabilities")
				value := field(po, "value")
				key, ok := value.(string)
				if !ok {
					key = fmt.Sprint(value)
				}
				answer.Probabilities = append(answer.Probabilities, r.probability(key, field(po, "probability"), path))
			}
		case Score:
			answer.Score = r.number(field(o, "score"), path+".score")
		default:
			r.fail(path + ".type")
		}
		a.set(*name, answer)
	}
	r.usage(m, a, "input_tokens")
}
