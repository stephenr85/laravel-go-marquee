package marquee_test

// The cases laravel-marquee's suite has and v0.1.0's lacked (marquee 02).

import (
	"path/filepath"
	"strconv"
	"testing"
	"testing/fstest"
	"time"

	marquee "github.com/stephenr85/laravel-go-marquee"
	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/cache"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/inertia"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/schema"
	"go.laravel.com/web"
)

var gatedModes = []marquee.Mode{marquee.Soon, marquee.Maintenance, marquee.Preview, marquee.Down}

func TestSecretFallsBackToTheEnvironmentOnEveryRead(t *testing.T) {
	// The row was seeded before MARQUEE_SECRET was set: it holds no secret.
	client := newApp(t, map[string]string{"MARQUEE_MODE": "preview", "MARQUEE_SECRET": "late"})
	ctx := client.Context()
	client.Get("/").AssertViewIs("marquee::preview")
	if _, err := db.Table("marquee_state").WhereEq("id", 1).Update(ctx, db.Values{"secret": nil}); err != nil {
		t.Fatal(err)
	}
	if err := cache.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	link, err := marquee.From(ctx).PreviewLink(ctx)
	if err != nil {
		t.Fatal(err)
	}
	client.WithoutRedirects().Get(link).AssertRedirect("/").AssertCookie("marquee_bypass", marquee.BypassToken("late"))
	client.WithCookie("marquee_bypass", marquee.BypassToken("late")).Get("/").AssertOK().AssertSee("home")
	client.Command("marquee:mode").AssertSuccessful().AssertOutputContains("Bypass secret set:  yes")

	// A stored secret wins over the environment's.
	client.Command("marquee:mode preview --secret=stored").AssertSuccessful()
	client.WithCookie("marquee_bypass", marquee.BypassToken("late")).Get("/").AssertViewIs("marquee::preview")
	client.WithCookie("marquee_bypass", marquee.BypassToken("stored")).Get("/").AssertOK()

	// Clearing the stored secret falls back to the environment's again.
	client.Command("marquee:mode preview --secret=").AssertSuccessful()
	client.WithCookie("marquee_bypass", marquee.BypassToken("late")).Get("/").AssertOK()
}

func TestPreviewRouteWithNoSecretAnywhereIs404(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "soon"})
	ctx := client.Context()
	link, _ := marquee.From(ctx).PreviewLink(ctx)
	client.Get(link).AssertNotFound()
}

func TestRetryIsTheStoredValueThenTheRegistrys(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "down"}, func(c *marquee.Config) {
		mc := c.Modes[marquee.Down]
		mc.Retry = 900
		c.Modes[marquee.Down] = mc
	})
	client.Get("/").AssertServiceUnavailable().AssertHeader("Retry-After", "900")
	client.Command("marquee:mode maintenance").AssertSuccessful()
	client.Get("/").AssertServiceUnavailable().AssertHeader("Retry-After", "3600")
	client.Command("marquee:mode down --retry=60").AssertSuccessful()
	client.Get("/").AssertServiceUnavailable().AssertHeader("Retry-After", "60")
}

func TestCacheStoreOfItsOwn(t *testing.T) {
	client := newAppWith(t, map[string]string{"MARQUEE_MODE": "soon", "MARQUEE_CACHE_STORE": "shared"}, func(o *laravel.Options) {
		o.CacheStores = map[string]cache.Store{"shared": cache.NewMemoryStore()}
	})
	ctx := client.Context()
	client.Get("/").AssertViewIs("marquee::soon")

	if ok, err := cache.Use("shared").Has(ctx, "marquee.state"); err != nil || !ok {
		t.Fatalf("the shared store holds no read: %v, %v", ok, err)
	}
	if ok, _ := cache.Has(ctx, "marquee.state"); ok {
		t.Fatal("the read went to the application's default store")
	}

	// A flip forgets the read in the switch's own store.
	client.Command("marquee:live").AssertSuccessful()
	client.Get("/").AssertOK().AssertSee("home")
}

