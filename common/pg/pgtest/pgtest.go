package pgtest

import (
	"context"
	"crypto/rand"
	"io/fs"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"go.akarpov.ru/canaryguard/common/pg"
)

// New накатывает миграции в новую схему и удаляет её после теста.
func New(t testing.TB, migrations fs.FS) *pgxpool.Pool {
	t.Helper()
	url := URL(t)
	schema := "test_" + strings.ToLower(rand.Text())
	pool, err := pg.Open(t.Context(), url, schema, migrations)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("drop schema: %v", err)
		}
		pool.Close()
	})
	return pool
}

// URL требует TEST_DATABASE_URL в CI, чтобы тесты хранения не пропускались.
func URL(t testing.TB) string {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	switch {
	case url != "":
		return url
	case os.Getenv("CI") != "":
		t.Fatal("TEST_DATABASE_URL is not set")
	default:
		t.Skip("TEST_DATABASE_URL is not set")
	}
	return ""
}
