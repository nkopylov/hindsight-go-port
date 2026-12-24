package admincli

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/cloudlogin"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/llm/chatgpt"
	"github.com/nkopylov/hindsight-go-port/internal/llm/oauthstore"
	"github.com/nkopylov/hindsight-go-port/internal/llm/xaioauth"
)

var (
	homeOption     = option{"--home", "", false}
	chatgptOptions = []option{homeOption, {"--port", "", false}, {"--no-browser", "", true}, {"--enable-plan-usage", "", true},
		{"--from-file", "", false}, {"--force", "", true}, {"--local-only", "", true}}
	cloudOptions = []option{homeOption, {"--port", "", false}, {"--no-browser", "", true}, {"--from-file", "", false}}
	xaiOptions   = []option{{"--token-path", "", false}}
)

// action is the subcommand of a sign-in command. allowed names the options of each one, besides --home.
func action(a args, allowed map[string][]string) (string, error) {
	name := a.positional[0]
	options, ok := allowed[name]
	if !ok {
		return "", &usageError{fmt.Sprintf("invalid choice: '%s'", name)}
	}
	for given := range a.values {
		if given != "home" && !slices.Contains(options, given) {
			return "", &usageError{fmt.Sprintf("'%s' has no option --%s", name, given)}
		}
	}
	for given := range a.flags {
		if !slices.Contains(options, given) {
			return "", &usageError{fmt.Sprintf("'%s' has no option --%s", name, given)}
		}
	}
	return name, nil
}

func port(a args, fallback int) (int, error) {
	v, ok := a.values["port"]
	if !ok {
		return fallback, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > 65535 {
		return 0, &usageError{fmt.Sprintf("argument --port: invalid port: '%s'", v)}
	}
	return n, nil
}

func (c *cli) fail(prefix string, err error) error {
	if err == nil {
		return nil
	}
	_, _ = fmt.Fprintf(c.errOut, "%s: %v\n", prefix, err)
	return exitError(1)
}

func (c *cli) say(line string) { c.echo("%s", line) }

func (c *cli) chatgpt(ctx context.Context, a args) error {
	name, err := action(a, map[string][]string{"login": {"port", "no-browser", "enable-plan-usage", "from-file", "force"},
		"status": nil, "logout": {"local-only"}})
	if err != nil {
		return err
	}
	home := a.values["home"]
	if home == "" {
		cfg, err := config.Load(c.environ)
		if err != nil {
			return err
		}
		if home, err = chatgpt.Home(&cfg.Static); err != nil {
			return err
		}
	} else if home, err = oauthstore.ExpandUser(home); err != nil {
		return err
	}
	login := chatgpt.NewCLI(home, clock.Real{}, c.say, c.openBrowser)
	if c.transport != nil {
		login.Client.Transport = c.transport
	}
	switch {
	case name == "status":
		lines, err := login.Status()
		for _, line := range lines {
			c.say(line)
		}
		return c.fail("error", err)
	case name == "logout":
		return c.fail("error", login.Logout(ctx, !a.flags["local-only"]))
	case a.values["from-file"] != "":
		source, err := oauthstore.ExpandUser(a.values["from-file"])
		if err != nil {
			return err
		}
		if login.SameFile(source) {
			_, _ = fmt.Fprintln(c.errOut, "Source is already the local credential file.")
			return exitError(1)
		}
		return c.fail("error", login.Import(ctx, source, a.flags["force"]))
	}
	p, err := port(a, chatgpt.DefaultPort)
	if err != nil {
		return err
	}
	if a.flags["no-browser"] {
		login.OpenBrowser = nil
	}
	account, planUsage, err := login.Login(ctx, p, a.flags["enable-plan-usage"])
	if err != nil {
		return c.fail("error", err)
	}
	c.echo("Signed in as %s; saved %s.", account, login.Path())
	if !planUsage {
		_, _ = fmt.Fprintf(c.errOut, "ChatGPT plan usage was not granted (%s missing); the chatgpt provider will refuse to run. "+
			"Run login --enable-plan-usage and allow plan usage.\n", chatgpt.PlanScope)
		return exitError(1)
	}
	return nil
}

func (c *cli) cloud(ctx context.Context, a args) error {
	name, err := action(a, map[string][]string{"login": {"port", "no-browser", "from-file"}, "status": nil, "logout": nil})
	if err != nil {
		return err
	}
	home := a.values["home"]
	if home == "" {
		home = "~/.hindsight/cloud"
	}
	if home, err = oauthstore.ExpandUser(home); err != nil {
		return err
	}
	login := &cloudlogin.CLI{Home: home, Clock: clock.Real{}, Say: c.say, OpenBrowser: c.openBrowser}
	switch {
	case name == "status":
		login.Status()
		return nil
	case name == "logout":
		return c.fail("error", login.Logout())
	case a.values["from-file"] != "":
		source, err := oauthstore.ExpandUser(a.values["from-file"])
		if err != nil {
			return err
		}
		return c.fail("error", login.Import(ctx, source))
	}
	p, err := port(a, 0)
	if err != nil {
		return err
	}
	if a.flags["no-browser"] {
		login.OpenBrowser = nil
	}
	return c.fail("error", login.Login(ctx, p))
}

func (c *cli) xaiOAuth(ctx context.Context, a args) error {
	if _, err := action(a, map[string][]string{"login": {"token-path"}}); err != nil {
		return err
	}
	cfg, err := config.Load(c.environ)
	if err != nil {
		return err
	}
	return c.fail("xai-oauth login failed", xaioauth.Login(ctx, &cfg.Static, a.values["token-path"], clock.Real{}, c.transport, c.say))
}