func TestDatabaseConnectionOfItsOwn(t *testing.T) {
	dir := t.TempDir()
	options, vars := appOptions(map[string]string{
		"DATABASE_URL":          "sqlite://" + filepath.Join(dir, "app.sqlite"),
		"MARQUEE_MODE":          "soon",
		"MARQUEE_DB_CONNECTION": "marquee",
	}, func(o *laravel.Options) {
		o.Configure = func(cfg *config.Config, _ *config.Env) {
			cfg.Database.Connections = map[string]config.Connection{"marquee": {URL: "sqlite://" + filepath.Join(dir, "marquee.sqlite")}}
		}
	})
	// No RefreshDatabase: the app's own `migrate`, as a deploy runs it.
	client := laraveltest.New(t, options, laraveltest.Env(vars))
	client.Command("migrate --force").AssertSuccessful()
	ctx := client.Context()

	own := db.Connection(ctx, "marquee")
	if ok, err := schema.HasTable(own, "marquee_state"); err != nil || !ok {
		t.Fatalf("no marquee_state on the marquee connection: %v, %v", ok, err)
	}
	if ok, err := schema.HasTable(ctx, "marquee_state"); err != nil || ok {
		t.Fatalf("marquee_state on the default connection: %v, %v", ok, err)
	}
	// migrate records the package's migrations with the app's, on the default.
	client.AssertDatabaseHas("migrations", db.Values{"migration": "2026_12_31_000000_converge_marquee_state_table"})

	client.Get("/").AssertViewIs("marquee::soon")
	client.Command("marquee:mode maintenance --retry=30").AssertSuccessful()
	client.Get("/").AssertServiceUnavailable().AssertHeader("Retry-After", "30")
	row, err := db.Table("marquee_state").WhereEq("id", 1).First[struct {
		Mode  string `db:"mode"`
		Retry int    `db:"retry"`
	}](own)
	if err != nil || row.Mode != "maintenance" || row.Retry != 30 {
		t.Fatalf("row on the marquee connection = %+v, %v", row, err)
	}

	// A second migrate finds nothing to do.
	client.Command("migrate --force").AssertSuccessful()
}

func TestRegistryDrivesTheViewAndTheStatus(t *testing.T) {
	views := fstest.MapFS{"custom-soon.html": {Data: []byte(`CUSTOM SOON SPLASH {{.Heading}}`)}}
	client := newAppWith(t, map[string]string{"MARQUEE_MODE": "soon"}, func(o *laravel.Options) { o.Views = views }, func(c *marquee.Config) {
		c.Modes[marquee.Soon] = marquee.ModeConfig{Gated: true, View: "custom-soon", Status: 202}
		c.Modes[marquee.Down] = marquee.ModeConfig{Gated: true, View: "marquee::maintenance", Status: 503, Retry: 120, NoIndex: true}
	})
	client.Get("/").AssertStatus(202).AssertViewIs("custom-soon").
		AssertSee("CUSTOM SOON SPLASH Something new is on its way.").
		AssertHeaderMissing("X-Robots-Tag").
		AssertHeaderMissing("Retry-After")

	client.Command("marquee:mode down").AssertSuccessful()
	client.Get("/").AssertServiceUnavailable().AssertViewIs("marquee::maintenance").
		AssertHeader("Retry-After", "120").
		AssertHeader("X-Robots-Tag", "noindex")
}

func TestAnUngatedModeInTheRegistryLetsEveryoneIn(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "preview"}, func(c *marquee.Config) {
		c.Modes[marquee.Preview] = marquee.ModeConfig{}
	})
	client.Get("/").AssertOK().AssertSee("home")
	client.Command("marquee:mode").AssertSuccessful().AssertOutputContains("Gated to public:    no")
}

func TestStartupRefusesABadRegistry(t *testing.T) {
	cases := map[string]func(*marquee.Config){
		"a mode left out":      func(c *marquee.Config) { delete(c.Modes, marquee.Down) },
		"a gated mode no view": func(c *marquee.Config) { c.Modes[marquee.Soon] = marquee.ModeConfig{Gated: true, Status: 200} },
		"an unknown mode":      func(c *marquee.Config) { c.Modes["closed"] = marquee.ModeConfig{} },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := laravel.New(laravel.Options{
				Config:   laraveltest.Config(),
				Env:      config.NewEnv(map[string]string{}),
				Packages: []laravel.Package{marquee.New(change)},
			})
			if err == nil {
				t.Fatal("startup accepted the registry")
			}
		})
	}
}

