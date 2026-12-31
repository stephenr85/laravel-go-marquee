# laravel-go-marquee

A site-mode switch for [Laravel for Go](https://go.laravel.com) apps: the Go counterpart of
[rushing/laravel-marquee](https://github.com/stephenr85/laravel-marquee). A site is in one of five modes, held in the
database and read through the cache, and flipped at runtime with one command, with no redeploy.

| Mode | Public sees | Status | Headers |
| --- | --- | --- | --- |
| `live` | the site | as the site answers | none |
| `soon` | the "coming soon" page | 200 | `X-Robots-Tag: noindex` |
| `maintenance` | the maintenance page | 503 | `Retry-After: 3600`, `X-Robots-Tag: noindex` |
| `preview` | the "invite only" page | 200 | `X-Robots-Tag: noindex` |
| `down` | the "be right back" page | 503 | `Retry-After: 3600`, `X-Robots-Tag: noindex` |

These are the defaults of the mode registry, `Config.Modes` (below). A stored redirect replaces the gate page with a
redirect, which sends no `Retry-After` and no `X-Robots-Tag`. A stored mode that is not one of the five fails the
request (500) instead of guessing; `marquee:mode <mode>` replaces it.

A gated request still gets through when:

- its path is a bypass path (`up`, `health`, `healthz`, `marquee/preview`, `stripe/webhook*`, `webhooks/*`, `horizon`,
  `horizon/*` by default; `Config.BypassPaths`);
- it carries the bypass cookie a preview link set;
- its user is staff (`Config.Staff`);
- its IP is in `MARQUEE_ALLOW_IPS` (off by default).

## Install

```shell
go get github.com/stephenr85/laravel-go-marquee
```

In `bootstrap/app.go`, add the package and put its middleware in the web group after `auth.Session`, so the staff
bypass can see who is signed in:

```go
import marquee "github.com/stephenr85/laravel-go-marquee"

laravel.Options{
	Packages: []laravel.Package{
		marquee.New(func(c *marquee.Config) {
			c.Staff = marquee.Ability(func(ctx context.Context, u *models.User) error {
				if !u.IsAdmin {
					return auth.Deny("staff only")
				}
				return nil
			})
		}),
	},
	Middleware: func(m *laravel.Middleware, cfg *config.Config) {
		m.Web.Append(auth.Session[models.User]{})
		m.Web.Append(marquee.Gate{})
	},
}
```

Then run `migrate`: the package adds the `marquee_state` table, one row holding the mode, the bypass secret, an
optional Retry-After and an optional redirect. Its columns match laravel-marquee's migration (`mode` defaults to
`live`, `retry` is unsigned, `updated_at` may be null). A table made by v0.1.0 is kept, row and all, and a second
migration converges its columns onto that shape.

With `MARQUEE_DB_CONNECTION` set, the table lives on that connection: run `migrate --database <name>` for it, since
`migrate` runs every package's migrations on the connection it targets.

## Environment

| Variable | Default | What it does |
| --- | --- | --- |
| `MARQUEE_MODE` | `live` | The mode seeded into the table the first time it is read. After that the table decides. |
| `MARQUEE_SECRET` | none | The bypass secret, used whenever the row holds none (read on every request, not only at seeding). Preview links need one. |
| `MARQUEE_DB_CONNECTION` | the app's default | The database connection holding the table. |
| `MARQUEE_CACHE_STORE` | the app's default | The cache store the read goes through (one of `Options.CacheStores` or the config's). |
| `MARQUEE_LIVE_ENVIRONMENTS` | `local,testing` | `APP_ENV` values that are always live. Set it empty to gate every environment. |
| `MARQUEE_ALLOW_IPS` | none | Comma-separated client IPs that are never gated. |

Every other setting (the mode registry, the gate copy, bypass paths, table, cache key and lifetime, cookie name,
preview-link lifetime) is a field of `marquee.Config`, set in the function passed to `marquee.New`.

v0.1.0's `MARQUEE_RETRY` is gone: a mode's Retry-After is its registry entry's `Retry`, unless the row holds its own.

## The mode registry

