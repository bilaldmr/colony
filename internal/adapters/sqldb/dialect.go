package sqldb

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/go-sql-driver/mysql"

	"github.com/bilaldmr/colony/internal/kernel"
)

// dialect is everything that differs between the engines. Names reaching
// the admin SQL are already checked against identRe.
type dialect interface {
	open(dsn, dbname string, pw Password) (*sql.DB, error) // dbname "" = no database (MariaDB) or "postgres"; pw may be nil
	bootstrap(ctx context.Context, admin *sql.DB) error
	migrations() string
	rebind(q string) string // "?" placeholders as the driver wants them
	isDup(err error) bool
	lock(ctx context.Context, c *sql.Conn) (bool, error) // waits up to lockTimeout
	unlock(c *sql.Conn)
	ensureUser(ctx context.Context, db *sql.DB, user, password string) error
	createSiteDB(ctx context.Context, db *sql.DB, name, user string) error
	dropSiteDB(ctx context.Context, db *sql.DB, name, user string) error
	grantRegistryRead(ctx context.Context, db *sql.DB, user string) error
}

func dialectFor(engine string) (dialect, error) {
	switch engine {
	case kernel.DBMariaDB, "":
		return mariaDB{}, nil
	case kernel.DBPostgres:
		return postgres{}, nil
	}
	return nil, errors.New("unknown database engine " + strconv.Quote(engine))
}

// SocketDSN is the root DSN over the unix socket in sockDir (<DataDir>/dbsock).
func SocketDSN(engine, sockDir, rootPassword string) string {
	if engine == kernel.DBPostgres {
		return "host=" + sockDir + " user=postgres password=" + rootPassword + " sslmode=disable"
	}
	return "root:" + rootPassword + "@unix(" + filepath.Join(sockDir, "mysqld.sock") + ")/?parseTime=true&multiStatements=true"
}

// TCPDSN is the admin DSN of a database server outside the stack, over TLS
// verified against db.CAFile when it is set. Without it, TLS is used if the
// server offers it, unverified.
func TCPDSN(db kernel.Database, password string) (string, error) {
	port := strconv.Itoa(db.Port)
	if db.Engine == kernel.DBPostgres {
		dsn := "host=" + connVal(db.Host) + " port=" + port + " user=" + connVal(db.User) + " password=" + connVal(password) + " sslmode=prefer"
		if db.CAFile != "" {
			dsn += " sslmode=verify-full sslrootcert=" + connVal(db.CAFile)
		}
		return dsn, nil
	}
	cfg := mysql.NewConfig()
	cfg.Net, cfg.Addr, cfg.User, cfg.Passwd = "tcp", net.JoinHostPort(db.Host, port), db.User, password
	cfg.TLSConfig = "preferred"
	if db.CAFile != "" {
		pem, err := os.ReadFile(db.CAFile)
		if err != nil {
			return "", err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return "", errors.New(db.CAFile + ": no PEM certificates")
		}
		// FormatDSN cannot write a *tls.Config: register it by name (an
		// error is only for the reserved names).
		_ = mysql.RegisterTLSConfig("colony", &tls.Config{RootCAs: pool, ServerName: db.Host, MinVersion: tls.VersionTLS12})
		cfg.TLSConfig = "colony"
	}
	return cfg.FormatDSN(), nil
}

// connVal quotes a libpq keyword/value: backslash escapes, not SQL's ”.
func connVal(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// execAll runs qs in order, stopping at the first error.
func execAll(ctx context.Context, db *sql.DB, qs ...string) error {
	for _, q := range qs {
		if _, err := db.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}