func TestAnUnknownStoredModeFailsLoudly(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "soon"})
	ctx := client.Context()
	client.Get("/").AssertViewIs("marquee::soon")
	if _, err := db.Table("marquee_state").WhereEq("id", 1).Update(ctx, db.Values{"mode": "closed"}); err != nil {
		t.Fatal(err)
	}
	if err := cache.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	client.Get("/").AssertStatus(500).AssertDontSee("home")
	if _, err := marquee.From(ctx).Mode(ctx); err == nil {
		t.Fatal("Mode read a stored mode of closed")
	}
	// Bypass paths do not read the store, and a flip replaces the bad value.
	client.Get("/up").AssertOK()
	client.Command("marquee:live").AssertSuccessful()
	client.Get("/").AssertOK().AssertSee("home")
}

func TestGateAnswersBeforeTheInertiaShell(t *testing.T) {
	views := fstest.MapFS{"app.html": {Data: []byte(`<head>{{.Head}}</head><body>{{.Body}}</body>`)}}
	client := newAppWith(t, map[string]string{"MARQUEE_MODE": "soon"}, func(o *laravel.Options) {
		o.Views = views
		o.Middleware = func(m *laravel.Middleware, _ *config.Config) {
			m.Web.Append(auth.Session[user]{})
			m.Web.Append(marquee.Gate{})
			m.Web.Append(inertia.Middleware{Version: func(*web.Request) string { return "v1" }})
		}
		o.Routes = laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/", func(r *web.Request) *web.Response { return inertia.Render("Home") })
		}}
	})
	client.Get("/").AssertOK().AssertViewIs("marquee::soon").
		AssertSee(`data-marquee-gate="soon"`).
		AssertDontSee(`id="app"`).
		AssertDontSee(`data-page`)

	client.Command("marquee:live").AssertSuccessful()
	client.Get("/").AssertOK().AssertSee(`<div id="app">`)
}

func TestEscapePathsInEveryGatedMode(t *testing.T) {
	client := newApp(t, nil)
	for _, mode := range gatedModes {
		client.Command("marquee:mode " + string(mode)).AssertSuccessful()
		client.Get("/up").AssertOK().AssertSee("up")
		for _, path := range []string{"/health", "/healthz", "/stripe/webhook", "/horizon", "/horizon/jobs"} {
			client.Get(path).AssertOK().AssertSee("open " + path)
		}
		client.Get("/webhooks/stripe").AssertOK().AssertSee("hook")
		client.Get("/").AssertViewIs("marquee::" + string(mode)).AssertDontSee("home")
	}
}

func TestAnAppAddsEscapePathsWithoutReplacingTheDefaults(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "soon"}, func(c *marquee.Config) {
		c.BypassPaths = append(c.BypassPaths, "custom-open")
	})
	client.Get("/custom-open").AssertOK().AssertSee("open /custom-open")
	client.Get("/health").AssertOK().AssertSee("open /health")
	client.Get("/").AssertViewIs("marquee::soon")
}

func TestBypassCookieHoldsAcrossRequests(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "soon", "MARQUEE_SECRET": "shh"})
	ctx := client.Context()
	link, _ := marquee.From(ctx).PreviewLink(ctx)
	res := client.WithoutRedirects().Get(link).AssertRedirect("/")
	c := res.Cookie("marquee_bypass")
	if c == nil {
		t.Fatal("no bypass cookie")
	}
	if c.MaxAge < int((365 * 24 * time.Hour).Seconds()) {
		t.Fatalf("the bypass cookie lasts %ds, not a durable cookie", c.MaxAge)
	}

	// The client's jar now holds the cookie, as a browser's would.
	for range 3 {
		client.Get("/").AssertOK().AssertSee("home")
		client.Get("/coming").AssertOK().AssertSee("coming")
	}
	// A flip to another gated mode keeps the cookie good: the secret is unchanged.
	client.Command("marquee:mode down").AssertSuccessful()
	client.Get("/").AssertOK().AssertSee("home")
	// Without it, the same request meets the gate.
	client.WithCookie("marquee_bypass", "").Get("/").AssertServiceUnavailable()
}

