package sqldb

import (
	"strings"
	"testing"

	"github.com/bilaldmr/colony/internal/kernel"
)

func TestSocketDSN(t *testing.T) {
	if got := SocketDSN(kernel.DBPostgres, "/srv/colony/dbsock", "s3cret"); got != "host=/srv/colony/dbsock user=postgres password=s3cret sslmode=disable" {
		t.Errorf("postgres: %s", got)
	}
	want := "root:s3cret@unix(/srv/colony/dbsock/mysqld.sock)/?parseTime=true&multiStatements=true"
	for _, e := range []string{kernel.DBMariaDB, ""} {
		if got := SocketDSN(e, "/srv/colony/dbsock/", "s3cret"); got != want {
			t.Errorf("%q: %s", e, got)
		}
	}
}

func TestDialectFor(t *testing.T) {
	for e, want := range map[string]dialect{"": mariaDB{}, kernel.DBMariaDB: mariaDB{}, kernel.DBPostgres: postgres{}} {
		if d, err := dialectFor(e); err != nil || d != want {
			t.Errorf("%q: %T %v", e, d, err)
		}
	}
	if got := (postgres{}).rebind("a=? AND b=? AND c='x'"); got != "a=$1 AND b=$2 AND c='x'" {
		t.Errorf("rebind: %s", got)
	}
	if got := (mariaDB{}).rebind("a=?"); got != "a=?" {
		t.Errorf("rebind: %s", got)
	}
}

func TestLiterals(t *testing.T) {
	if got := myLit(`a'b\c`); got != `'a''b\\c'` {
		t.Errorf("myLit: %s", got)
	}
	if got := pgLit(`a'b\c`); got != `'a''b\c'` {
		t.Errorf("pgLit: %s", got)
	}
	if got := grantDB(myIdent("site_a_b")); got != "`site\\_a\\_b`" {
		t.Errorf("grantDB: %s", got)
	}
}

func TestInvalidIdentifiers(t *testing.T) {
	s := &Store{} // never reaches the database
	ctx := t.Context()
	for _, bad := range []string{"Site", "x", "a-b", "a`b", `a"b`, "1ab", "a b", strings.Repeat("a", 65)} {
		for name, err := range map[string]error{
			"EnsureUser":         s.EnsureUser(ctx, bad, "pw"),
			"CreateSiteDatabase": s.CreateSiteDatabase(ctx, "site_ok", bad),
			"DropSiteDatabase":   s.DropSiteDatabase(ctx, bad, "cb_ok"),
			"GrantRegistryRead":  s.GrantRegistryRead(ctx, bad),
		} {
			if err == nil || !strings.HasPrefix(err.Error(), "invalid identifier") {
				t.Errorf("%s(%q): %v", name, bad, err)
			}
		}
	}
}

