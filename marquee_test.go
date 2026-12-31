package marquee_test

import (
	"context"
	"maps"
	"strconv"
	"testing"

	marquee "github.com/stephenr85/laravel-go-marquee"
	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/cache"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

type user struct {
	ID    int64
	Staff bool
}

func (u user) AuthIdentifier() string    { return strconv.FormatInt(u.ID, 10) }
func (u user) AuthPassword() string      { return "" }
func (u user) AuthRememberToken() string { return "" }

// gateEverywhere clears the live environments, since laraveltest runs with
// APP_ENV=testing, which is always live by default.
func gateEverywhere(c *marquee.Config) { c.LiveEnvironments = nil }

func newApp(t *testing.T, env map[string]string, configure ...func(*marquee.Config)) *laraveltest.Client {
	t.Helper()

	return newAppWith(t, env, nil, configure...)
}

// newAppWith is newApp with a change to the application's options.
func newAppWith(t *testing.T, env map[string]string, change func(*laravel.Options), configure ...func(*marquee.Config)) *laraveltest.Client {
	t.Helper()
	options, vars := appOptions(env, change, configure...)

	return laraveltest.New(t, options, laraveltest.Env(vars), laraveltest.RefreshDatabase)
}

// appOptions are newAppWith's options and environment.
func appOptions(env map[string]string, change func(*laravel.Options), configure ...func(*marquee.Config)) (laravel.Options, map[string]string) {
	vars := map[string]string{"DATABASE_URL": "sqlite::memory:", "APP_NAME": "Orchard"}
	maps.Copy(vars, env)
	options := laravel.Options{
		Drivers:  []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{marquee.New(append([]func(*marquee.Config){gateEverywhere}, configure...)...)},
		Middleware: func(m *laravel.Middleware, _ *config.Config) {
			m.Web.Append(auth.Session[user]{})
			m.Web.Append(marquee.Gate{})
		},
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/", func(r *web.Request) *web.Response { return web.Text("home") })
			route.Get("/up", func(r *web.Request) *web.Response { return web.Text("up") })
			route.Get("/webhooks/stripe", func(r *web.Request) *web.Response { return web.Text("hook") })
			route.Get("/coming", func(r *web.Request) *web.Response { return web.Text("coming") })
			for _, path := range []string{"/health", "/healthz", "/stripe/webhook", "/horizon", "/horizon/jobs", "/custom-open"} {
				route.Get(path, func(r *web.Request) *web.Response { return web.Text("open " + path) })
			}
		}},
	}
	if change != nil {
		change(&options)
	}

	return options, vars
}

func TestLiveByDefault(t *testing.T) {
	newApp(t, nil).Get("/").AssertOK().AssertSee("home").AssertHeaderMissing("X-Robots-Tag")
}

func TestEachMode(t *testing.T) {
	cases := []struct {
		mode    marquee.Mode
		status  int
		heading string
		retry   bool
	}{
		{marquee.Soon, 200, "Something new is on its way.", false},
		{marquee.Maintenance, 503, "We&#39;re doing a little maintenance.", true},
		{marquee.Preview, 200, "This preview is invite-only.", false},
		{marquee.Down, 503, "We&#39;ll be right back.", true},
	}
	for _, tc := range cases {
		t.Run(string(tc.mode), func(t *testing.T) {
			res := newApp(t, map[string]string{"MARQUEE_MODE": string(tc.mode)}).Get("/").
				AssertStatus(tc.status).
				AssertDontSee("home").
				AssertSee(tc.heading).
				AssertSee("Orchard").
				AssertSee(`data-marquee-gate="`+string(tc.mode)+`"`).
				AssertSee(`<meta name="robots" content="noindex">`).
				AssertViewIs("marquee::"+string(tc.mode)).
				AssertHeader("X-Robots-Tag", "noindex")
			if tc.retry {
				res.AssertHeader("Retry-After", "3600")
			} else {
				res.AssertHeaderMissing("Retry-After")
			}
		})
	}
}

func TestModeParsing(t *testing.T) {
	for _, m := range marquee.Modes {
		if got, err := marquee.ParseMode(" " + string(m) + " "); err != nil || got != m {
			t.Errorf("ParseMode(%q) = %q, %v", m, got, err)
		}
	}
	if _, err := marquee.ParseMode("closed"); err == nil {
		t.Error("ParseMode(closed) succeeded")
	}
}