func TestSecretAndRetryFlagsInEveryCommand(t *testing.T) {
	commands := []string{"marquee:mode down", "marquee:live", "marquee:soon", "marquee:maintenance", "marquee:preview"}
	client := newApp(t, nil)
	for i, command := range commands {
		secret, retry := "s"+strconv.Itoa(i), 100+i
		client.Command(command + " --secret=" + secret + " --retry=" + strconv.Itoa(retry)).AssertSuccessful()
		client.AssertDatabaseHas("marquee_state", db.Values{"id": 1, "secret": secret, "retry": retry})
	}
	client.Command("marquee:maintenance --retry=-1").AssertFailed()
	client.Command("marquee:maintenance --retry=soon").AssertFailed()
}

func TestCopyIsOverriddenInOnePlaceAndEscaped(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "soon"}, func(c *marquee.Config) {
		c.Lang = "fr"
		c.Copy = map[marquee.Mode]marquee.Copy{
			marquee.Soon: {Title: "Bientôt", Heading: `<script>"a'b" & text</script>`, Description: "Revenez bientôt."},
		}
	})
	client.Get("/").AssertOK().
		AssertSee(`<html lang="fr">`).
		AssertSee("<title>Bientôt · Orchard</title>").
		AssertSee(`<h1>&lt;script&gt;&#34;a&#39;b&#34; &amp; text&lt;/script&gt;</h1>`).
		AssertSee("Revenez bientôt.")

	// A mode the app left out keeps its default copy.
	client.Command("marquee:mode down").AssertSuccessful()
	client.Get("/").AssertServiceUnavailable().AssertSee("We&#39;ll be right back.")
}

func TestEnglishGateByDefault(t *testing.T) {
	for _, mode := range gatedModes {
		c := marquee.DefaultCopy()[mode]
		newApp(t, map[string]string{"MARQUEE_MODE": string(mode)}).Get("/").
			AssertSee(`<html lang="en">`).
			AssertSee("<title>" + c.Title + " · Orchard</title>")
	}
}

func TestACustomViewIgnoresTheCopy(t *testing.T) {
	views := fstest.MapFS{"custom-soon.html": {Data: []byte(`<p>CUSTOM SOON SPLASH</p>`)}}
	client := newAppWith(t, map[string]string{"MARQUEE_MODE": "soon"}, func(o *laravel.Options) { o.Views = views }, func(c *marquee.Config) {
		c.Lang = "fr"
		c.Copy = map[marquee.Mode]marquee.Copy{marquee.Soon: {Heading: "Bientôt"}}
		mc := c.Modes[marquee.Soon]
		mc.View = "custom-soon"
		c.Modes[marquee.Soon] = mc
	})
	res := client.Get("/").AssertOK().AssertHeader("X-Robots-Tag", "noindex")
	if body := res.Body; body != `<p>CUSTOM SOON SPLASH</p>` {
		t.Fatalf("custom view body = %q", body)
	}
}

// setRow writes values to the stored row behind the switch's back and empties
// the cache, so the next read is a cold one.
func setRow(t *testing.T, client *laraveltest.Client, values db.Values) {
	t.Helper()
	ctx := client.Context()
	if _, err := db.Table("marquee_state").WhereEq("id", 1).Update(ctx, values); err != nil {
		t.Fatal(err)
	}
	if err := cache.Flush(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestANoncanonicalStoredModeFailsOnColdAndCachedReads(t *testing.T) {
	for _, stored := range []string{"DOWN", " soon ", "Live"} {
		t.Run(stored, func(t *testing.T) {
			client := newApp(t, map[string]string{"MARQUEE_MODE": "soon"})
			ctx := client.Context()
			client.Get("/").AssertViewIs("marquee::soon")

			setRow(t, client, db.Values{"mode": stored})
			client.Get("/").AssertStatus(500).AssertDontSee("home")
			client.Get("/").AssertStatus(500).AssertDontSee("home")

			// A cache entry holding the same value fails the same way.
			if err := cache.Put(ctx, "marquee.state", map[string]any{"v": 2, "mode": stored}, time.Hour); err != nil {
				t.Fatal(err)
			}
			client.Get("/").AssertStatus(500).AssertDontSee("home")

			client.Command("marquee:mode maintenance").AssertSuccessful()
			client.Get("/").AssertServiceUnavailable().AssertViewIs("marquee::maintenance")
		})
	}
}

func TestModesAreStoredCanonical(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": " Soon "})
	ctx := client.Context()
	client.Get("/").AssertViewIs("marquee::soon")
	client.AssertDatabaseHas("marquee_state", db.Values{"id": 1, "mode": "soon"})

	if err := marquee.From(ctx).Set(ctx, "DOWN", marquee.Options{}); err != nil {
		t.Fatal(err)
	}
	client.AssertDatabaseHas("marquee_state", db.Values{"id": 1, "mode": "down"})
	client.Get("/").AssertServiceUnavailable().AssertViewIs("marquee::down")

	client.Command("marquee:mode PREVIEW").AssertSuccessful()
	client.AssertDatabaseHas("marquee_state", db.Values{"id": 1, "mode": "preview"})
}

func TestANegativeStoredRetryIsNeverSent(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "down"})
	client.Get("/").AssertServiceUnavailable()
	setRow(t, client, db.Values{"retry": -5})
	client.Get("/").AssertServiceUnavailable().AssertHeader("Retry-After", "3600")
	setRow(t, client, db.Values{"retry": 0})
	client.Get("/").AssertServiceUnavailable().AssertHeader("Retry-After", "0")
}

