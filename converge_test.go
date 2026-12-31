package marquee

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/schema"
	"go.laravel.com/web"
)

// createV010 makes the table exactly as v0.1.0's migration did.
func createV010(ctx context.Context, table string) error {
	return schema.Create(ctx, table, func(t *schema.Blueprint) {
		t.TinyInteger("id").Primary()
		t.String("mode").Length(32)
		t.String("secret").Nullable()
		t.Integer("retry").Nullable()
		t.String("redirect").Nullable()
		t.Timestamp("updated_at")
	})
}

// A table made by v0.1.0 (whiffletree-web's database has one) converges onto
// laravel-marquee's columns and keeps its row, and the switch keeps reading it.
func TestAV010TableConvergesAndKeepsWorking(t *testing.T) {
	client := laraveltest.New(t, laravel.Options{
		Drivers:    []db.Driver{sqlite.Driver},
		Packages:   []laravel.Package{New(func(c *Config) { c.LiveEnvironments = nil })},
		Middleware: func(m *laravel.Middleware, _ *config.Config) { m.Web.Append(Gate{}) },
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/", func(r *web.Request) *web.Response { return web.Text("home") })
		}},
	}, laraveltest.Env(map[string]string{"DATABASE_URL": "sqlite::memory:"}), laraveltest.RefreshDatabase)
	ctx := client.Context()

	// Put a v0.1.0 table, with v0.1.0's row, where the migrations made theirs.
	if err := schema.Drop(ctx, "marquee_state"); err != nil {
		t.Fatal(err)
	}
	if err := createV010(ctx, "marquee_state"); err != nil {
		t.Fatal(err)
	}
	if err := db.Table("marquee_state").Insert(ctx, db.Values{"id": 1, "mode": "maintenance", "secret": "kept", "retry": 90, "updated_at": time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}

	// The create migration leaves a table that exists; the convergence alters it.
	for _, m := range migrations("", "marquee_state") {
		if err := m.Run(ctx); err != nil {
			t.Fatalf("%s: %v", m.Name, err)
		}
	}
	client.AssertDatabaseHas("marquee_state", db.Values{"id": 1, "mode": "maintenance", "secret": "kept", "retry": 90})
	client.Get("/").AssertServiceUnavailable().AssertHeader("Retry-After", "90")

	// mode now defaults to live and updated_at may be null, as the PHP stub's.
	if _, err := db.Table("marquee_state").WhereEq("id", 1).Delete(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Table("marquee_state").Insert(ctx, db.Values{"id": 1}); err != nil {
		t.Fatalf("insert with no mode and no updated_at: %v", err)
	}
	client.AssertDatabaseHas("marquee_state", db.Values{"id": 1, "mode": "live"})
	if err := From(ctx).cache(ctx).Forget(ctx, From(ctx).cfg.CacheKey); err != nil {
		t.Fatal(err)
	}
	client.Get("/").AssertOK()

	// Converging again changes nothing.
	if err := convergeTable(ctx, "marquee_state"); err != nil {
		t.Fatalf("second convergence: %v", err)
	}
	client.AssertDatabaseHas("marquee_state", db.Values{"id": 1, "mode": "live"})
}

// A ctx with no application (laraveltest's RefreshDatabase migrates with one)
// cannot reach a named connection: each migration says so instead of panicking.
func TestAMigrationWithNoAppForItsConnectionFailsClearly(t *testing.T) {
	for _, m := range migrations("marquee", "marquee_state") {
		if err := m.Run(t.Context()); err == nil {
			t.Fatalf("%s ran with no application in ctx", m.Name)
		}
	}
}

// fileApp is an app on a file database with no RefreshDatabase: `migrate`
// runs as a deploy runs it. marquee names a second database connection.
func fileApp(t *testing.T, dir string, env map[string]string) *laraveltest.Client {
	t.Helper()
	vars := map[string]string{"DATABASE_URL": "sqlite://" + filepath.Join(dir, "app.sqlite")}
	for k, v := range env {
		vars[k] = v
	}

	return laraveltest.New(t, laravel.Options{
		Drivers:  []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{New(func(c *Config) { c.LiveEnvironments = nil })},
		Configure: func(cfg *config.Config, _ *config.Env) {
			cfg.Database.Connections = map[string]config.Connection{"marquee": {URL: "sqlite://" + filepath.Join(dir, "marquee.sqlite")}}
		},
		Middleware: func(m *laravel.Middleware, _ *config.Config) { m.Web.Append(Gate{}) },
		Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
			route.Get("/", func(r *web.Request) *web.Response { return web.Text("home") })
		}},
	}, laraveltest.Env(vars))
}

// A v0.1.0 install that turns MARQUEE_DB_CONNECTION on: its create migration
// is recorded on the default, so only the convergence runs on the new
// connection, and it makes the table there. The old row stays where it was;
// the new connection starts from the environment's seed.
func TestTurningOnAConnectionAfterV010MakesTheTableThere(t *testing.T) {
	dir := t.TempDir()

	// v0.1.0: the table on the default with a row, only the create recorded.
	before := fileApp(t, dir, nil)
	before.Command("migrate --force").AssertSuccessful()
	ctx := before.Context()
	if err := schema.Drop(ctx, "marquee_state"); err != nil {
		t.Fatal(err)
	}
	if err := createV010(ctx, "marquee_state"); err != nil {
		t.Fatal(err)
	}
	if err := db.Table("marquee_state").Insert(ctx, db.Values{"id": 1, "mode": "maintenance", "updated_at": time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Table("migrations").WhereEq("migration", "2026_12_31_000000_converge_marquee_state_table").Delete(ctx); err != nil {
		t.Fatal(err)
	}
	before.AssertDatabaseHas("migrations", db.Values{"migration": "2026_12_25_000000_create_marquee_state_table"})

	after := fileApp(t, dir, map[string]string{"MARQUEE_DB_CONNECTION": "marquee", "MARQUEE_MODE": "soon"})
	after.Command("migrate --force").AssertSuccessful()
	actx := after.Context()
	own := db.Connection(actx, "marquee")
	if ok, err := schema.HasTable(own, "marquee_state"); err != nil || !ok {
		t.Fatalf("no marquee_state on the marquee connection: %v, %v", ok, err)
	}
	after.AssertDatabaseHas("marquee_state", db.Values{"id": 1, "mode": "maintenance"}) // the default's, untouched

	after.Get("/").AssertOK().AssertSee("Something new is on its way.") // seeded soon, not carried over
	// The table it made is the converged shape: mode defaults to live, updated_at may be null.
	if _, err := db.Table("marquee_state").WhereEq("id", 1).Delete(own); err != nil {
		t.Fatal(err)
	}
	if err := db.Table("marquee_state").Insert(own, db.Values{"id": 1}); err != nil {
		t.Fatalf("insert with no mode and no updated_at: %v", err)
	}
	row, err := db.Table("marquee_state").WhereEq("id", 1).First[stateRow](own)
	if err != nil || row.Mode != "live" {
		t.Fatalf("row = %+v, %v", row, err)
	}
}
