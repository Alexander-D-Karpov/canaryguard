package pg

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io/fs"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

// Open подключается к базе и работает только в схеме schema: у каждого сервиса
// она своя. Миграции это файлы goose вида 00001_init.sql в корне migrations,
// имя схемы в них не пишут. Несколько экземпляров сервиса могут стартовать
// одновременно: миграции накатит один, остальные подождут.
//
// Обычно схему заранее создаёт установка, а сервис входит под ролью, у которой
// есть права только на неё. Нет схемы и права хватает: создаст сам.
func Open(ctx context.Context, url, schema string, migrations fs.FS) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := migrate(ctx, pool, schema, migrations); err != nil {
		pool.Close()
		return nil, fmt.Errorf("migrate %s: %w", schema, err)
	}
	return pool, nil
}

func migrate(ctx context.Context, pool *pgxpool.Pool, schema string, migrations fs.FS) error {
	if err := createSchema(ctx, pool, schema); err != nil {
		return fmt.Errorf("create schema: %w", err)
	}
	locker, err := lock.NewPostgresSessionLocker(lock.WithLockID(lockID(schema)), lock.WithLockTimeout(1, 60))
	if err != nil {
		return err
	}
	db := stdlib.OpenDBFromPool(pool)
	defer db.Close()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations, goose.WithSessionLocker(locker))
	if err != nil {
		return err
	}
	_, err = provider.Up(ctx)
	return err
}

// lockID у каждой схемы свой, чтобы сервисы в одной базе не ждали друг друга.
func lockID(schema string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte("canaryguard/" + schema))
	return int64(h.Sum64())
}

// createSchema не обходится одним IF NOT EXISTS: он требует права создавать
// схемы, даже когда создавать нечего.
func createSchema(ctx context.Context, pool *pgxpool.Pool, schema string) error {
	var exists bool
	if err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_namespace WHERE nspname = $1)", schema).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	_, err := pool.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS "+pgx.Identifier{schema}.Sanitize())
	if IsUnique(err, "pg_namespace_nspname_index") {
		return nil
	}
	return err
}

func IsUnique(err error, constraint string) bool { return violates(err, "23505", constraint) }

func IsForeignKey(err error, constraint string) bool { return violates(err, "23503", constraint) }

func violates(err error, code, constraint string) bool {
	e, ok := errors.AsType[*pgconn.PgError](err)
	return ok && e.Code == code && e.ConstraintName == constraint
}