func TestAnEmptyRetryFlagClearsTheStoredRetry(t *testing.T) {
	client := newApp(t, nil)

	client.Command("marquee:mode down --retry=60").AssertSuccessful()
	client.Get("/").AssertServiceUnavailable().AssertHeader("Retry-After", "60")
	client.Command("marquee:mode down --retry=").AssertSuccessful()
	client.AssertDatabaseHas("marquee_state", db.Values{"id": 1, "retry": nil})
	client.Get("/").AssertServiceUnavailable().AssertHeader("Retry-After", "3600")

	// Zero stays an explicit retry; the alias clears the same way.
	client.Command("marquee:maintenance --retry=0").AssertSuccessful()
	client.Get("/").AssertServiceUnavailable().AssertHeader("Retry-After", "0")
	client.Command("marquee:maintenance").AssertSuccessful()
	client.Get("/").AssertHeader("Retry-After", "0")
	client.Command("marquee:maintenance --retry=").AssertSuccessful()
	client.AssertDatabaseHas("marquee_state", db.Values{"id": 1, "retry": nil})
	client.Get("/").AssertServiceUnavailable().AssertHeader("Retry-After", "3600")

	ctx := client.Context()
	n := 5
	if err := marquee.From(ctx).Set(ctx, marquee.Down, marquee.Options{Retry: &n, ClearRetry: true}); err == nil {
		t.Fatal("Set took Retry and ClearRetry together")
	}
}

func TestAStoredEmptySecretTurnsTheBypassOff(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "preview", "MARQUEE_SECRET": "env"})
	ctx := client.Context()
	envCookie := marquee.BypassToken("env")
	client.WithCookie("marquee_bypass", envCookie).Get("/").AssertOK().AssertSee("home")

	setRow(t, client, db.Values{"secret": ""})
	for range 2 { // a cold read, then a cached one
		client.WithCookie("marquee_bypass", envCookie).Get("/").AssertViewIs("marquee::preview")
	}
	link, _ := marquee.From(ctx).PreviewLink(ctx)
	client.WithCookie("marquee_bypass", "").Get(link).AssertNotFound()
	client.Command("marquee:mode").AssertSuccessful().AssertOutputContains("Bypass secret set:  no")

	// NULL falls back again.
	setRow(t, client, db.Values{"secret": nil})
	for range 2 {
		client.WithCookie("marquee_bypass", envCookie).Get("/").AssertOK().AssertSee("home")
	}
}

func TestACacheEntryFromV010IsReadAgain(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_MODE": "preview", "MARQUEE_SECRET": "env"})
	ctx := client.Context()
	client.Get("/").AssertViewIs("marquee::preview")
	// v0.1.0 cached a State: a NULL secret read as "", and no version.
	if err := cache.Put(ctx, "marquee.state", map[string]any{"mode": "preview", "secret": ""}, time.Hour); err != nil {
		t.Fatal(err)
	}
	client.WithCookie("marquee_bypass", marquee.BypassToken("env")).Get("/").AssertOK().AssertSee("home")
}

func TestThePackagedPagesRobotsMetaFollowsNoIndex(t *testing.T) {
	newApp(t, map[string]string{"MARQUEE_MODE": "soon"}).Get("/").
		AssertSee(`<meta name="robots" content="noindex">`).
		AssertHeader("X-Robots-Tag", "noindex")

	client := newApp(t, map[string]string{"MARQUEE_MODE": "soon"}, func(c *marquee.Config) {
		mc := c.Modes[marquee.Soon]
		mc.NoIndex = false
		c.Modes[marquee.Soon] = mc
	})
	client.Get("/").AssertOK().AssertViewIs("marquee::soon").
		AssertDontSee(`name="robots"`).
		AssertHeaderMissing("X-Robots-Tag")
}

