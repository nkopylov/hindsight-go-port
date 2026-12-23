package config

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
)

const embeddingsPrefix = "HINDSIGHT_API_EMBEDDINGS_"

// The sides of split embeddings: QUERY embeds recall queries, PASSAGE everything a memory bank stores. KB_TEXT is
// the "text" provider of knowledge banks.
const (
	QuerySide   = "QUERY"
	PassageSide = "PASSAGE"
	KBTextSide  = "KB_TEXT"
)

func sidePrefix(side string) string { return "HINDSIGHT_API_" + side + "_EMBEDDINGS_" }

// EmbeddingsSide is the configuration one side builds its embeddings client from: the main one with
// each HINDSIGHT_API_<side>_EMBEDDINGS_<X> in place of HINDSIGHT_API_EMBEDDINGS_<X>, an empty value
// too. It is nil when environ has no such variable.
func EmbeddingsSide(environ []string, side string) (*StaticConfig, error) {
	prefix := sidePrefix(side)
	var unknown []string
	set := false
	for k := range newParser(environ).vars {
		if x, ok := strings.CutPrefix(k, prefix); ok {
			set = true
			if !embeddingsSetting(embeddingsPrefix + x) {
				unknown = append(unknown, k)
			}
		}
	}
	if !set {
		return nil, nil
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		return nil, &Error{Msg: fmt.Sprintf("Unknown %s embeddings variable(s) %s: each must be %s<X> for an existing %s<X>",
			strings.ToLower(side), strings.Join(unknown, ", "), prefix, embeddingsPrefix)}
	}
	c, err := read(environ, prefix)
	if err != nil {
		return nil, &Error{Msg: fmt.Sprintf("%s (read for the %s embeddings side, %s*)", err, strings.ToLower(side), prefix)}
	}
	return &c.Static, nil
}

// QueryEmbeddings is what embeds recall queries when a side is set, and nil when none is. The
// embeddings_* fields of Load's result are the passage side's.
func QueryEmbeddings(environ []string) (*StaticConfig, error) {
	query, err := EmbeddingsSide(environ, QuerySide)
	if query != nil || err != nil {
		return query, err
	}
	passage, err := EmbeddingsSide(environ, PassageSide)
	if passage == nil || err != nil {
		return nil, err
	}
	c, err := read(environ, "")
	if err != nil {
		return nil, err
	}
	return &c.Static, nil
}

func read(environ []string, side string) (*Config, error) {
	p, c := newParser(environ), &Config{}
	p.side = side
	p.readPrelude()
	if p.err == nil {
		p.readFields(c)
	}
	if p.err != nil {
		return nil, p.err
	}
	return c, c.validate()
}

// useEmbeddingsOf replaces every embeddings_* field of s with side's.
func (s *StaticConfig) useEmbeddingsOf(side *StaticConfig) {
	to, from := reflect.ValueOf(s).Elem(), reflect.ValueOf(side).Elem()
	for i := range to.NumField() {
		if strings.HasPrefix(to.Type().Field(i).Name, "Embeddings") {
			to.Field(i).Set(from.Field(i))
		}
	}
}

func embeddingsSetting(name string) bool {
	p := newParser(nil)
	p.readPrelude()
	p.readFields(&Config{})
	return p.read[name] || name == envEmbeddingsLitellmSdkOutputDimensions
}
