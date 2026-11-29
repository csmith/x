package postgres

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPgx5URL(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{
			"postgres://u:p@host:5432/db?sslmode=disable",
			"pgx5://u:p@host:5432/db?sslmode=disable",
		},
		{
			"postgresql://u:p%2Fx@host/db",
			"pgx5://u:p%2Fx@host/db",
		},
		{
			"pgx5://host/db",
			"pgx5://host/db",
		},
		{
			"postgres://host/db?pool_max_conns=7&sslmode=disable&pool_max_conn_lifetime=1h",
			"pgx5://host/db?sslmode=disable",
		},
		{
			"postgres://host/db?pool_max_conns=7",
			"pgx5://host/db",
		},
	}
	for _, tt := range tests {
		got, err := pgx5URL(tt.in)
		require.NoError(t, err, tt.in)
		assert.Equal(t, tt.want, got)
	}
}

func TestPgx5URLRejectsOtherSchemes(t *testing.T) {
	for _, in := range []string{"mysql://host/db", "host=localhost dbname=db", ""} {
		_, err := pgx5URL(in)
		assert.Error(t, err, in)
	}
}

func TestMigrateRejectsOtherSchemes(t *testing.T) {
	err := Migrate(fstest.MapFS{}, "migrations", "mysql://host/db")
	assert.Error(t, err)
}

func TestIsUniqueViolation(t *testing.T) {
	unique := &pgconn.PgError{Code: "23505"}
	assert.True(t, IsUniqueViolation(unique))
	assert.True(t, IsUniqueViolation(fmt.Errorf("insert: %w", unique)))
	assert.False(t, IsUniqueViolation(&pgconn.PgError{Code: "23503"}))
	assert.False(t, IsUniqueViolation(errors.New("23505")))
	assert.False(t, IsUniqueViolation(nil))
}

func TestConfigAppliesOptions(t *testing.T) {
	cfg, err := config("postgres://u:p@host/db", []Option{
		WithMaxConns(25),
		WithMaxConnLifetime(5 * time.Minute),
		WithMaxConnIdleTime(2 * time.Minute),
	})
	require.NoError(t, err)
	assert.Equal(t, int32(25), cfg.MaxConns)
	assert.Equal(t, 5*time.Minute, cfg.MaxConnLifetime)
	assert.Equal(t, 2*time.Minute, cfg.MaxConnIdleTime)
}

func TestConfigWithoutOptionsKeepsURLSettings(t *testing.T) {
	cfg, err := config("postgres://u:p@host/db?pool_max_conns=7", nil)
	require.NoError(t, err)
	assert.Equal(t, int32(7), cfg.MaxConns)
}

func TestConnectRejectsBadURL(t *testing.T) {
	_, err := Connect(t.Context(), "postgres://host:notaport/db")
	assert.Error(t, err)
}

func TestDatabase(t *testing.T) {
	url := os.Getenv("POSTGRES_TEST_URL")
	if url == "" {
		t.Skip("POSTGRES_TEST_URL not set")
	}
	fsys := fstest.MapFS{
		"migrations/000001_names.up.sql": {
			Data: []byte("CREATE TABLE x_postgres_test (name TEXT PRIMARY KEY);"),
		},
		"migrations/000001_names.down.sql": {
			Data: []byte("DROP TABLE x_postgres_test;"),
		},
	}

	require.NoError(t, Migrate(fsys, "migrations", url))
	require.NoError(t, Migrate(fsys, "migrations", url), "no change")

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pool, err := Connect(ctx, url, WithMaxConns(2))
	require.NoError(t, err)
	defer pool.Close()

	_, err = pool.Exec(ctx, "INSERT INTO x_postgres_test (name) VALUES ('a') ON CONFLICT DO NOTHING")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, "INSERT INTO x_postgres_test (name) VALUES ('a')")
	assert.True(t, IsUniqueViolation(err), "got %v", err)
}
