package sqldb

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

type mariaDB struct{}

func (mariaDB) open(dsn, dbname string, pw Password) (*sql.DB, error) {
	if pw != nil {
		return nil, errors.New("token sign-in (db_external.auth) needs PostgreSQL")
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, err
	}
	cfg.DBName = dbname
	cfg.MultiStatements = true
	cfg.ParseTime = true
	return sql.Open("mysql", cfg.FormatDSN())
}

func (mariaDB) bootstrap(ctx context.Context, admin *sql.DB) error {
	_, err := admin.ExecContext(ctx, "CREATE DATABASE IF NOT EXISTS colony CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci")
	return err
}

func (mariaDB) migrations() string { return "migrations/mariadb" }

func (mariaDB) rebind(q string) string { return q }

func myErr(err error, code uint16) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == code
}

func (mariaDB) isDup(err error) bool { return myErr(err, 1062) }

func (mariaDB) lock(ctx context.Context, c *sql.Conn) (bool, error) {
	var got sql.NullInt64
	err := c.QueryRowContext(ctx, "SELECT GET_LOCK('colony', ?)", int(lockTimeout/time.Second)).Scan(&got)
	return got.Valid && got.Int64 == 1, err
}

func (mariaDB) unlock(c *sql.Conn) {
	_, _ = c.ExecContext(context.Background(), "SELECT RELEASE_LOCK('colony')")
}

func myIdent(id string) string { return "`" + id + "`" }

// myLit quotes a literal for statements that cannot take bound parameters.
func myLit(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(s) + "'"
}

func (mariaDB) ensureUser(ctx context.Context, db *sql.DB, user, password string) error {
	u, lit := myIdent(user), myLit(password)
	return execAll(ctx, db,
		"CREATE USER IF NOT EXISTS "+u+"@'%' IDENTIFIED BY "+lit,
		"ALTER USER "+u+"@'%' IDENTIFIED BY "+lit)
}

// grantDB escapes the "_" wildcard in a quoted database name for GRANT and
// REVOKE, so site_a_b does not also match site_axb.
func grantDB(quoted string) string { return strings.ReplaceAll(quoted, "_", `\_`) }

func (mariaDB) createSiteDB(ctx context.Context, db *sql.DB, name, user string) error {
	d := myIdent(name)
	return execAll(ctx, db,
		"CREATE DATABASE IF NOT EXISTS "+d+" CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci",
		"GRANT ALL ON "+grantDB(d)+".* TO "+myIdent(user)+"@'%'")
}

// dropSiteDB revokes user's grant on name (a missing grant is fine), then drops it.
func (mariaDB) dropSiteDB(ctx context.Context, db *sql.DB, name, user string) error {
	d := myIdent(name)
	_, err := db.ExecContext(ctx, "REVOKE ALL PRIVILEGES ON "+grantDB(d)+".* FROM "+myIdent(user)+"@'%'")
	if err != nil && !myErr(err, 1141) { // 1141: no such grant
		return err
	}
	_, err = db.ExecContext(ctx, "DROP DATABASE IF EXISTS "+d)
	return err
}

func (mariaDB) grantRegistryRead(ctx context.Context, db *sql.DB, user string) error {
	u := myIdent(user)
	return execAll(ctx, db,
		"GRANT SELECT ON colony.sites TO "+u+"@'%'",
		"GRANT SELECT ON colony.domains TO "+u+"@'%'")
}
