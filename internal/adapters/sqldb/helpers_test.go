package sqldb

import (
	"context"
	"database/sql"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/bilaldmr/colony/internal/kernel"
)

// engine is a test server: kernel.DBMariaDB or kernel.DBPostgres and its root DSN.
type engine struct{ name, dsn string }

func (e engine) pg() bool { return e.name == kernel.DBPostgres }

// forEach runs fn against every engine whose COLONY_TEST_*_DSN is set.
// Not parallel: the tests share the server and database colony.
func forEach(t *testing.T, fn func(t *testing.T, e engine)) {
	t.Helper()
	for _, e := range []struct{ name, env string }{
		{kernel.DBMariaDB, "COLONY_TEST_MARIADB_DSN"},
		{kernel.DBPostgres, "COLONY_TEST_POSTGRES_DSN"},
	} {
		t.Run(e.name, func(t *testing.T) {
			dsn := os.Getenv(e.env)
			if dsn == "" {
				t.Skip(e.env + " not set (make testdb-up)")
			}
			fn(t, engine{e.name, dsn})
		})
	}
}

// newStore opens and migrates a store, closed at cleanup.
func newStore(t *testing.T, e engine) *Store {
	t.Helper()
	s, err := Open(e.name, e.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	return s
}

var seq int

// uniq returns prefix plus a suffix unique to this run: [a-z0-9].
func uniq(prefix string) string {
	seq++
	return prefix + strconv.FormatInt(time.Now().UnixNano(), 36) + strconv.Itoa(seq)
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// userDSN derives a DSN for user/password (simple characters only) from e's root DSN.
func userDSN(t *testing.T, e engine, user, password string) string {
	t.Helper()
	if e.pg() {
		return e.dsn + " user=" + user + " password=" + password // later keywords win
	}
	cfg, err := mysql.ParseDSN(e.dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.User, cfg.Passwd = user, password
	return cfg.FormatDSN()
}

// connect opens database dbname as user and pings it.
func connect(t *testing.T, e engine, user, password, dbname string) (*sql.DB, error) {
	t.Helper()
	var db *sql.DB
	if e.pg() {
		cfg, err := pgx.ParseConfig(e.dsn)
		if err != nil {
			t.Fatal(err)
		}
		cfg.User, cfg.Password, cfg.Database = user, password, dbname
		db = stdlib.OpenDB(*cfg)
	} else {
		cfg, err := mysql.ParseDSN(e.dsn)
		if err != nil {
			t.Fatal(err)
		}
		cfg.User, cfg.Passwd, cfg.DBName = user, password, dbname
		if db, err = sql.Open("mysql", cfg.FormatDSN()); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { db.Close() })
	return db, db.PingContext(t.Context())
}

// dropUser removes a user or role created by a test, with its grants.
func dropUser(t *testing.T, s *Store, e engine, user string) {
	t.Helper()
	t.Cleanup(func() {
		ctx := context.Background() //nolint:usetesting // t.Context is cancelled before Cleanup runs
		if e.pg() {
			_, _ = s.db.ExecContext(ctx, "DROP OWNED BY "+pgIdent(user)) // fails if the role never existed
			if _, err := s.db.ExecContext(ctx, "DROP ROLE IF EXISTS "+pgIdent(user)); err != nil {
				t.Errorf("drop role %s: %v", user, err)
			}
			return
		}
		if _, err := s.db.ExecContext(ctx, "DROP USER IF EXISTS "+myIdent(user)+"@'%'"); err != nil {
			t.Errorf("drop user %s: %v", user, err)
		}
	})
}

// dropDB removes a database created by a test.
func dropDB(t *testing.T, s *Store, e engine, name string) {
	t.Helper()
	t.Cleanup(func() {
		q := "DROP DATABASE IF EXISTS " + myIdent(name)
		if e.pg() {
			q = "DROP DATABASE IF EXISTS " + pgIdent(name) + " WITH (FORCE)"
		}
		if _, err := s.db.ExecContext(context.Background(), q); err != nil { //nolint:usetesting // t.Context is cancelled before Cleanup runs
			t.Errorf("drop database %s: %v", name, err)
		}
	})
}

// dropCodebase removes a test codebase with its sites and their domains.
func dropCodebase(t *testing.T, s *Store, name string) {
	t.Helper()
	t.Cleanup(func() {
		ctx := context.Background() //nolint:usetesting // t.Context is cancelled before Cleanup runs
		for _, q := range []string{"DELETE FROM sites WHERE codebase=?", "DELETE FROM codebases WHERE name=?"} {
			if _, err := s.exec(ctx, q, name); err != nil {
				t.Errorf("%s %s: %v", q, name, err)
			}
		}
	})
}

func cancelled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}
