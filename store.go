package marquee

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"go.laravel.com/cache"
	"go.laravel.com/db"
	"go.laravel.com/schema"
)

// State is the switch in force: the stored row, read through the cache, with
// Config.Secret in place of a NULL secret.
type State struct {
	Mode      Mode      `json:"mode"`
	Secret    string    `json:"secret"`
	Retry     *int      `json:"retry"`
	Redirect  string    `json:"redirect"`
	UpdatedAt time.Time `json:"updated_at"`
}

type stateRow struct {
	ID        int64      `db:"id"`
	Mode      string     `db:"mode"`
	Secret    *string    `db:"secret"`
	Retry     *int       `db:"retry"`
	Redirect  *string    `db:"redirect"`
	UpdatedAt *time.Time `db:"updated_at"`
}

// record is the row as the cache holds it: the secret stays NULL or not, so
// the fallback to Config.Secret is applied after every read, hit or miss.
type record struct {
	V         int       `json:"v"`
	Mode      Mode      `json:"mode"`
	Secret    *string   `json:"secret"`
	Retry     *int      `json:"retry"`
	Redirect  string    `json:"redirect"`
	UpdatedAt time.Time `json:"updated_at"`
}

// recordVersion marks a cached record of this shape. An entry without it
// (v0.1.0 cached a State, whose empty secret may have been a NULL) is read
// again from the database.
const recordVersion = 2

// Options change the stored secret, Retry-After or redirect along with a
// flip. A nil field keeps the stored value. An empty Secret or Redirect
// clears it to NULL, as ClearRetry clears the retry; a cleared secret falls
// back to Config.Secret and a cleared retry to the mode's [ModeConfig.Retry].
type Options struct {
	Secret     *string
	Retry      *int
	ClearRetry bool
	Redirect   *string
}

// migrations are the table's: v0.1.0's create, as it shipped but skipped where
// the table exists, then the convergence onto the columns of laravel-marquee's
// migration stub (mode defaults to live, retry is unsigned, updated_at may be
// null), which keeps a v0.1.0 table's row and makes the table where it is
// missing. With a connection named (Config.Connection), both run on it
// whatever connection `migrate` targets; laravel-marquee's stub picks no
// connection. `migrate` records them where it records every migration.
func migrations(connection, table string) []db.Migration {
	return []db.Migration{
		{
			Name: "2026_12_25_000000_create_marquee_state_table",
			Run: func(ctx context.Context) error {
				ctx, err := on(ctx, connection)
				if err != nil {
					return err
				}
				if exists, err := schema.HasTable(ctx, table); err != nil || exists {
					return err
				}

				return createTable(ctx, table, false)
			},
		},
		{
			Name: "2026_12_31_000000_converge_marquee_state_table",
			Run: func(ctx context.Context) error {
				ctx, err := on(ctx, connection)
				if err != nil {
					return err
				}

				return convergeTable(ctx, table)
			},
		},
	}
}

// on binds a migration's ctx to connection. The `migrate` command's ctx
// carries the application; a ctx that does not (laraveltest's RefreshDatabase
// migrates with one that holds only the default connection), or a connection
// that is not configured, is an error, not db.Connection's panic.
func on(ctx context.Context, connection string) (bound context.Context, err error) {
	if connection == "" {
		return ctx, nil
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("marquee: migrating on connection %q (MARQUEE_DB_CONNECTION): %v", connection, r)
		}
	}()

	return db.Connection(ctx, connection), nil
}

// createTable makes the table: v0.1.0's shape, or with converged the shape
// convergeTable leaves.
func createTable(ctx context.Context, table string, converged bool) error {
	return schema.Create(ctx, table, func(t *schema.Blueprint) {
		t.TinyInteger("id").Primary()
		mode, retry, updated := t.String("mode").Length(32), t.Integer("retry").Nullable(), t.Timestamp("updated_at")
		t.String("secret").Nullable()
		t.String("redirect").Nullable()
		if converged {
			mode.Default(string(Live))
			retry.Unsigned()
			updated.Nullable()
		}
	})
}

// convergeTable brings a v0.1.0 table to laravel-marquee's columns, keeping
// its row, or makes the table in that shape where it is missing: the create
// migration is recorded but never ran on a connection named after v0.1.0.
// Unsigned is a constraint only on MySQL and MariaDB, as in the PHP stub;
// [Marquee.RetryAfter] never sends a negative stored retry.
func convergeTable(ctx context.Context, table string) error {
	exists, err := schema.HasTable(ctx, table)
	if err != nil {
		return err
	}
	if !exists {
		return createTable(ctx, table, true)
	}

	return schema.Alter(ctx, table, func(t *schema.Blueprint) {
		t.String("mode").Length(32).Default(string(Live)).Change()
		t.Integer("retry").Unsigned().Nullable().Change()
		t.Timestamp("updated_at").Nullable().Change()
	})
}

