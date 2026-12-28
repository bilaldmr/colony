package sqldb

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

type postgres struct{}

// pgLockKey is the advisory lock key of the global colony lock.
const pgLockKey = 0x636f6c6f6e79 // "colony"

func (postgres) open(dsn, dbname string, pw Password) (*sql.DB, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	if dbname == "" {
		dbname = "postgres"
	}
	cfg.Database = dbname
	if pw == nil {
		return stdlib.OpenDB(*cfg), nil
	}
	return stdlib.OpenDB(*cfg, stdlib.OptionBeforeConnect(func(ctx context.Context, c *pgx.ConnConfig) (err error) {
		c.Password, err = pw(ctx)
		return err
	})), nil
}

func pgErr(err error, code string) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == code
}

// exists reports whether q (one bound parameter) returns a row.
func exists(ctx context.Context, db *sql.DB, q, arg string) (bool, error) {
	var one int
	err := db.QueryRowContext(ctx, q, arg).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (postgres) bootstrap(ctx context.Context, admin *sql.DB) error {
	ok, err := exists(ctx, admin, "SELECT 1 FROM pg_database WHERE datname=$1", "colony")
	if err != nil || ok {
		return err
	}
	_, err = admin.ExecContext(ctx, "CREATE DATABASE colony ENCODING 'UTF8'")
	if pgErr(err, "42P04") { // created meanwhile by another colony command
		err = nil
	}
	return err
}

func (postgres) migrations() string { return "migrations/postgres" }

func (postgres) rebind(q string) string {
	var b strings.Builder
	n := 0
	for _, r := range q {
		if r == '?' {
			n++
			b.WriteString("$" + strconv.Itoa(n))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (postgres) isDup(err error) bool { return pgErr(err, "23505") }

// lock polls pg_try_advisory_lock, which never waits, up to lockTimeout.
func (postgres) lock(ctx context.Context, c *sql.Conn) (bool, error) {
	deadline := time.Now().Add(lockTimeout)
	for {
		var got bool
		if err := c.QueryRowContext(ctx, "SELECT pg_try_advisory_lock($1)", int64(pgLockKey)).Scan(&got); err != nil || got {
			return got, err
		}
		if time.Now().After(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (postgres) unlock(c *sql.Conn) {
	_, _ = c.ExecContext(context.Background(), "SELECT pg_advisory_unlock($1)", int64(pgLockKey))
}

func pgIdent(id string) string { return `"` + id + `"` }

// pgLit quotes a literal (standard_conforming_strings is on since PostgreSQL 9.1).
func pgLit(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func (postgres) ensureUser(ctx context.Context, db *sql.DB, user, password string) error {
	ok, err := exists(ctx, db, "SELECT 1 FROM pg_roles WHERE rolname=$1", user)
	if err != nil {
		return err
	}
	verb := "CREATE"
	if ok {
		verb = "ALTER"
	}
	if _, err = db.ExecContext(ctx, verb+" ROLE "+pgIdent(user)+" LOGIN PASSWORD "+pgLit(password)); err != nil {
		return err
	}
	// A managed server's admin is no superuser: it must be a member of the
	// role to give it databases, load dumps as it and drop its databases.
	// For a superuser this is a no-op.
	_, err = db.ExecContext(ctx, "GRANT "+pgIdent(user)+" TO CURRENT_USER")
	return err
}

// createSiteDB makes user the owner of name, so it owns everything Drupal
// creates there, and takes PUBLIC's CONNECT away so other roles cannot get in.
// CREATE DATABASE cannot run in a transaction: each statement is its own.
func (postgres) createSiteDB(ctx context.Context, db *sql.DB, name, user string) error {
	ok, err := exists(ctx, db, "SELECT 1 FROM pg_database WHERE datname=$1", name)
	if err != nil {
		return err
	}
	d, u := pgIdent(name), pgIdent(user)
	q := "CREATE DATABASE " + d + " OWNER " + u + " ENCODING 'UTF8'"
	if ok {
		q = "ALTER DATABASE " + d + " OWNER TO " + u
	}
	return execAll(ctx, db, q, "REVOKE ALL ON DATABASE "+d+" FROM PUBLIC")
}

// dropSiteDB drops name, closing its connections. The owner's rights go with it.
func (postgres) dropSiteDB(ctx context.Context, db *sql.DB, name, _ string) error {
	_, err := db.ExecContext(ctx, "DROP DATABASE IF EXISTS "+pgIdent(name)+" WITH (FORCE)")
	return err
}

func (postgres) grantRegistryRead(ctx context.Context, db *sql.DB, user string) error {
	u := pgIdent(user)
	return execAll(ctx, db,
		"REVOKE ALL ON DATABASE colony FROM PUBLIC",
		// Codebase roles have no business in the maintenance databases either.
		"REVOKE CONNECT, TEMP ON DATABASE postgres FROM PUBLIC",
		"REVOKE CONNECT, TEMP ON DATABASE template1 FROM PUBLIC",
		"GRANT CONNECT ON DATABASE colony TO "+u,
		"GRANT USAGE ON SCHEMA public TO "+u,
		"GRANT SELECT ON sites, domains TO "+u,
	)
}
