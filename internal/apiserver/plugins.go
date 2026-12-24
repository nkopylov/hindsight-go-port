package apiserver

import (
	"context"
	"net/http"

	"github.com/nkopylov/hindsight-go-port/internal/auth/apikey"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/engine"
	"github.com/nkopylov/hindsight-go-port/internal/metrics"
	"github.com/nkopylov/hindsight-go-port/internal/plugins"
)

// loadPlugins makes the sign-in and the plugins that environ names.
func loadPlugins(environ []string, cfg *config.Config) (apikey.Authenticator, *plugins.Set, error) {
	auth, err := apikey.FromEnv(environ, cfg.Static.DatabaseSchema)
	if err != nil {
		return nil, nil, err
	}
	set, err := plugins.Load(environ, auth)
	if err != nil {
		return nil, nil, err
	}
	cfg.LLMRequest = set.LLM
	return auth, set, nil
}

// startPlugins starts the plugins, then migrates the schemas of the tenants a sign-in plugin names.
func startPlugins(ctx context.Context, set *plugins.Set, auth apikey.Authenticator, eng *engine.Engine, h http.Handler) error {
	eng.HookTimer = metrics.Default().RecordValidatorPhase
	st := &eng.Config.Static
	eng.Defense, eng.Validator = set.Defense, set.Validator
	if err := set.Start(ctx, &plugins.Host{Handler: h, BasePath: st.BasePath, Pool: eng.Pool.Raw(), Provision: eng.Provision}); err != nil {
		return err
	}
	eng.Resolver.UseTenant(set.Tenant)
	if set.Tenant == nil || !st.RunMigrationsOnStartup {
		return nil
	}
	list, err := apikey.List(ctx, auth)
	if err != nil {
		return err
	}
	for _, t := range list {
		if t.Schema == "" || t.Schema == eng.Names.Configured {
			continue
		}
		if err := eng.Provision(ctx, t.Schema); err != nil {
			return err
		}
	}
	return nil
}