// db returns ctx bound to the switch's connection.
func (m *Marquee) db(ctx context.Context) context.Context {
	if m.cfg.Connection == "" {
		return ctx
	}

	return db.Connection(ctx, m.cfg.Connection)
}

// cache returns the store the switch reads through.
func (m *Marquee) cache(ctx context.Context) *cache.Cache {
	if m.cfg.CacheStore == "" {
		return cache.From(ctx)
	}

	return cache.Use(m.cfg.CacheStore)
}

// State returns the switch in force, reading the database only when the cache
// misses. With no row yet it seeds one from MARQUEE_MODE and MARQUEE_SECRET.
// On every read, a NULL secret takes Config.Secret, as laravel-marquee's `??`
// does, so a MARQUEE_SECRET set after the first request still opens preview
// links; a stored empty secret stays empty and turns the bypass off. A stored
// mode that is not exactly one of [Modes] is an error.
func (m *Marquee) State(ctx context.Context) (State, error) {
	store := m.cache(ctx)
	rec, err := store.Remember[record](ctx, m.cfg.CacheKey, m.cfg.CacheTTL, m.load)
	if err == nil && rec.V != recordVersion {
		if err = store.Forget(ctx, m.cfg.CacheKey); err == nil {
			rec, err = store.Remember[record](ctx, m.cfg.CacheKey, m.cfg.CacheTTL, m.load)
		}
	}
	if err != nil {
		return State{}, err
	}
	if !rec.Mode.Valid() {
		return State{}, fmt.Errorf("marquee: stored mode %q is not exactly one of: %s", rec.Mode, modeList())
	}
	s := State{Mode: rec.Mode, Secret: m.cfg.Secret, Retry: rec.Retry, Redirect: rec.Redirect, UpdatedAt: rec.UpdatedAt}
	if rec.Secret != nil {
		s.Secret = *rec.Secret
	}

	return s, nil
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

// RetryAfter is the Retry-After seconds a gate page in state's mode sends: the
// stored value, else the mode's [ModeConfig.Retry]. A negative stored value
// (no database but MySQL's refuses one) is never sent: the mode's applies.
func (m *Marquee) RetryAfter(state State) int {
	if state.Retry != nil && *state.Retry >= 0 {
		return *state.Retry
	}

	return m.cfg.Modes[state.Mode].Retry
}

// Set flips the mode, applies opts and forgets the cached read, so the next
// request sees the new mode. mode is stored as [ParseMode] reads it. It also
// replaces a stored mode that is not valid.
func (m *Marquee) Set(ctx context.Context, mode Mode, opts Options) error {
	mode, err := ParseMode(string(mode))
	if err != nil {
		return err
	}
	if opts.Retry != nil && opts.ClearRetry {
		return errors.New("retry: set Retry or ClearRetry, not both")
	}
	if _, err := m.load(ctx); err != nil {
		return err
	}
	values := db.Values{"mode": string(mode), "updated_at": time.Now().UTC()}
	if opts.Secret != nil {
		values["secret"] = nullable(*opts.Secret)
	}
	if opts.Retry != nil {
		if *opts.Retry < 0 {
			return fmt.Errorf("retry must not be negative, got %d", *opts.Retry)
		}
		values["retry"] = *opts.Retry
	}
	if opts.ClearRetry {
		values["retry"] = nil
	}
	if opts.Redirect != nil {
		values["redirect"] = nullable(*opts.Redirect)
	}
	if _, err := db.Table(m.cfg.Table).WhereEq("id", 1).Update(m.db(ctx), values); err != nil {
		return err
	}

	return m.cache(ctx).Forget(ctx, m.cfg.CacheKey)
}

func nullable(s string) any {
	if s == "" {
		return nil
	}

	return s
}

// load reads the stored row as it is, seeding it when there is none.
func (m *Marquee) load(ctx context.Context) (record, error) {
	ctx = m.db(ctx)
	row, err := db.Table(m.cfg.Table).WhereEq("id", 1).First[stateRow](ctx)
	if _, missing := errors.AsType[*db.NotFoundError](err); missing {
		values := db.Values{"id": 1, "mode": string(m.cfg.Mode), "updated_at": time.Now().UTC()}
		if m.cfg.Secret != "" {
			values["secret"] = m.cfg.Secret
		}
		if _, err = db.Table(m.cfg.Table).InsertOrIgnore(ctx, values); err != nil {
			return record{}, err
		}
		row, err = db.Table(m.cfg.Table).WhereEq("id", 1).First[stateRow](ctx)
	}
	if err != nil {
		return record{}, err
	}

	s := record{V: recordVersion, Mode: Mode(row.Mode), Secret: row.Secret, Retry: row.Retry}
	if row.Redirect != nil {
		s.Redirect = *row.Redirect
	}
	if row.UpdatedAt != nil {
		s.UpdatedAt = *row.UpdatedAt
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
