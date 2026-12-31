package marquee

import (
	"context"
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
