# laravel-go-marquee

A site-mode switch for [Laravel for Go](https://go.laravel.com) apps: the Go counterpart of
[rushing/laravel-marquee](https://github.com/stephenr85/laravel-marquee). A site is in one of five modes, held in the
database and read through the cache, and flipped at runtime with one command, with no redeploy.

| Mode | Public sees | Status | Headers |
| --- | --- | --- | --- |
| `live` | the site | as the site answers | none |
| `soon` | the "coming soon" page | 200 | `X-Robots-Tag: noindex` |
| `maintenance` | the maintenance page | 503 | `Retry-After`, `X-Robots-Tag: noindex` |
| `preview` | the "invite only" page | 200 | `X-Robots-Tag: noindex` |
| `down` | the "be right back" page | 503 | `Retry-After`, `X-Robots-Tag: noindex` |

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
optional Retry-After and an optional redirect.

## Environment

| Variable | Default | What it does |
| --- | --- | --- |
| `MARQUEE_MODE` | `live` | The mode seeded into the table the first time it is read. After that the table decides. |
| `MARQUEE_SECRET` | none | The bypass secret seeded with the row. Preview links need one. |
| `MARQUEE_RETRY` | `3600` | Retry-After seconds for `maintenance` and `down`, unless the row holds its own. |
| `MARQUEE_LIVE_ENVIRONMENTS` | `local,testing` | `APP_ENV` values that are always live. Set it empty to gate every environment. |
| `MARQUEE_ALLOW_IPS` | none | Comma-separated client IPs that are never gated. |

Every other setting (bypass paths, table, cache key and lifetime, cookie name, preview-link lifetime) is a field of
`marquee.Config`, set in the function passed to `marquee.New`.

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
flag left out keeps it. Every flip forgets the cached read, so the next request sees the new mode.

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

A view receives a `marquee.Page`: `.Mode`, `.AppName`, `.Title`, `.Heading` and `.Description`.

## Not ported

laravel-marquee's banner variant of `maintenance` (the site stays up with a shared banner prop) is not here: every
gated mode serves its page.

## License

MIT.
