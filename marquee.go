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
	"maps"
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

// Valid reports whether m is exactly one of [Modes]. A stored mode and a
// registry key must be valid as they are: ParseMode's trimming and
// lowercasing is for what a person types.
func (m Mode) Valid() bool { return slices.Contains(Modes, m) }

// ParseMode returns the mode named s, trimmed and lowercased, or an error
// naming the valid modes.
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

// Gated reports whether the public is kept out in this mode under
// [DefaultModes]. The gate reads [Config.Modes]; use [Marquee.Gated] for the
// registry in force.
func (m Mode) Gated() bool { return m != Live }

// Status is the HTTP status a gated visitor gets under [DefaultModes]: 503 for
// maintenance and down, 200 otherwise. The gate reads [Config.Modes].
func (m Mode) Status() int {
	if m == Maintenance || m == Down {
		return 503
	}

	return 200
}

// ModeConfig is how a mode behaves: the registry entry of laravel-marquee's
// config('marquee.modes').
type ModeConfig struct {
	// Gated keeps the public out: a visitor who is not let through gets View.
	Gated bool
	// View names the view a gated visitor gets, such as "marquee::soon" or a
	// view of the application's own. It receives a [Page].
	View string
	// Status is the HTTP status of the gate page.
	Status int
	// Retry is the Retry-After seconds sent with a 503 gate page, unless the
	// stored row holds its own. It is not sent with any other status, and
	// must not be negative.
	Retry int
	// NoIndex sends X-Robots-Tag: noindex with the gate page, and puts the
	// robots noindex meta tag in the package's own pages.
	NoIndex bool
}

// DefaultModes returns the registry the switch starts with: live open, soon
// and preview a 200 page, maintenance and down a 503 page with a Retry-After of
// 3600, and noindex on every gate page.
func DefaultModes() map[Mode]ModeConfig {
	return map[Mode]ModeConfig{
		Live:        {},
		Soon:        {Gated: true, View: "marquee::soon", Status: 200, NoIndex: true},
		Maintenance: {Gated: true, View: "marquee::maintenance", Status: 503, Retry: 3600, NoIndex: true},
		Preview:     {Gated: true, View: "marquee::preview", Status: 200, NoIndex: true},
		Down:        {Gated: true, View: "marquee::down", Status: 503, Retry: 3600, NoIndex: true},
	}
}

// Copy is the text a gate page shows for a mode.
type Copy struct {
	Title       string
	Heading     string
	Description string
}

// DefaultCopy returns the English copy of each gated mode, the same text as
// laravel-marquee's lang/en/gates.php. Laravel for Go has no translator, so
// [Config.Copy] is the one place to put another language's.
func DefaultCopy() map[Mode]Copy {
	return map[Mode]Copy{
		Soon:        {"Coming soon", "Something new is on its way.", "We're putting the finishing touches on it. Check back soon."},
		Maintenance: {"Down for maintenance", "We're doing a little maintenance.", "The site will be back shortly. Thanks for your patience."},
		Preview:     {"Invite only", "This preview is invite-only.", "Ask the team for an access link to take a look."},
		Down:        {"Be right back", "We'll be right back.", "The site is temporarily offline. Please try again in a few minutes."},
	}
}

// Config holds the switch's settings. [New] reads them from the environment
// and then applies the functions passed to it.
type Config struct {
	// Mode is the mode used when the database holds none yet, read from
	// MARQUEE_MODE. It defaults to live.
	Mode Mode
	// Secret is the bypass secret, read from MARQUEE_SECRET. It is seeded
	// with the first row and used on every read while the row's secret is
	// NULL, as laravel-marquee's `??` does; a stored empty secret turns the
	// bypass off. A preview link needs one.
	Secret string
	// Modes is the registry: each mode's view, status, Retry-After and
	// noindex. It starts as [DefaultModes]; change an entry to point a mode at
	// a view of the application's own. Every mode must have an entry.
	Modes map[Mode]ModeConfig
	// Copy is each gated mode's title, heading and description. It starts as
	// [DefaultCopy]; a mode left out keeps its default.
	Copy map[Mode]Copy
	// Lang is the gate page's html lang attribute. It defaults to en.
	Lang string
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
	// Connection names the database connection holding the table, read from
	// MARQUEE_DB_CONNECTION. Empty, the application's default. The package's
	// migrations make the table on it when `migrate` runs.
	Connection string
	// Table is the table holding the mode. It defaults to marquee_state.
	Table string
	// CacheStore names the cache store the mode is read through, read from
	// MARQUEE_CACHE_STORE. Empty, the application's default. On more than one
	// instance it must be a shared store, or a flip is not seen elsewhere
	// until the cached read expires.
	CacheStore string
	// CacheKey is the cache key the mode is read through. It defaults to
	// marquee.state.
	CacheKey string
	// CacheTTL is how long a read is cached; a flip forgets it at once in
	// CacheStore. It defaults to 30 days (laravel-marquee caches forever).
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
	mode, err := ParseMode(string(cfg.Mode))
	if err != nil {
		return fmt.Errorf("marquee: MARQUEE_MODE: %w", err)
	}
	cfg.Mode = mode
	if cfg.Table == "" || cfg.CacheKey == "" || cfg.Cookie == "" {
		return fmt.Errorf("marquee: Table, CacheKey and Cookie must not be empty")
	}
	if err := checkModes(cfg.Modes); err != nil {
		return err
	}
	copies := DefaultCopy()
	maps.Copy(copies, cfg.Copy)
	cfg.Copy = copies
	if cfg.Lang == "" {
		cfg.Lang = "en"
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
	app.Migrations(migrations(cfg.Connection, cfg.Table)...)
	app.Web(routes)
	app.Commands(commands()...)

	return nil
}

func configFromEnv(env *config.Env) (Config, error) {
	cfg := Config{
		Mode:             Mode(env.String("MARQUEE_MODE", string(Live))),
		Secret:           env.String("MARQUEE_SECRET"),
		Modes:            DefaultModes(),
		Copy:             DefaultCopy(),
		Lang:             "en",
		Connection:       env.String("MARQUEE_DB_CONNECTION"),
		CacheStore:       env.String("MARQUEE_CACHE_STORE"),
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

func checkModes(modes map[Mode]ModeConfig) error {
	for mode := range modes {
		if !mode.Valid() {
			return fmt.Errorf("marquee: Modes has a key %q that is not exactly one of: %s", mode, modeList())
		}
	}
	for _, mode := range Modes {
		mc, ok := modes[mode]
		if !ok {
			return fmt.Errorf("marquee: Modes has no entry for %s", mode)
		}
		if mc.Gated && (mc.View == "" || mc.Status < 100 || mc.Status > 599) {
			return fmt.Errorf("marquee: Modes[%s] is gated and needs a View and a Status", mode)
		}
		if mc.Retry < 0 {
			return fmt.Errorf("marquee: Modes[%s].Retry must not be negative, got %d", mode, mc.Retry)
		}
	}

	return nil
}

// From returns the switch installed in the application serving ctx.
func From(ctx context.Context) *Marquee {
	return laravel.ServicesOf[*Marquee](ctx)
}

// Config returns the switch's settings as Register resolved them.
func (m *Marquee) Config() Config { return m.cfg }

// Gated reports whether mode keeps the public out under the registry in force.
func (m *Marquee) Gated(mode Mode) bool { return m.cfg.Modes[mode].Gated }

// ForcedLive reports whether the application's environment is always live.
func (m *Marquee) ForcedLive() bool {
	return slices.Contains(m.cfg.LiveEnvironments, m.appEnv)
}