func TestEnvSeedsTheRow(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "soon", "MARQUEE_SECRET": "s3cret"})
	client.Get("/").AssertOK()
	client.AssertDatabaseHas("marquee_state", db.Values{"id": 1, "mode": "soon", "secret": "s3cret"})
}

func TestStoredModeWinsOverEnv(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "down"})
	ctx := client.Context()
	if err := marquee.From(ctx).Set(ctx, marquee.Live, marquee.Options{}); err != nil {
		t.Fatal(err)
	}
	client.Get("/").AssertOK().AssertSee("home")
}

func TestLiveEnvironmentsAreNeverGated(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "down"}, func(c *marquee.Config) {
		c.LiveEnvironments = []config.Environment{config.Testing}
	})
	client.Get("/").AssertOK().AssertSee("home")
}

func TestLiveEnvironmentsFromEnv(t *testing.T) {
	vars := map[string]string{"DATABASE_URL": "sqlite::memory:", "MARQUEE_MODE": "down", "MARQUEE_LIVE_ENVIRONMENTS": "testing"}
	client := laraveltest.New(t, laravel.Options{
		Drivers:    []db.Driver{sqlite.Driver},
		Packages:   []laravel.Package{marquee.New()},
		Middleware: func(m *laravel.Middleware, _ *config.Config) { m.Web.Append(marquee.Gate{}) },
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/", func(r *web.Request) *web.Response { return web.Text("home") })
		}},
	}, laraveltest.Env(vars), laraveltest.RefreshDatabase)
	client.Get("/").AssertOK().AssertSee("home")
	client.Command("marquee:mode").AssertSuccessful().AssertOutputContains("Current marquee mode: live").AssertOutputContains("Stored mode:        down")
}

func TestBypassPaths(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "down"})
	client.Get("/up").AssertOK().AssertSee("up")
	client.Get("/webhooks/stripe").AssertOK().AssertSee("hook")
	client.Get("/").AssertServiceUnavailable()
}

func TestStaffBypass(t *testing.T) {
	staffOnly := marquee.Ability(func(_ context.Context, u *user) error {
		if !u.Staff {
			return auth.Deny("staff only")
		}
		return nil
	})
	client := newApp(t, map[string]string{"MARQUEE_MODE": "soon"}, func(c *marquee.Config) { c.Staff = staffOnly })

	client.ActingAs(&user{ID: 1, Staff: true}).Get("/").AssertOK().AssertSee("home")
	client.ActingAs(&user{ID: 2}).Get("/").AssertOK().AssertViewIs("marquee::soon")
	client.Get("/").AssertViewIs("marquee::soon")
}

func TestIPAllowList(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "maintenance", "MARQUEE_ALLOW_IPS": "203.0.113.9, 198.51.100.1"})
	client.WithIP("203.0.113.9").Get("/").AssertOK().AssertSee("home")
	client.WithIP("192.0.2.4").Get("/").AssertServiceUnavailable()
}

func TestPreviewLinkSetsTheBypassCookie(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "preview", "MARQUEE_SECRET": "s3cret"})
	client.Get("/").AssertViewIs("marquee::preview")

	ctx := client.Context()
	link, err := marquee.From(ctx).PreviewLink(ctx)
	if err != nil {
		t.Fatal(err)
	}
	client.WithoutRedirects().Get(link).AssertRedirect("/").AssertCookie("marquee_bypass", marquee.BypassToken("s3cret"))
	client.WithCookie("marquee_bypass", marquee.BypassToken("s3cret")).Get("/").AssertOK().AssertSee("home")

	client.WithCookie("marquee_bypass", "forged").Get("/").AssertViewIs("marquee::preview")
	client.WithCookie("marquee_bypass", marquee.BypassToken("other")).Get("/").AssertViewIs("marquee::preview")
	client.Get("/marquee/preview").AssertForbidden()
}

func TestSecretChangeRevokesTheCookie(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "preview", "MARQUEE_SECRET": "old"})
	client.Command("marquee:mode preview --secret=new").AssertSuccessful()
	client.WithCookie("marquee_bypass", marquee.BypassToken("old")).Get("/").AssertViewIs("marquee::preview")
	client.WithCookie("marquee_bypass", marquee.BypassToken("new")).Get("/").AssertOK().AssertSee("home")
}

