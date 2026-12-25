// Package marquee is a site-mode switch for Laravel for Go applications: the
// Go counterpart of rushing/laravel-marquee.
//
// A site is in one of five modes (live, soon, maintenance, preview, down). The
// mode is held in the database and read through the cache, so flipping it with
// `marquee:mode` takes effect on the next request with no redeploy. Install it
// in bootstrap/app.go:
//
//	laravel.Options{
//		Packages: []laravel.Package{marquee.New()},
//		Middleware: func(m *laravel.Middleware, cfg *config.Config) {
//			m.Web.Append(auth.Session[models.User]{})
//			m.Web.Append(marquee.Gate{})
//		},
//	}
package marquee

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/web"
)

//go:embed views
var views embed.FS

// Mode is a site mode.
type Mode string

// The five site modes.
const (
	// Live serves the site to everyone.
	Live Mode = "live"
	// Soon parks the site behind a "coming soon" page, answered 200.
	Soon Mode = "soon"
	// Maintenance answers 503 with Retry-After while work is under way.
	Maintenance Mode = "maintenance"
	// Preview keeps the site invite-only: a preview link lets a visitor in.
	Preview Mode = "preview"
	// Down answers 503 with Retry-After: the site is offline.
	Down Mode = "down"
)

// Modes lists every mode in order.
var Modes = []Mode{Live, Soon, Maintenance, Preview, Down}

// ParseMode returns the mode named s, or an error naming the valid modes.
func ParseMode(s string) (Mode, error) {
	m := Mode(strings.ToLower(strings.TrimSpace(s)))
	if slices.Contains(Modes, m) {
		return m, nil
	}

	return "", fmt.Errorf("unknown mode [%s]; expected one of: %s", s, modeList())
}

func modeList() string {
	names := make([]string, len(Modes))
	for i, m := range Modes {
		names[i] = string(m)
	}

	return strings.Join(names, "|")
}

// Gated reports whether the public is kept out in this mode.
func (m Mode) Gated() bool { return m != Live }

// Status is the HTTP status a gated visitor gets: 503 for maintenance and
// down, 200 otherwise.
func (m Mode) Status() int {
	if m == Maintenance || m == Down {
		return 503
	}

	return 200
}

// Config holds the switch's settings. [New] reads them from the environment
// and then applies the functions passed to it.
type Config struct {
	// Mode is the mode used when the database holds none yet, read from
	// MARQUEE_MODE. It defaults to live.
	Mode Mode
	// Secret is the bypass secret seeded with the first row, read from
	// MARQUEE_SECRET. A preview link needs one.
	Secret string
	// Retry is the Retry-After seconds for maintenance and down, read from
	// MARQUEE_RETRY. It defaults to 3600.
	Retry int
	// LiveEnvironments are the APP_ENV values that are always live, read from
	// the comma-separated MARQUEE_LIVE_ENVIRONMENTS. They default to local and
	// testing; set an empty list to gate every environment.
	LiveEnvironments []config.Environment
	// BypassPaths are request paths that are never gated; * matches any text.
	BypassPaths []string
	// AllowIPs are client IPs that are never gated, read from the
	// comma-separated MARQUEE_ALLOW_IPS. Off by default.
	AllowIPs []string
	// Staff reports whether the request's user may see the site in any mode,
	// such as signed-in staff. [Ability] adapts an authorization ability.
	Staff func(r *web.Request) bool
	// PreviewLinkTTL is how long a preview link from `marquee:mode` stays
	// valid. It defaults to 7 days.
	PreviewLinkTTL time.Duration
	// Table is the table holding the mode. It defaults to marquee_state.
	Table string
	// CacheKey is the cache key the mode is read through. It defaults to
	// marquee.state.
	CacheKey string
	// CacheTTL is how long a read is cached; a flip forgets it at once. It
	// defaults to 30 days.
	CacheTTL time.Duration
	// Cookie is the name of the bypass cookie. It defaults to marquee_bypass.
	Cookie string
}

// DefaultBypassPaths are the paths never gated unless Config.BypassPaths is
// replaced: health checks, webhooks and the preview route itself.
var DefaultBypassPaths = []string{
	"up", "marquee/preview", "health", "healthz",
	"stripe/webhook*", "webhooks/*", "horizon", "horizon/*",
}

// Marquee is the site-mode switch. Install it with [New] and reach it in a
// handler or command with [From].
type Marquee struct {
	cfg       Config
	configure []func(*Config)
	appName   string
	appEnv    config.Environment
}

// New returns the switch. Each configure function runs after the settings are
// read from the environment, so it may override any of them.
func New(configure ...func(*Config)) *Marquee {
	return &Marquee{configure: configure}
}

// Register implements laravel.Package.
func (m *Marquee) Register(app *laravel.Registrar) error {
	cfg, err := configFromEnv(app.Env())
	if err != nil {
		return err
	}
	for _, f := range m.configure {
		f(&cfg)
	}
	if _, err := ParseMode(string(cfg.Mode)); err != nil {
		return fmt.Errorf("marquee: MARQUEE_MODE: %w", err)
	}
	if cfg.Table == "" || cfg.CacheKey == "" || cfg.Cookie == "" {
		return fmt.Errorf("marquee: Table, CacheKey and Cookie must not be empty")
	}
	m.cfg = cfg
	if c := app.Config(); c != nil {
		m.appName, m.appEnv = c.App.Name, c.App.Env
	}

	files, err := fs.Sub(views, "views")
	if err != nil {
		return err
	}
	app.Views("marquee", files)
	app.Services(m)
	app.Migrations(migration(cfg.Table))
	app.Web(routes)
	app.Commands(commands()...)

	return nil
}

func configFromEnv(env *config.Env) (Config, error) {
	cfg := Config{
		Mode:             Mode(strings.ToLower(env.String("MARQUEE_MODE", string(Live)))),
		Secret:           env.String("MARQUEE_SECRET"),
		Retry:            env.Int("MARQUEE_RETRY", 3600),
		LiveEnvironments: []config.Environment{config.Local, config.Testing},
		BypassPaths:      slices.Clone(DefaultBypassPaths),
		AllowIPs:         env.List("MARQUEE_ALLOW_IPS"),
		PreviewLinkTTL:   7 * 24 * time.Hour,
		Table:            "marquee_state",
		CacheKey:         "marquee.state",
		CacheTTL:         30 * 24 * time.Hour,
		Cookie:           "marquee_bypass",
	}
	if _, ok := env.Lookup("MARQUEE_LIVE_ENVIRONMENTS"); ok {
		cfg.LiveEnvironments = nil
		for _, e := range env.List("MARQUEE_LIVE_ENVIRONMENTS") {
			cfg.LiveEnvironments = append(cfg.LiveEnvironments, config.Environment(e))
		}
	}

	return cfg, env.Err()
}

// From returns the switch installed in the application serving ctx.
func From(ctx context.Context) *Marquee {
	return laravel.ServicesOf[*Marquee](ctx)
}

// Config returns the switch's settings as Register resolved them.
func (m *Marquee) Config() Config { return m.cfg }

// ForcedLive reports whether the application's environment is always live.
func (m *Marquee) ForcedLive() bool {
	return slices.Contains(m.cfg.LiveEnvironments, m.appEnv)
}
