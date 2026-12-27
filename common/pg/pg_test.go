package pg_test

import (
	"context"
	"crypto/rand"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"go.akarpov.ru/canaryguard/common/pg"
	"go.akarpov.ru/canaryguard/common/pg/pgtest"
)

var migrations = fstest.MapFS{"00001_init.sql": {Data: []byte(`-- +goose Up
CREATE TABLE things (name text CONSTRAINT things_name UNIQUE);
-- +goose Down
DROP TABLE things;
`)}}

func TestSchemasDoNotSeeEachOther(t *testing.T) {
	a, b := pgtest.New(t, migrations), pgtest.New(t, migrations)
	if _, err := a.Exec(t.Context(), "INSERT INTO things VALUES ('x')"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := b.QueryRow(t.Context(), "SELECT count(*) FROM things").Scan(&n); err != nil || n != 0 {
		t.Fatalf("count = %d, %v", n, err)
	}
	_, err := a.Exec(t.Context(), "INSERT INTO things VALUES ('x')")
	if !pg.IsUnique(err, "things_name") {
		t.Fatalf("err = %v, want unique violation", err)
	}
}

// Так сервис живёт на стенде: схему создала установка, у роли нет прав ни на
// что, кроме неё.
func TestServiceRoleOwnsOnlyItsSchema(t *testing.T) {
	admin, err := pgx.Connect(t.Context(), pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	name := "svc_" + strings.ToLower(rand.Text())
	exec := func(sql string) {
		t.Helper()
		if _, err := admin.Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE ROLE " + name + " LOGIN PASSWORD 'x'")
	exec("CREATE SCHEMA " + name + " AUTHORIZATION " + name)
	t.Cleanup(func() {
		exec("DROP SCHEMA " + name + " CASCADE")
		exec("DROP ROLE " + name)
		_ = admin.Close(context.Background())
	})
	address, err := url.Parse(pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	address.User = url.UserPassword(name, "x")

	pool, err := pg.Open(t.Context(), address.String(), name, migrations)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(t.Context(), "INSERT INTO things VALUES ('x')"); err != nil {
		t.Fatal(err)
	}
	if other, err := pg.Open(t.Context(), address.String(), name+"_other", migrations); err == nil {
		other.Close()
		t.Fatal("service role created a schema of its own")
	}
}

func TestInstancesStartTogether(t *testing.T) {
	schema := "test_" + strings.ToLower(rand.Text())
	address := pgtest.URL(t)
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			pool, err := pg.Open(t.Context(), address, schema, migrations)
			if err != nil {
				t.Error(err)
				return
			}
			pool.Close()
		})
	}
	wg.Wait()
	admin, err := pgx.Connect(t.Context(), address)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())
	if _, err := admin.Exec(t.Context(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
		t.Fatal(err)
	}
}
