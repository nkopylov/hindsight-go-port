// Package config reads the server configuration from the process environment: env names,
// defaults, parsers and startup validation of Hindsight 1.3.0. Bank-overridable fields live in
// BankConfig, the rest in StaticConfig, so code that must go through the per-bank resolver cannot
// read a configurable value statically.
//
//go:generate go run ../../tools/configscan
package config

import (
	"encoding/json"
	"os"
	"strings"
)

// Config is the global configuration: server-level fields plus the env-derived defaults of the
// bank-overridable ones.
type Config struct {
	Static StaticConfig
	Bank   BankConfig
}

// JSON is a JSON value parsed from the environment, kept as its source text; nil means None.
type JSON = json.RawMessage

// Field describes one ported configuration field.
type Field struct {
	Name         string
	Env          string // first env variable its parser reads; "" when none
	Configurable bool
	Credential   bool
}

// ForcedOff are the feature flags the port keeps false whatever the environment says (DV-04).
var ForcedOff = []string{"enable_kb", "enable_file_upload_api", "enable_document_export_api", "enable_document_import_api"}

// Error is an invalid configuration, rejected at startup with the original message.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

// UnsupportedError is a valid configuration the port refuses at startup (DV-09, DV-19, DV-20).
type UnsupportedError struct{ Msg string }

func (e *UnsupportedError) Error() string { return "unsupported configuration: " + e.Msg }

// FromOS loads the configuration from the process environment.
func FromOS() (*Config, error) { return Load(os.Environ()) }

// Load parses environ (KEY=value entries, the last duplicate wins), validates it, forces the
// ForcedOff flags to false and refuses settings the port does not support.
func Load(environ []string) (*Config, error) {
	c, err := Parse(environ)
	if err != nil {
		return nil, err
	}
	c.forceOff()
	if err := checkSupported(c, environ); err != nil {
		return nil, err
	}
	passage, err := EmbeddingsSide(environ, PassageSide)
	if err != nil {
		return nil, err
	}
	if passage != nil {
		c.Static.useEmbeddingsOf(passage)
	}
	return c, nil
}

// Parse is Load without the port-specific steps (forced flags, refusals).
func Parse(environ []string) (*Config, error) {
	p := newParser(environ)
	c := &Config{}
	p.readPrelude()
	if p.err == nil {
		p.readFields(c)
	}
	if p.err != nil {
		return nil, p.err
	}
	p.sizeReflectBudget(c)
	for _, side := range []string{QuerySide, PassageSide} {
		if _, err := EmbeddingsSide(environ, side); err != nil {
			return nil, err
		}
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Config) forceOff() {
	c.Static.EnableKB = false
	c.Static.EnableFileUploadAPI = false
	c.Static.EnableDocumentExportAPI = false
	c.Static.EnableDocumentImportAPI = false
}

type parser struct {
	vars map[string]string
	read map[string]bool // the names looked up
	pre  prelude
	side string // the prefix whose variables win over HINDSIGHT_API_EMBEDDINGS_
	err  error
}

func newParser(environ []string) *parser {
	vars := make(map[string]string, len(environ))
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok {
			vars[k] = v
		}
	}
	return &parser{vars: vars, read: map[string]bool{}}
}

func (p *parser) fail(msg string) {
	if p.err == nil {
		p.err = &Error{Msg: msg}
	}
}

func (p *parser) failErr(err error) {
	if p.err != nil {
		return
	}
	if _, ok := err.(*UnsupportedError); ok {
		p.err = err
		return
	}
	p.fail(err.Error())
}

func (p *parser) failed() bool { return p.err != nil }
