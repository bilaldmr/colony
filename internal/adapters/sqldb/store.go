// Package sqldb is the colony database adapter for MariaDB and PostgreSQL:
// the codebase and site repositories, the global lock, the admin SQL and the
// migrations. What differs between the engines is in dialect.go.
package sqldb

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"path"
	"regexp"
	"sort"
	"strconv"
	"time"

	"github.com/bilaldmr/colony/internal/kernel/errs"
)

//go:embed migrations
var migrationFS embed.FS

// lockTimeout bounds the wait for the global lock.
var lockTimeout = 10 * time.Second

var (
	nameRe  = regexp.MustCompile(`^[a-z][a-z0-9-]{1,30}$`)
	identRe = regexp.MustCompile(`^[a-z][a-z0-9_]{1,63}$`)
)

// Store is the registry (database colony) plus the admin SQL.
type Store struct {
	d   dialect
	dsn string   // server-level root DSN
	pw  Password // nil: the DSN's password
	db  *sql.DB  // database colony
}

// Password makes the admin's password for each new connection: a
// short-lived token (adapters/rdsauth). PostgreSQL only.
type Password func(context.Context) (string, error)

// Open prepares a store for engine (kernel.DBMariaDB or kernel.DBPostgres)
// from a root DSN without a database. Nothing connects until first use, so
// Migrate can create database colony first.
func Open(engine, dsn string) (*Store, error) { return OpenWithPassword(engine, dsn, nil) }

// OpenWithPassword is Open with the password from pw, asked per connection.
func OpenWithPassword(engine, dsn string, pw Password) (*Store, error) {
	d, err := dialectFor(engine)
	if err != nil {
		return nil, err
	}
	db, err := d.open(dsn, "colony", pw)
	if err != nil {
		return nil, err
	}
	return &Store{d: d, dsn: dsn, pw: pw, db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) exec(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return s.db.ExecContext(ctx, s.d.rebind(q), args...)
}

func (s *Store) query(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return s.db.QueryContext(ctx, s.d.rebind(q), args...)
}

func (s *Store) row(ctx context.Context, q string, args ...any) *sql.Row {
	return s.db.QueryRowContext(ctx, s.d.rebind(q), args...)
}

// Migrate creates database colony if missing and applies the engine's
// migrations that have not run yet. Safe to run concurrently and repeatedly.
func (s *Store) Migrate(ctx context.Context) error {
	admin, err := s.d.open(s.dsn, "", s.pw)
	if err != nil {
		return err
	}
	err = s.d.bootstrap(ctx, admin)
	admin.Close()
	if err != nil {
		return err
	}
	if _, err := s.exec(ctx, "CREATE TABLE IF NOT EXISTS schema_migrations (version VARCHAR(64) NOT NULL PRIMARY KEY)"); err != nil {
		return err
	}
	dir := s.d.migrations()
	entries, err := migrationFS.ReadDir(dir)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	for _, n := range names {
		var v string
		err := s.row(ctx, "SELECT version FROM schema_migrations WHERE version=?", n).Scan(&v)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		body, err := migrationFS.ReadFile(path.Join(dir, n))
		if err != nil {
			return err
		}
		if _, err := s.db.ExecContext(ctx, string(body)); err != nil { // migrations are idempotent
			return errs.Wrap("migration "+n, err)
		}
		if _, err := s.exec(ctx, "INSERT INTO schema_migrations(version) VALUES (?)", n); err != nil && !s.d.isDup(err) {
			return err
		}
	}
	return nil
}

// Lock takes the global lock on a dedicated connection, waiting up to lockTimeout.
func (s *Store) Lock(ctx context.Context) (func(), error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	got, err := s.d.lock(ctx, conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if !got {
		conn.Close()
		return nil, errors.New("another colony command is running")
	}
	return func() {
		s.d.unlock(conn)
		conn.Close()
	}, nil
}

func checkName(n string) error {
	if !nameRe.MatchString(n) {
		return errors.New("invalid name " + strconv.Quote(n))
	}
	return nil
}

func checkIdent(ids ...string) error {
	for _, id := range ids {
		if !identRe.MatchString(id) {
			return errors.New("invalid identifier " + strconv.Quote(id))
		}
	}
	return nil
}

func notFoundIfNone(res sql.Result) error {
	if n, _ := res.RowsAffected(); n == 0 {
		return errs.ErrNotFound
	}
	return nil
}
