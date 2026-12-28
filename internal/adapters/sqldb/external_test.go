package sqldb

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"

	"github.com/bilaldmr/colony/internal/kernel"
)

// testCA writes a self-signed CA certificate in PEM to a temp file.
func testCA(t *testing.T) string {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTCPDSNPostgres(t *testing.T) {
	db := kernel.Database{Engine: kernel.DBPostgres, Host: "pg.example.com", Port: 5432, User: "adm"}
	dsn, err := TCPDSN(db, `it's a \\ pass`)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "pg.example.com" || cfg.Port != 5432 || cfg.User != "adm" || cfg.Password != `it's a \\ pass` || cfg.TLSConfig == nil {
		t.Errorf("config %+v", cfg.Config)
	}
	if cfg.TLSConfig.InsecureSkipVerify != true || len(cfg.Fallbacks) == 0 {
		t.Error("without a CA: TLS preferred, unverified, plaintext fallback")
	}
	db.CAFile = testCA(t)
	dsn, err = TCPDSN(db, "pw")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TLSConfig == nil || cfg.TLSConfig.ServerName != "pg.example.com" || cfg.TLSConfig.RootCAs == nil || len(cfg.Fallbacks) != 0 {
		t.Errorf("verify-full: %+v fallbacks %d", cfg.TLSConfig, len(cfg.Fallbacks))
	}
}

func TestTCPDSNMariaDB(t *testing.T) {
	db := kernel.Database{Engine: kernel.DBMariaDB, Host: "my.example.com", Port: 3307, User: "adm"}
	dsn, err := TCPDSN(db, "p@ss:/w")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Addr != "my.example.com:3307" || cfg.User != "adm" || cfg.Passwd != "p@ss:/w" || cfg.TLSConfig != "preferred" {
		t.Errorf("config %+v", cfg)
	}
	db.CAFile = testCA(t)
	if dsn, err = TCPDSN(db, "pw"); err != nil {
		t.Fatal(err)
	}
	if cfg, err = mysql.ParseDSN(dsn); err != nil {
		t.Fatal(err)
	}
	if cfg.TLS == nil || cfg.TLS.ServerName != "my.example.com" || cfg.TLS.RootCAs == nil {
		t.Errorf("verified TLS: %+v", cfg.TLS)
	}

	// A CA file that is missing or holds no certificate is refused.
	db.CAFile = filepath.Join(t.TempDir(), "missing.pem")
	if _, err := TCPDSN(db, "pw"); err == nil {
		t.Error("missing CA: want error")
	}
	os.WriteFile(db.CAFile, []byte("not pem"), 0o600)
	if _, err := TCPDSN(db, "pw"); err == nil || !strings.Contains(err.Error(), "no PEM certificates") {
		t.Errorf("bad CA: %v", err)
	}
}

// A managed server's admin (RDS master user, Cloud SQL, Azure) is no
// superuser: the admin SQL must work with only what such a user has.
func TestLimitedAdmin(t *testing.T) {
	forEach(t, func(t *testing.T, e engine) {
		ctx := t.Context()
		root := newStore(t, e)
		adm, pw := uniq("adm"), "admpw"
		port, _ := strconv.Atoi(os.Getenv("COLONY_TEST_MARIADB_PORT"))
		if e.pg() {
			port, _ = strconv.Atoi(os.Getenv("COLONY_TEST_POSTGRES_PORT"))
			mustExec(t, root.db, "CREATE ROLE "+adm+" LOGIN CREATEDB CREATEROLE PASSWORD '"+pw+"'")
			mustExec(t, root.db, "GRANT CONNECT ON DATABASE colony TO "+adm) // a managed admin owns colony
		} else {
			// RDS for MariaDB's master user: no SUPER, no ALL ON *.*.
			mustExec(t, root.db, "CREATE USER "+adm+"@'%' IDENTIFIED BY '"+pw+"'")
			mustExec(t, root.db, "GRANT SELECT, INSERT, UPDATE, DELETE, CREATE, DROP, RELOAD, PROCESS, REFERENCES, INDEX, ALTER, "+
				"SHOW DATABASES, CREATE TEMPORARY TABLES, LOCK TABLES, EXECUTE, CREATE VIEW, SHOW VIEW, CREATE ROUTINE, "+
				"ALTER ROUTINE, CREATE USER, EVENT, TRIGGER, DELETE HISTORY, SHOW CREATE ROUTINE ON *.* TO "+adm+"@'%' WITH GRANT OPTION")
		}
		host := os.Getenv("COLONY_TEST_DB_HOST")
		dsn, err := TCPDSN(kernel.Database{Engine: e.name, Host: host, Port: port, User: adm}, pw)
		if err != nil {
			t.Fatal(err)
		}
		s, err := Open(e.name, dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		user, db := uniq("cb_"), uniq("site_")
		if err := s.EnsureUser(ctx, user, "userpw"); err != nil {
			t.Fatal("ensure user: ", err)
		}
		if err := s.EnsureUser(ctx, user, "userpw2"); err != nil { // the re-run path: ALTER
			t.Fatal("ensure user again: ", err)
		}
		if err := s.CreateSiteDatabase(ctx, db, user); err != nil {
			t.Fatal("create site database: ", err)
		}
		// The codebase user works in its database.
		ue := engine{e.name, userDSN(t, e, user, "userpw2")}
		d, _ := dialectFor(e.name)
		u, err := d.open(ue.dsn, db, nil)
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, u, "CREATE TABLE t (id int)")
		u.Close()
		if e.pg() {
			// Dump loads run as the codebase role (PGOPTIONS role=...).
			c, err := s.db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.ExecContext(ctx, "SET ROLE "+user); err != nil {
				t.Error("admin cannot act as the codebase role: ", err)
			}
			if _, err := c.ExecContext(ctx, "RESET ROLE"); err != nil {
				t.Fatal(err)
			}
			c.Close()
		}
		if err := s.DropSiteDatabase(ctx, db, user); err != nil {
			t.Fatal("drop site database: ", err)
		}

		// A user without the right to create users gets the server's refusal.
		if e.pg() {
			mustExec(t, root.db, "GRANT CONNECT ON DATABASE colony TO "+user)
		}
		dsn, err = TCPDSN(kernel.Database{Engine: e.name, Host: host, Port: port, User: user}, "userpw2")
		if err != nil {
			t.Fatal(err)
		}
		weak, err := Open(e.name, dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer weak.Close()
		if err := weak.EnsureUser(ctx, uniq("cb_"), "x"); err == nil {
			t.Error("a user without CREATE USER / CREATEROLE created a user")
		}
	})
}

// A token sign-in asks for the password on every new connection; the DSN's
// password is not used.
func TestOpenWithPassword(t *testing.T) {
	forEach(t, func(t *testing.T, e engine) {
		pw := func(context.Context) (string, error) { return "", nil }
		if !e.pg() {
			if _, err := OpenWithPassword(e.name, e.dsn, pw); err == nil || !strings.Contains(err.Error(), "needs PostgreSQL") {
				t.Errorf("MariaDB: %v", err)
			}
			return
		}
		root := newStore(t, e)
		user := uniq("tok")
		mustExec(t, root.db, "CREATE ROLE "+user+" LOGIN SUPERUSER PASSWORD 'tokpw1'")
		t.Cleanup(func() {
			if _, err := root.db.ExecContext(context.Background(), "DROP ROLE "+user); err != nil { //nolint:usetesting // t.Context is cancelled before Cleanup runs
				t.Error(err)
			}
		})

		calls := 0
		s, err := OpenWithPassword(e.name, userDSN(t, e, user, "stale"), func(context.Context) (string, error) {
			calls++
			return "tokpw1", nil
		})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.Migrate(t.Context()); err != nil { // the admin connection, then database colony
			t.Fatal(err)
		}
		if calls < 2 {
			t.Errorf("password asked %d times, want one per connection", calls)
		}

		bad, _ := OpenWithPassword(e.name, userDSN(t, e, user, "tokpw1"), func(context.Context) (string, error) {
			return "", errors.New("no token")
		})
		defer bad.Close()
		if err := bad.Migrate(t.Context()); err == nil || !strings.Contains(err.Error(), "no token") {
			t.Errorf("token error: %v", err)
		}
	})
}