// TestIsolation: each codebase user reaches its own site databases and reads
// the registry, nothing else.
func TestIsolation(t *testing.T) {
	forEach(t, func(t *testing.T, e engine) {
		ctx := t.Context()
		s := newStore(t, e)
		x := uniq("")
		userA, userB := "cb_"+x+"a", "cb_"+x+"b"
		siteA := "site_" + x + "_a" // granted to userA
		siteX := "site_" + x + "xa" // what an unescaped "_" in siteA's grant would match
		siteB := "site_" + x + "_b" // userB's
		pwA := `p'w\a"`             // quoted for SQL, not for a DSN
		for _, u := range []string{userA, userB} {
			dropUser(t, s, e, u)
		}
		for _, d := range []string{siteA, siteX, siteB} {
			dropDB(t, s, e, d)
		}

		if err := s.EnsureUser(ctx, userA, "old"); err != nil {
			t.Fatal(err)
		}
		if err := s.EnsureUser(ctx, userA, pwA); err != nil { // exists: new password
			t.Fatal(err)
		}
		if err := s.EnsureUser(ctx, userB, "pwb"); err != nil {
			t.Fatal(err)
		}
		for range 2 { // idempotent
			if err := s.CreateSiteDatabase(ctx, siteA, userA); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.CreateSiteDatabase(ctx, siteB, userB); err != nil {
			t.Fatal(err)
		}
		if e.pg() {
			mustExec(t, s.db, "CREATE DATABASE "+pgIdent(siteX))
		} else {
			mustExec(t, s.db, "CREATE DATABASE "+myIdent(siteX))
		}

		if _, err := connect(t, e, userA, "old", siteA); err == nil {
			t.Error("old password still works")
		}
		db, err := connect(t, e, userA, pwA, siteA)
		if err != nil {
			t.Fatalf("own site database: %v", err)
		}
		mustExec(t, db, "CREATE TABLE node (nid INT PRIMARY KEY)")
		mustExec(t, db, "INSERT INTO node VALUES (1)")
		db.Close()

		if _, err := connect(t, e, userA, pwA, siteB); err == nil {
			t.Error("userA opened userB's site database")
		}
		if !e.pg() {
			if _, err := connect(t, e, userA, pwA, siteX); err == nil {
				t.Errorf("the grant on %s also matches %s", siteA, siteX)
			}
		}

		// Registry: sites and domains only.
		if err := s.GrantRegistryRead(ctx, userA); err != nil {
			t.Fatal(err)
		}
		reg, err := connect(t, e, userA, pwA, "colony")
		if err != nil {
			t.Fatalf("registry: %v", err)
		}
		for _, q := range []string{"SELECT COUNT(*) FROM sites", "SELECT COUNT(*) FROM domains"} {
			var n int
			if err := reg.QueryRowContext(ctx, q).Scan(&n); err != nil {
				t.Errorf("%s: %v", q, err)
			}
		}
		if _, err := reg.ExecContext(ctx, "SELECT name FROM codebases"); err == nil {
			t.Error("userA read codebases")
		}
		if _, err := reg.ExecContext(ctx, "DELETE FROM sites"); err == nil {
			t.Error("userA wrote the registry")
		}
		if _, err := connect(t, e, userB, "pwb", "colony"); err == nil {
			t.Error("userB opened the registry without a grant")
		}
		if e.pg() {
			for _, d := range []string{"postgres", "template1"} {
				if _, err := connect(t, e, userA, pwA, d); err == nil {
					t.Errorf("userA opened %s", d)
				}
			}
		}

		// Drop: the database goes and, on MariaDB, the grant with it.
		for range 2 { // again: nothing to revoke or drop
			if err := s.DropSiteDatabase(ctx, siteA, userA); err != nil {
				t.Fatal(err)
			}
		}
		if e.pg() {
			var n int
			if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM pg_database WHERE datname=$1", siteA).Scan(&n); err != nil || n != 0 {
				t.Errorf("still there: %d %v", n, err)
			}
		} else {
			mustExec(t, s.db, "CREATE DATABASE "+myIdent(siteA)) // re-created by someone else
		}
		if _, err := connect(t, e, userA, pwA, siteA); err == nil {
			t.Error("userA still reaches the dropped database")
		}
	})
}

func TestAdminErrors(t *testing.T) {
	forEach(t, func(t *testing.T, e engine) {
		ctx := t.Context()
		s := newStore(t, e)
		x := uniq("")
		user, db := "cb_"+x, "site_"+x
		dropUser(t, s, e, user)
		dropDB(t, s, e, db)
		if err := s.EnsureUser(cancelled(), user, "pw"); err == nil {
			t.Error("EnsureUser: want error")
		}
		if err := s.CreateSiteDatabase(cancelled(), db, user); err == nil {
			t.Error("CreateSiteDatabase cancelled: want error")
		}
		if err := s.CreateSiteDatabase(ctx, db, "cb_"+x+"none"); err == nil {
			t.Error("CreateSiteDatabase for a missing user: want error")
		}
		if err := s.DropSiteDatabase(cancelled(), db, user); err == nil {
			t.Error("DropSiteDatabase: want error")
		}
		if err := s.GrantRegistryRead(ctx, "cb_"+x+"none"); err == nil {
			t.Error("GrantRegistryRead for a missing user: want error")
		}
	})
}
