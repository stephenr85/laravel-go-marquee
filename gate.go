package marquee

import (
	"context"
	"crypto/subtle"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/cookie"
	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

// Gate is the middleware that keeps the public out of a gated site. Append it
// to the web group after the session and auth middleware, so the staff bypass
// can see who is signed in:
//
//	m.Web.Append(marquee.Gate{})
//
// In order, a request passes when its path is a bypass path, the mode is not
// gated, or it carries the bypass cookie, is staff or comes from an allowed
// IP. Any other request gets the mode's page, or a redirect when one is set.
type Gate struct{}

// Handle implements web.Middleware.
func (Gate) Handle(r *web.Request, next web.Next) *web.Response {
	m := From(r)
	if r.Is(m.cfg.BypassPaths...) || m.ForcedLive() {
		return next(r)
	}
	state, err := m.State(r)
	if err != nil {
		return web.Fail(err)
	}
	if !state.Mode.Gated() || m.Allows(r, state) {
		return next(r)
	}

	return m.gatePage(r, state)
}

// Allows reports whether r may see the site while it is gated: it carries the
// bypass cookie for the stored secret, its user is staff, or its IP is
// allowed.
func (m *Marquee) Allows(r *web.Request, state State) bool {
	if state.Secret != "" {
		if c, err := r.Cookie(m.cfg.Cookie); err == nil {
			want := BypassToken(state.Secret)
			if subtle.ConstantTimeCompare([]byte(c.Value), []byte(want)) == 1 {
				return true
			}
		}
	}
	if m.cfg.Staff != nil && m.cfg.Staff(r) {
		return true
	}

	return len(m.cfg.AllowIPs) > 0 && slices.Contains(m.cfg.AllowIPs, r.IP())
}

func (m *Marquee) gatePage(r *web.Request, state State) *web.Response {
	var res *web.Response
	if state.Redirect != "" && !r.Is(strings.TrimPrefix(state.Redirect, "/")) {
		res = web.Redirect(state.Redirect)
	} else {
		res = web.View("marquee::"+string(state.Mode), m.Page(state.Mode)).WithStatus(state.Mode.Status())
	}
	if state.Mode.Status() == 503 {
		retry := m.cfg.Retry
		if state.Retry != nil {
			retry = *state.Retry
		}
		res = res.WithHeader("Retry-After", strconv.Itoa(retry))
	}

	return res.WithHeader("X-Robots-Tag", "noindex")
}

// Page is the data a gate view renders: the application's name and the
// mode's copy.
type Page struct {
	Mode        Mode
	AppName     string
	Title       string
	Heading     string
	Description string
}

var copyFor = map[Mode][3]string{
	Soon:        {"Coming soon", "Something new is on its way.", "We're putting the finishing touches on it. Check back soon."},
	Maintenance: {"Down for maintenance", "We're doing a little maintenance.", "The site will be back shortly. Thanks for your patience."},
	Preview:     {"Invite only", "This preview is invite-only.", "Ask the team for an access link to take a look."},
	Down:        {"Be right back", "We'll be right back.", "The site is temporarily offline. Please try again in a few minutes."},
}

// Page returns the data the gate view for mode renders.
func (m *Marquee) Page(mode Mode) Page {
	c := copyFor[mode]

	return Page{Mode: mode, AppName: m.appName, Title: c[0], Heading: c[1], Description: c[2]}
}

// PreviewRoute names the route a preview link opens.
const PreviewRoute = "marquee.preview"

func routes(route *routing.Router, _ *config.Config) {
	route.Middleware(middleware.ValidateSignature{}).Get("/marquee/preview", preview).Name(PreviewRoute)
}

// preview sets the bypass cookie for the stored secret and sends the visitor
// on. It answers 404 while no secret is set.
func preview(r *web.Request) *web.Response {
	m := From(r)
	state, err := m.State(r)
	if err != nil {
		return web.Fail(err)
	}
	if state.Secret == "" {
		return web.Abort(404)
	}
	to := state.Redirect
	if to == "" {
		to = "/"
	}

	return web.Redirect(to).WithCookie(cookie.Forever(m.cfg.Cookie, BypassToken(state.Secret)))
}

// Ability returns a Config.Staff check that lets in a signed-in user the
// ability allows. It reads the user auth.Session attached, so Gate must come
// after auth.Session in the web group:
//
//	cfg.Staff = marquee.Ability(func(ctx context.Context, u *models.User) error {
//		if !u.IsAdmin {
//			return auth.Deny("staff only")
//		}
//		return nil
//	})
func Ability[U any](ability func(ctx context.Context, user *U) error) func(*web.Request) bool {
	return func(r *web.Request) bool {
		if auth.User[U](r) == nil {
			return false
		}
		ok, err := auth.Can[U](r, ability)

		return err == nil && ok
	}
}
