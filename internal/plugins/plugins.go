// Package plugins makes the plugins the settings name and starts and stops them with the server.
package plugins

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/pluginreg"
	"github.com/nkopylov/hindsight-go-port/plugin"
)

// Set are the plugins in use, nil in a slot without one.
type Set struct {
	Tenant    plugin.Tenant
	LLM       plugin.LLMRequest
	Defense   plugin.MemoryDefense
	Validator plugin.OperationValidator
	HTTP      plugin.HTTP
	MCP       plugin.MCP

	started []any
}

// Load makes every plugin that environ names; auth is the sign-in already made from it.
func Load(environ []string, auth apikey.Authenticator) (*Set, error) {
	s := &Set{}
	if p, ok := auth.(*apikey.Plugin); ok {
		s.Tenant = p.Tenant
		name, _ := pluginreg.Settings(environ, pluginreg.Tenant)
		inUse(name, pluginreg.Tenant)
	}
	return s, errors.Join(
		load(environ, pluginreg.LLMRequest, &s.LLM), load(environ, pluginreg.MemoryDefense, &s.Defense),
		load(environ, pluginreg.OperationValidator, &s.Validator), load(environ, pluginreg.HTTP, &s.HTTP), load(environ, pluginreg.MCP, &s.MCP))
}

func load[T any](environ []string, slot string, to *T) error {
	name, settings := pluginreg.Settings(environ, slot)
	constructor, ok := pluginreg.Get(slot, name).(func(plugin.Settings) (T, error))
	if !ok {
		return nil
	}
	p, err := constructor(settings)
	if err != nil {
		return fmt.Errorf("%s=%s: %w", pluginreg.Env(slot), name, err)
	}
	*to = p
	inUse(name, slot)
	return nil
}

func inUse(name, slot string) {
	slog.Info(fmt.Sprintf("Plugin %s in use (%s)", name, pluginreg.Env(slot)))
}

// Start starts the plugins that want it, and stops those already started when one fails.
func (s *Set) Start(ctx context.Context, h plugin.Host) error {
	for _, p := range []any{s.Tenant, s.LLM, s.Defense, s.Validator, s.HTTP, s.MCP} {
		if p == nil {
			continue
		}
		if st, ok := p.(plugin.Starter); ok {
			if err := st.Start(ctx, h); err != nil {
				s.Stop(ctx)
				return fmt.Errorf("plugin %T did not start: %w", p, err)
			}
		}
		s.started = append(s.started, p)
	}
	return nil
}

// Stop stops the started plugins, the last one first.
func (s *Set) Stop(ctx context.Context) {
	for i := len(s.started) - 1; i >= 0; i-- {
		if st, ok := s.started[i].(plugin.Stopper); ok {
			if err := st.Stop(ctx); err != nil {
				slog.Warn(fmt.Sprintf("Plugin %T did not stop cleanly", s.started[i]), "error", err)
			}
		}
	}
	s.started = nil
}