`Config.Modes` maps each mode to a `marquee.ModeConfig`: `Gated`, `View`, `Status`, `Retry` and `NoIndex`. It starts
as `marquee.DefaultModes()`; change an entry to change what that mode serves:

```go
marquee.New(func(c *marquee.Config) {
	c.Modes[marquee.Soon] = marquee.ModeConfig{Gated: true, View: "splash", Status: 200}
	mc := c.Modes[marquee.Down]
	mc.Retry = 600
	c.Modes[marquee.Down] = mc
})
```

`Retry-After` is sent only on a 503 gate page: the row's retry when it holds one, else the entry's `Retry`.
`X-Robots-Tag: noindex` is sent only when `NoIndex` is set. Startup refuses a registry with a mode left out, a key
that is not a mode, or a gated entry with no view or no valid status.

## Flip it

```shell
laravel marquee:mode                       # show the mode, the bypasses and a preview link
laravel marquee:soon                       # park the site
laravel marquee:mode maintenance --retry=600
laravel marquee:preview --secret=s3cret    # invite-only; prints a signed preview link
laravel marquee:mode down --redirect=/status
laravel marquee:live                       # open it again
```

`marquee:live`, `marquee:soon`, `marquee:maintenance` and `marquee:preview` are aliases for `marquee:mode <mode>` and
take the same flags. `--secret`, `--retry` and `--redirect` change the stored value; an empty value clears it, and a
flag left out keeps it. A cleared secret falls back to `MARQUEE_SECRET`, and a cleared retry to the registry's. Every flip forgets the cached read, so the next request sees the new mode.

A preview link (`GET /marquee/preview`, signed, valid 7 days, named `marquee.preview`) sets the bypass cookie and
sends the visitor to the stored redirect or `/`. The cookie holds an HMAC of the secret, never the secret, so changing
the secret revokes every cookie already given out. From code, `marquee.From(ctx).PreviewLink(ctx)` makes one.

From code, `marquee.From(ctx).Set(ctx, marquee.Soon, marquee.Options{})` flips the mode and
`marquee.From(ctx).Mode(ctx)` reads it.

## Replace a page

The gate pages are plain HTML with inline CSS and need no front-end build. Each shows the app's name (`APP_NAME`) and
the mode's copy. To replace one, put your own at `resources/views/vendor/marquee/<mode>.html` (`soon.html`,
`maintenance.html`, `preview.html` or `down.html`), or start from the package's copy:

```shell
laravel vendor:publish marquee soon
```

A view receives a `marquee.Page`: `.Mode`, `.AppName`, `.Lang`, `.Title`, `.Heading` and `.Description`. A registry
entry's `View` may also name any view of the app's own.

## Gate copy and languages

laravel-marquee ships its gate copy as translations (`lang/en/gates.php`). Laravel for Go has no translator, so the
copy lives in one place instead: `Config.Copy`, a map from mode to `marquee.Copy` (`Title`, `Heading`,
`Description`), merged over the English `marquee.DefaultCopy()`, with `Config.Lang` for the page's `lang` attribute
(`en` by default). The pages escape it like any template value.

```go
marquee.New(func(c *marquee.Config) {
	c.Lang = "fr"
	c.Copy = map[marquee.Mode]marquee.Copy{
		marquee.Soon: {Title: "Bientôt", Heading: "Quelque chose arrive.", Description: "Revenez bientôt."},
	}
})
```

One language per app: a site that serves several picks its copy per request by replacing the views.

## Differences from laravel-marquee

Not ported:

- The banner variant of `maintenance` (the site stays up with a shared Inertia banner prop): every gated mode serves
  its page.
- Translations: see above.
- The `ModeStore` contract: the database store is the only store.

Different by design:

- Staff is a function, `Config.Staff` (an auth ability), where laravel-marquee checks the `bypass-marquee` gate.
- The pages are Go templates, not Blade, published with `vendor:publish marquee <mode>`.
- The package's migrations follow `migrate --database`; laravel-marquee's migration picks its connection itself.

Here and not there: `MARQUEE_LIVE_ENVIRONMENTS`, `MARQUEE_ALLOW_IPS`, clearing a stored value with an empty flag, and
the stored mode shown by `marquee:mode`.

## License

MIT.