func TestPreviewRouteWithoutSecretIs404(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "preview"})
	ctx := client.Context()
	link, err := marquee.From(ctx).PreviewLink(ctx)
	if err != nil {
		t.Fatal(err)
	}
	client.Get(link).AssertNotFound()
}

func TestPreviewRedirectsToStoredRedirect(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "preview", "MARQUEE_SECRET": "s3cret"})
	client.Command("marquee:preview --redirect=/coming").AssertSuccessful()
	ctx := client.Context()
	link, _ := marquee.From(ctx).PreviewLink(ctx)
	client.WithoutRedirects().Get(link).AssertRedirect("/coming")
}

func TestRedirectInsteadOfGatePage(t *testing.T) {
	client := newApp(t, nil)
	client.Command("marquee:mode down --redirect=/coming --retry=60").AssertSuccessful()
	// As laravel-marquee's: a redirect is sent as it is, with no Retry-After
	// and no noindex; the page it lands on carries them.
	client.WithoutRedirects().Get("/").
		AssertRedirect("/coming").
		AssertHeaderMissing("Retry-After").
		AssertHeaderMissing("X-Robots-Tag")
	client.Get("/coming").AssertServiceUnavailable().AssertViewIs("marquee::down").
		AssertHeader("Retry-After", "60").
		AssertHeader("X-Robots-Tag", "noindex")
}

func TestCommandsFlipTheMode(t *testing.T) {
	client := newApp(t, nil)
	client.Get("/").AssertOK().AssertSee("home")

	client.Command("marquee:mode soon").AssertSuccessful().AssertErrorOutputContains("Marquee mode → soon")
	client.Get("/").AssertOK().AssertViewIs("marquee::soon")

	client.Command("marquee:maintenance --retry=120").AssertSuccessful()
	client.Get("/").AssertServiceUnavailable().AssertHeader("Retry-After", "120")

	client.Command("marquee:preview --secret=abc").AssertSuccessful().AssertOutputContains("Preview link: ")
	client.Get("/").AssertViewIs("marquee::preview")

	client.Command("marquee:soon").AssertSuccessful()
	client.Get("/").AssertViewIs("marquee::soon")

	client.Command("marquee:live").AssertSuccessful()
	client.Get("/").AssertOK().AssertSee("home")
	client.AssertDatabaseHas("marquee_state", db.Values{"id": 1, "mode": "live", "secret": "abc", "retry": 120})
}

func TestModeCommandRefusesAnUnknownMode(t *testing.T) {
	client := newApp(t, nil)
	client.Command("marquee:mode closed").AssertFailed().AssertErrorOutputContains("live|soon|maintenance|preview|down")
	client.Get("/").AssertOK().AssertSee("home")
}

func TestModeCommandShowsStatus(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "soon", "MARQUEE_SECRET": "s3cret"})
	client.Command("marquee:mode").AssertSuccessful().
		AssertOutputContains("Current marquee mode: soon").
		AssertOutputContains("Gated to public:    yes").
		AssertOutputContains("Bypass secret set:  yes").
		AssertOutputContains("/marquee/preview?")
}

func TestFlipForgetsTheCachedMode(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "soon"})
	ctx := client.Context()
	client.Get("/").AssertViewIs("marquee::soon")

	// A write behind the switch's back is not seen: reads come from the cache.
	if _, err := db.Table("marquee_state").WhereEq("id", 1).Update(ctx, db.Values{"mode": "down"}); err != nil {
		t.Fatal(err)
	}
	client.Get("/").AssertOK().AssertViewIs("marquee::soon")

	// A flip forgets the cached read, so the next request sees it.
	if err := marquee.From(ctx).Set(ctx, marquee.Maintenance, marquee.Options{}); err != nil {
		t.Fatal(err)
	}
	client.Get("/").AssertServiceUnavailable().AssertViewIs("marquee::maintenance")

	// With the cache emptied, the mode is read back from the database.
	if err := cache.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	client.Get("/").AssertServiceUnavailable().AssertViewIs("marquee::maintenance")
}

func TestStartupRefusesAnUnknownEnvMode(t *testing.T) {
	_, err := laravel.New(laravel.Options{
		Config:   laraveltest.Config(),
		Env:      config.NewEnv(map[string]string{"MARQUEE_MODE": "closed"}),
		Packages: []laravel.Package{marquee.New()},
	})
	if err == nil {
		t.Fatal("startup accepted MARQUEE_MODE=closed")
	}
}
