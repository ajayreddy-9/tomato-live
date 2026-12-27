// Package db serializes and applies embedded PostgreSQL migrations.
package db

import (
	"context"
	"embed"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"io/fs"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Migrate serializes simultaneous server starts using one dedicated session.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	database := stdlib.OpenDB(*pool.Config().ConnConfig)
	defer database.Close()
	database.SetMaxOpenConns(1)
	if _, err := database.ExecContext(ctx, "SELECT pg_advisory_lock(831002)"); err != nil {
		return err
	}
	files, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return err
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, database, files)
	if err != nil {
		return err
	}
	_, err = provider.Up(ctx)
	return err
}
