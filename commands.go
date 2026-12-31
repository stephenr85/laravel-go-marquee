package marquee

import (
	"context"
	"flag"
	"strconv"
	"strings"

	"go.laravel.com"
	"go.laravel.com/console"
	"go.laravel.com/urls"
)

func commands() []laravel.Command {
	return []laravel.Command{
		&modeCommand{},
		&modeCommand{alias: Live, about: "Open the site to everyone (alias for `marquee:mode live`)."},
		&modeCommand{alias: Soon, about: "Park the site behind the coming-soon page (alias for `marquee:mode soon`)."},
		&modeCommand{alias: Maintenance, about: "Put the site in maintenance (alias for `marquee:mode maintenance`)."},
		&modeCommand{alias: Preview, about: "Open an invite-only preview (alias for `marquee:mode preview`)."},
	}
}

// modeCommand is `marquee:mode [mode]`, or, with alias set, `marquee:<alias>`.
type modeCommand struct {
	alias    Mode
	about    string
	secret   *string
	retry    *int
	clear    bool
	redirect *string
}

func (c *modeCommand) Name() string {
	if c.alias != "" {
		return "marquee:" + string(c.alias)
	}

	return "marquee:mode"
}

func (c *modeCommand) Description() string {
	if c.alias != "" {
		return c.about
	}

	return "Show or flip the marquee site mode: instant, no redeploy."
}

func (c *modeCommand) Arguments() []laravel.Argument {
	if c.alias != "" {
		return nil
	}

	return []laravel.Argument{{Name: "mode", Description: "One of " + modeList()}}
}

func (c *modeCommand) Flags(flags *flag.FlagSet) {
	c.secret, c.retry, c.clear, c.redirect = nil, nil, false, nil
	flags.Func("secret", "Bypass secret for preview links (empty clears it)", func(v string) error {
		c.secret = &v
		return nil
	})
	flags.Func("retry", "Retry-After seconds a 503 gate page sends (empty clears it to the mode's)", func(v string) error {
		if v == "" {
			c.retry, c.clear = nil, true
			return nil
		}
		n, err := strconv.Atoi(v)
		c.retry, c.clear = &n, false
		return err
	})
	flags.Func("redirect", "Send gated traffic to this path instead of the gate page (empty clears it)", func(v string) error {
		c.redirect = &v
		return nil
	})
}

func (c *modeCommand) Run(ctx context.Context, out *console.Console) error {
	m := From(ctx)
	arg := string(c.alias)
	if arg == "" && len(out.Args) > 0 {
		arg = out.Args[0]
	}
	if arg == "" {
		return c.status(ctx, m, out)
	}
	mode, err := ParseMode(arg)
	if err != nil {
		out.Error(strings.ToUpper(err.Error()[:1]) + err.Error()[1:] + ".")
		return console.Exit(1)
	}
	if err := m.Set(ctx, mode, Options{Secret: c.secret, Retry: c.retry, ClearRetry: c.clear, Redirect: c.redirect}); err != nil {
		return err
	}
	out.Successf("Marquee mode → %s", mode)
	if m.ForcedLive() {
		out.Warnf("APP_ENV %s is always live (MARQUEE_LIVE_ENVIRONMENTS); the stored mode takes effect elsewhere.", m.appEnv)
	}
	if state, err := m.State(ctx); err == nil && m.Gated(mode) && state.Secret != "" {
		out.Line("  Preview link: " + m.previewLink(ctx))
	}

	return nil
}

func (c *modeCommand) status(ctx context.Context, m *Marquee, out *console.Console) error {
	state, err := m.State(ctx)
	if err != nil {
		return err
	}
	mode, _ := m.Mode(ctx)
	yes := map[bool]string{true: "yes", false: "no"}
	staff, ips := "off", "off"
	if m.cfg.Staff != nil {
		staff = "on"
	}
	if len(m.cfg.AllowIPs) > 0 {
		ips = strings.Join(m.cfg.AllowIPs, ", ")
	}
	out.Line("Current marquee mode: " + string(mode))
	if mode != state.Mode {
		out.Line("  Stored mode:        " + string(state.Mode) + " (APP_ENV " + string(m.appEnv) + " is always live)")
	}
	out.Line("  Gated to public:    " + yes[m.Gated(mode)])
	out.Line("  Staff bypass:       " + staff)
	out.Line("  IP allowlist:       " + ips)
	out.Line("  Bypass secret set:  " + yes[state.Secret != ""])
	if state.Secret != "" {
		out.Line("  Preview link:       " + m.previewLink(ctx))
	}

	return nil
}

// PreviewLink returns a signed link that lets its visitor past the gate,
// valid for Config.PreviewLinkTTL.
func (m *Marquee) PreviewLink(ctx context.Context) (string, error) {
	return urls.TemporarySignedRoute(ctx, PreviewRoute, m.cfg.PreviewLinkTTL)
}

func (m *Marquee) previewLink(ctx context.Context) string {
	link, err := m.PreviewLink(ctx)
	if err != nil {
		return "(no link: " + err.Error() + ")"
	}

	return link
}
