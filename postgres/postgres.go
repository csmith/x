// Package postgres applies embedded migrations to a Postgres database and
// connects to it with a pgx pool.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"strings"
	"time"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/pgx/v5" // registers the pgx5 migration driver
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Migrate applies the up-migrations in directory dir of fsys to the database
// at url, a postgres:// or postgresql:// URL. Having nothing to apply isn't
// an error. Migrations run over their own connection, separate from any pool.
func Migrate(fsys fs.FS, dir, url string) error {
	migrateURL, err := pgx5URL(url)
	if err != nil {
		return err
	}
	source, err := iofs.New(fsys, dir)
	if err != nil {
		return fmt.Errorf("read migrations: %w", err)
	}
	m, err := migrate.NewWithSourceInstance("iofs", source, migrateURL)
	if err != nil {
		return fmt.Errorf("prepare migrations: %w", err)
	}
	defer func() { _, _ = m.Close() }()
	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("apply migrations: %w", err)
	}
	return nil
}

// pgx5URL rewrites url's scheme to the one golang-migrate's pgx v5 driver is
// registered under. It also drops pgxpool's pool_* settings, which that driver
// would otherwise send to the server as unknown runtime parameters.
func pgx5URL(dbURL string) (string, error) {
	for _, scheme := range []string{"postgres://", "postgresql://", "pgx5://"} {
		if rest, ok := strings.CutPrefix(dbURL, scheme); ok {
			return "pgx5://" + withoutPoolSettings(rest), nil
		}
	}
	return "", errors.New("database url must start with postgres:// or postgresql://")
}

func withoutPoolSettings(rest string) string {
	base, query, ok := strings.Cut(rest, "?")
	if !ok {
		return rest
	}
	params, err := url.ParseQuery(query)
	if err != nil {
		return rest
	}
	for key := range params {
		if strings.HasPrefix(key, "pool_") {
			delete(params, key)
		}
	}
	if len(params) == 0 {
		return base
	}
	return base + "?" + params.Encode()
}

// Connect opens a pool to the database at url, and pings it before
// returning. The caller closes the pool.
func Connect(ctx context.Context, url string, opts ...Option) (*pgxpool.Pool, error) {
	cfg, err := config(url, opts)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect to database: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return pool, nil
}

// Option tunes the pool [Connect] opens.
type Option func(*pgxpool.Config)

// WithMaxConns caps the number of connections in the pool.
func WithMaxConns(n int32) Option {
	return func(c *pgxpool.Config) { c.MaxConns = n }
}

// WithMaxConnLifetime closes connections once they're older than d.
func WithMaxConnLifetime(d time.Duration) Option {
	return func(c *pgxpool.Config) { c.MaxConnLifetime = d }
}

// WithMaxConnIdleTime closes connections that have been idle for longer
// than d.
func WithMaxConnIdleTime(d time.Duration) Option {
	return func(c *pgxpool.Config) { c.MaxConnIdleTime = d }
}

func config(url string, opts []Option) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	for _, opt := range opts {
		opt(cfg)
	}
	return cfg, nil
}

// IsUniqueViolation reports whether err is, or wraps, a Postgres
// unique_violation error.
func IsUniqueViolation(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == "23505"
}