func TestStartupRefusesANoncanonicalKeyOrANegativeRetry(t *testing.T) {
	cases := map[string]func(*marquee.Config){
		"an upper-case key": func(c *marquee.Config) { c.Modes["DOWN"] = c.Modes[marquee.Down] },
		"a negative retry": func(c *marquee.Config) {
			mc := c.Modes[marquee.Maintenance]
			mc.Retry = -1
			c.Modes[marquee.Maintenance] = mc
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := laravel.New(laravel.Options{
				Config:   laraveltest.Config(),
				Env:      config.NewEnv(map[string]string{}),
				Packages: []laravel.Package{marquee.New(change)},
			})
			if err == nil {
				t.Fatal("startup accepted the registry")
			}
		})
	}
}

// englishCopy is laravel-marquee's lang/en/gates.php, written out here rather
// than read from DefaultCopy, as the page should render it.
var englishCopy = map[marquee.Mode][3]string{
	marquee.Soon:        {"Coming soon", "Something new is on its way.", "We&#39;re putting the finishing touches on it. Check back soon."},
	marquee.Maintenance: {"Down for maintenance", "We&#39;re doing a little maintenance.", "The site will be back shortly. Thanks for your patience."},
	marquee.Preview:     {"Invite only", "This preview is invite-only.", "Ask the team for an access link to take a look."},
	marquee.Down:        {"Be right back", "We&#39;ll be right back.", "The site is temporarily offline. Please try again in a few minutes."},
}

func TestEveryGatedModeShowsTheEnglishCopy(t *testing.T) {
	for _, mode := range gatedModes {
		want := englishCopy[mode]
		newApp(t, map[string]string{"MARQUEE_MODE": string(mode)}).Get("/").
			AssertSee(`<html lang="en">`).
			AssertSee("<title>" + want[0] + " · Orchard</title>").
			AssertSee("<h1>" + want[1] + "</h1>").
			AssertSee("<p>" + want[2] + "</p>")
	}
}

var frenchCopy = map[marquee.Mode]marquee.Copy{
	marquee.Soon:        {Title: "Bientôt", Heading: "Quelque chose arrive.", Description: "Revenez bientôt."},
	marquee.Maintenance: {Title: "En maintenance", Heading: "Petite maintenance en cours.", Description: "Le site revient vite."},
	marquee.Preview:     {Title: "Sur invitation", Heading: "Aperçu privé.", Description: "Demandez un lien à l’équipe."},
	marquee.Down:        {Title: "De retour bientôt", Heading: "Nous revenons tout de suite.", Description: "Le site est hors ligne."},
}

func inFrench(c *marquee.Config) {
	c.Lang = "fr"
	c.Copy = frenchCopy
	c.AllowIPs = []string{"203.0.113.7"}
}

func TestEveryGatedModeShowsTheConfiguredCopy(t *testing.T) {
	client := newApp(t, nil, inFrench)
	for _, mode := range gatedModes {
		want := frenchCopy[mode]
		client.Command("marquee:mode " + string(mode)).AssertSuccessful()
		client.Get("/").
			AssertSee(`<html lang="fr">`).
			AssertSee("<title>" + want.Title + " · Orchard</title>").
			AssertSee("<h1>" + want.Heading + "</h1>").
			AssertSee("<p>" + want.Description + "</p>").
			AssertDontSee(englishCopy[mode][1])
	}
}

func TestConfiguredCopyLeavesThePassThroughAlone(t *testing.T) {
	client := newApp(t, map[string]string{"MARQUEE_SECRET": "shh"}, inFrench)
	client.Get("/").AssertOK().AssertSee("home") // live
	for _, mode := range gatedModes {
		client.Command("marquee:mode " + string(mode)).AssertSuccessful()
		client.WithIP("203.0.113.7").Get("/").AssertOK().AssertSee("home")
		client.WithCookie("marquee_bypass", marquee.BypassToken("shh")).Get("/").AssertOK().AssertSee("home")
	}
}
