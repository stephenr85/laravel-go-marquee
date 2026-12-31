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
redirect, which sends no `Retry-After` and no `X-Robots-Tag`. A stored mode that is not exactly one of the five
(`DOWN` and ` soon ` are not) fails the request (500) instead of guessing; `marquee:mode <mode>` replaces it. Modes
are stored lower-case whatever case a flip or `MARQUEE_MODE` gives.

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

With `MARQUEE_DB_CONNECTION` set, the package's migrations make the table on that connection whatever connection
`migrate` targets (laravel-marquee's migration picks none), and `migrate` records them where it records the app's.
The table and the ledger are on different databases, so the two are not in one transaction. laraveltest's
`RefreshDatabase` migrates without the app, so a test run with the variable set fails its migration with an error
naming it; leave it unset in tests.

`retry` is unsigned as in laravel-marquee's migration, which constrains it only on MySQL and MariaDB. On any
database, a negative stored retry is never sent: the registry's applies.

## Environment

| Variable | Default | What it does |
| --- | --- | --- |
| `MARQUEE_MODE` | `live` | The mode seeded into the table the first time it is read. After that the table decides. |
| `MARQUEE_SECRET` | none | The bypass secret, used whenever the row's secret is NULL (read on every request, not only at seeding). A stored empty secret turns the bypass off. Preview links need one. |
| `MARQUEE_DB_CONNECTION` | the app's default | The database connection holding the table. |
| `MARQUEE_CACHE_STORE` | the app's default | The cache store the read goes through (one of `Options.CacheStores` or the config's). On more than one instance it must be shared: see below. |
| `MARQUEE_LIVE_ENVIRONMENTS` | `local,testing` | `APP_ENV` values that are always live. Set it empty to gate every environment. |
| `MARQUEE_ALLOW_IPS` | none | Comma-separated client IPs that are never gated. |

Every other setting (the mode registry, the gate copy, bypass paths, table, cache key and lifetime, cookie name,
preview-link lifetime) is a field of `marquee.Config`, set in the function passed to `marquee.New`.

### More than one instance

The mode and the secret are cached for `Config.CacheTTL`, 30 days by default, and a flip forgets them only in the
store of the process that ran it. Every process must read through one shared store, `redis` or `database` (the
framework's shared stores; `MARQUEE_CACHE_STORE` picks one). With a store of each process's own, such as the
in-memory default, a process that did not run the flip keeps serving the old mode, and keeps honouring the old
secret, until its entry expires.

That holds on one host too: `laravel marquee:soon` runs in a process of its own, so a flip from the command line
reaches the running web server at once only through a shared store. With the in-memory store the site keeps serving
the old mode until it restarts or the entry expires.

## Upgrading from v0.1.0

- `MARQUEE_RETRY` and `Config.Retry` are gone. Set the Retry-After of `maintenance` and `down` in the registry
  (`c.Modes[marquee.Maintenance].Retry`, `c.Modes[marquee.Down].Retry`; 3600 by default), or store one with
  `--retry`.
- Run `migrate`: the convergence migration alters the table and keeps its row. A cache entry written by v0.1.0 is
  read again from the database once.
- To move the table to its own connection, set `MARQUEE_DB_CONNECTION` before the v0.2.0 `migrate` runs. That
  `migrate` makes a new table on the connection and does not carry the old row over: the new table starts from
  `MARQUEE_MODE` and `MARQUEE_SECRET`. Flip the mode again after the deploy if it differs.
- Once both migrations are recorded, a connection turned on afterwards gets no table: `migrate` has nothing left to
  run. Make the table on that connection yourself, in the shape described under Install, as with laravel-marquee, whose
  migration also runs once.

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
`X-Robots-Tag: noindex`, and the robots noindex meta tag of the package's own pages, are sent only when `NoIndex` is
set; a view of the app's own decides its own meta tags. Startup refuses a registry with a mode left out, a key that is
not exactly a mode, a negative `Retry`, or a gated entry with no view or no valid status.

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
take the same flags. `--secret`, `--retry` and `--redirect` change the stored value; an empty value (`--retry=`)
clears it to NULL, and a flag left out keeps it. A cleared secret falls back to `MARQUEE_SECRET`, and a cleared retry
to the registry's; `--retry=0` is a stored retry of zero. Every flip forgets the cached read, so the next request sees
the new mode (on every instance only with a shared store).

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

A view receives a `marquee.Page`: `.Mode`, `.AppName`, `.Lang`, `.NoIndex`, `.Title`, `.Heading` and `.Description`. A registry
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
- The cached read expires after 30 days (`Config.CacheTTL`); laravel-marquee caches it forever. An expiry bounds how
  long an instance with its own store can serve a stale mode.
- Every alias takes `--secret`, `--retry` and `--redirect`, as `marquee:mode` does. laravel-marquee's `marquee:live`
  takes only `--redirect`, and `marquee:soon` and `marquee:preview` take no `--retry`.
- The migrations make the table on `MARQUEE_DB_CONNECTION`; laravel-marquee's migration runs on the connection
  `migrate` targets and only its store reads the configured one.
- The robots meta tag of the package's pages follows `NoIndex`; laravel-marquee's views always carry it.

Here and not there: `MARQUEE_LIVE_ENVIRONMENTS`, `MARQUEE_ALLOW_IPS`, clearing a stored value with an empty flag, and
the stored mode shown by `marquee:mode`.

## License

MIT.
