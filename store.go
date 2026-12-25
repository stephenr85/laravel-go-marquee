package marquee

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"go.laravel.com/cache"
	"go.laravel.com/db"
	"go.laravel.com/schema"
)

// State is the stored switch: one row, read through the cache.
type State struct {
	Mode      Mode      `json:"mode"`
	Secret    string    `json:"secret"`
	Retry     *int      `json:"retry"`
	Redirect  string    `json:"redirect"`
	UpdatedAt time.Time `json:"updated_at"`
}

type stateRow struct {
	ID        int64     `db:"id"`
	Mode      string    `db:"mode"`
	Secret    *string   `db:"secret"`
	Retry     *int      `db:"retry"`
	Redirect  *string   `db:"redirect"`
	UpdatedAt time.Time `db:"updated_at"`
}

// Options change the stored secret, Retry-After or redirect along with a
// flip. A nil field keeps the stored value; an empty string clears it.
type Options struct {
	Secret   *string
	Retry    *int
	Redirect *string
}

func migration(table string) db.Migration {
	return db.Migration{
		Name: "2026_12_25_000000_create_marquee_state_table",
		Run: func(ctx context.Context) error {
			return schema.Create(ctx, table, func(t *schema.Blueprint) {
				t.TinyInteger("id").Primary()
				t.String("mode").Length(32)
				t.String("secret").Nullable()
				t.Integer("retry").Nullable()
				t.String("redirect").Nullable()
				t.Timestamp("updated_at")
			})
		},
	}
}

// State returns the stored switch, reading the database only when the cache
// misses. With no row yet it seeds one from MARQUEE_MODE and MARQUEE_SECRET.
func (m *Marquee) State(ctx context.Context) (State, error) {
	return cache.Remember(ctx, m.cfg.CacheKey, m.cfg.CacheTTL, m.load)
}

// Mode returns the mode in force: live in a live environment, the stored mode
// otherwise.
func (m *Marquee) Mode(ctx context.Context) (Mode, error) {
	if m.ForcedLive() {
		return Live, nil
	}
	s, err := m.State(ctx)

	return s.Mode, err
}

// Set flips the mode, applies opts and forgets the cached read, so the next
// request sees the new mode.
func (m *Marquee) Set(ctx context.Context, mode Mode, opts Options) error {
	if _, err := ParseMode(string(mode)); err != nil {
		return err
	}
	if _, err := m.load(ctx); err != nil {
		return err
	}
	values := db.Values{"mode": string(mode), "updated_at": time.Now().UTC()}
	if opts.Secret != nil {
		values["secret"] = nullable(*opts.Secret)
	}
	if opts.Retry != nil {
		values["retry"] = *opts.Retry
	}
	if opts.Redirect != nil {
		values["redirect"] = nullable(*opts.Redirect)
	}
	if _, err := db.Table(m.cfg.Table).WhereEq("id", 1).Update(ctx, values); err != nil {
		return err
	}

	return cache.Forget(ctx, m.cfg.CacheKey)
}

func nullable(s string) any {
	if s == "" {
		return nil
	}

	return s
}

func (m *Marquee) load(ctx context.Context) (State, error) {
	row, err := db.Table(m.cfg.Table).WhereEq("id", 1).First[stateRow](ctx)
	if _, missing := errors.AsType[*db.NotFoundError](err); missing {
		row = stateRow{ID: 1, Mode: string(m.cfg.Mode), UpdatedAt: time.Now().UTC()}
		values := db.Values{"id": 1, "mode": row.Mode, "updated_at": row.UpdatedAt}
		if m.cfg.Secret != "" {
			row.Secret = &m.cfg.Secret
			values["secret"] = m.cfg.Secret
		}
		if _, err = db.Table(m.cfg.Table).InsertOrIgnore(ctx, values); err != nil {
			return State{}, err
		}
		row, err = db.Table(m.cfg.Table).WhereEq("id", 1).First[stateRow](ctx)
	}
	if err != nil {
		return State{}, err
	}

	s := State{Mode: Mode(row.Mode), Retry: row.Retry, UpdatedAt: row.UpdatedAt}
	if row.Secret != nil {
		s.Secret = *row.Secret
	}
	if row.Redirect != nil {
		s.Redirect = *row.Redirect
	}

	return s, nil
}

// BypassToken is the bypass cookie's value for secret: an HMAC of a fixed
// message, so the secret itself never leaves the server.
func BypassToken(secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("marquee-bypass"))

	return hex.EncodeToString(mac.Sum(nil))
}
