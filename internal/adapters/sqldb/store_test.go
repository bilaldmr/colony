package sqldb

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bilaldmr/colony/internal/codebase"
	"github.com/bilaldmr/colony/internal/kernel/errs"
	"github.com/bilaldmr/colony/internal/site"
)

func TestOpenErrors(t *testing.T) {
	if _, err := Open("oracle", ""); err == nil || !strings.Contains(err.Error(), `"oracle"`) {
		t.Errorf("unknown engine: %v", err)
	}
	forEach(t, func(t *testing.T, e engine) {
		if _, err := Open(e.name, "port=x"); err == nil {
			t.Error("bad DSN: want error")
		}
	})
}

func TestMigrate(t *testing.T) {
	forEach(t, func(t *testing.T, e engine) {
		ctx := t.Context()
		s := newStore(t, e)
		if err := s.Migrate(ctx); err != nil { // again: nothing to do
			t.Fatal(err)
		}
		var n int
		if err := s.row(ctx, "SELECT COUNT(*) FROM schema_migrations WHERE version=?", "001_init.sql").Scan(&n); err != nil || n != 1 {
			t.Errorf("schema_migrations: %d, %v", n, err)
		}
		if _, err := s.ListCodebases(ctx); err != nil {
			t.Error(err)
		}
	})
}

// testDialect bends the real dialect to reach Migrate's error paths.
type testDialect struct {
	dialect
	dir string            // migrations directory, "" = the real one
	q   map[string]string // query rewrites before rebind
}

func (d testDialect) migrations() string {
	if d.dir != "" {
		return d.dir
	}
	return d.dialect.migrations()
}

func (d testDialect) rebind(q string) string {
	for from, to := range d.q {
		q = strings.Replace(q, from, to, 1)
	}
	return d.dialect.rebind(q)
}

func TestMigrateErrors(t *testing.T) {
	forEach(t, func(t *testing.T, e engine) {
		ctx := t.Context()
		s := newStore(t, e)
		const sel = "SELECT version FROM schema_migrations WHERE version=?"
		rerun := map[string]string{sel: "SELECT version FROM schema_migrations WHERE 1=0 AND version=?"}
		other := "migrations/mariadb"
		if !e.pg() {
			other = "migrations/postgres"
		}
		with := func(dir string, q map[string]string) error {
			return (&Store{d: testDialect{s.d, dir, q}, dsn: e.dsn, db: s.db}).Migrate(ctx)
		}
		// Re-running the (idempotent) migrations tolerates the recorded version.
		if err := with("", rerun); err != nil {
			t.Errorf("rerun: %v", err)
		}
		if err := with("nope", nil); err == nil {
			t.Error("missing migrations dir: want error")
		}
		if err := with("", map[string]string{sel: "SELECT nope FROM schema_migrations WHERE version=?"}); err == nil {
			t.Error("version lookup: want error")
		}
		if err := with("migrations", rerun); err == nil { // entries are directories
			t.Error("unreadable migration: want error")
		}
		if err := with(other, rerun); err == nil || !strings.HasPrefix(err.Error(), "migration 001_init.sql: ") {
			t.Errorf("failing migration: %v", err)
		}
		bad := map[string]string{sel: rerun[sel], "INSERT INTO schema_migrations": "INSERT INTO no_such_table"}
		if err := with("", bad); err == nil {
			t.Error("recording a version: want error")
		}

		if err := (&Store{d: s.d, dsn: "port=x"}).Migrate(ctx); err == nil {
			t.Error("bad admin DSN: want error")
		}
		if err := s.Migrate(cancelled()); err == nil {
			t.Error("cancelled: want error")
		}
		closed := newStore(t, e)
		closed.Close()
		if err := closed.Migrate(ctx); err == nil {
			t.Error("closed store: want error")
		}
	})
}

// TestBootstrapRace has database colony look missing to the existence check
// (a temporary pg_database shadows the catalog), as when another command
// creates it meanwhile: CREATE DATABASE then fails with 42P04, which is fine.
func TestBootstrapRace(t *testing.T) {
	forEach(t, func(t *testing.T, e engine) {
		if !e.pg() {
			t.Skip("MariaDB uses CREATE DATABASE IF NOT EXISTS")
		}
		newStore(t, e) // colony exists
		ctx := t.Context()
		admin, err := postgres{}.open(e.dsn, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer admin.Close()
		admin.SetMaxOpenConns(1) // the temp table lives on one connection
		mustExec(t, admin, "CREATE TEMP TABLE pg_database (datname name)")
		if ok, err := exists(ctx, admin, "SELECT 1 FROM pg_database WHERE datname=$1", "colony"); ok || err != nil {
			t.Fatalf("shadowing failed: %v %v", ok, err)
		}
		if err := (postgres{}).bootstrap(ctx, admin); err != nil {
			t.Error(err)
		}
	})
}

func TestCodebases(t *testing.T) {
	forEach(t, func(t *testing.T, e engine) {
		ctx := t.Context()
		s := newStore(t, e)
		name := uniq("cb")
		dropCodebase(t, s, name)
		c := codebase.Codebase{Name: name, Image: "img:1", Port: 8080, Docroot: "web", Runtime: "wordpress"}
		if err := s.AddCodebase(ctx, c); err != nil {
			t.Fatal(err)
		}
		if err := s.AddCodebase(ctx, c); !errors.Is(err, errs.ErrExists) {
			t.Errorf("dup: %v", err)
		}
		if err := s.AddCodebase(ctx, codebase.Codebase{Name: "Bad_Name"}); err == nil || errors.Is(err, errs.ErrExists) {
			t.Errorf("invalid name: %v", err)
		}
		got, err := s.GetCodebase(ctx, name)
		if err != nil || got.Image != "img:1" || got.Port != 8080 || got.Docroot != "web" || got.Runtime != "wordpress" ||
			time.Since(got.CreatedAt).Abs() > time.Hour {
			t.Errorf("get: %+v %v", got, err)
		}
		if _, err := s.GetCodebase(ctx, uniq("none")); !errors.Is(err, errs.ErrNotFound) {
			t.Errorf("get missing: %v", err)
		}

		c.Image, c.Port, c.Docroot = "img:2", 9000, "docroot"
		if err := s.UpdateCodebase(ctx, c); err != nil {
			t.Fatal(err)
		}
		if err := s.UpdateCodebase(ctx, c); err != nil { // unchanged: 0 rows on MariaDB
			t.Errorf("unchanged update: %v", err)
		}
		if got, _ := s.GetCodebase(ctx, name); got.Image != "img:2" || got.Port != 9000 || got.Docroot != "docroot" {
			t.Errorf("after update: %+v", got)
		}
		if err := s.UpdateCodebase(ctx, codebase.Codebase{Name: uniq("none")}); !errors.Is(err, errs.ErrNotFound) {
			t.Errorf("update missing: %v", err)
		}

		other := uniq("cb")
		dropCodebase(t, s, other)
		if err := s.AddCodebase(ctx, codebase.Codebase{Name: other, Image: "i", Port: 80, Docroot: "web"}); err != nil {
			t.Fatal(err)
		}
		all, err := s.ListCodebases(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var mine []string
		for i, c := range all {
			if i > 0 && all[i-1].Name >= c.Name {
				t.Errorf("not sorted: %s, %s", all[i-1].Name, c.Name)
			}
			if c.Name == name || c.Name == other {
				mine = append(mine, c.Name)
			}
		}
		if len(mine) != 2 {
			t.Errorf("list: %v", mine)
		}

		// A codebase with sites cannot go.
		st := uniq("st")
		if err := s.AddSite(ctx, site.Site{Name: st, Codebase: name, Status: "active"}); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteCodebase(ctx, name); err == nil || errors.Is(err, errs.ErrNotFound) {
			t.Errorf("delete with sites: %v", err)
		}
		if err := s.DeleteSite(ctx, st); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteCodebase(ctx, name); err != nil {
			t.Error(err)
		}
		if err := s.DeleteCodebase(ctx, name); !errors.Is(err, errs.ErrNotFound) {
			t.Errorf("delete missing: %v", err)
		}
	})
}

func TestSites(t *testing.T) {
	forEach(t, func(t *testing.T, e engine) {
		ctx := t.Context()
		s := newStore(t, e)
		cb, cb2 := uniq("cb"), uniq("cb")
		for _, n := range []string{cb, cb2} {
			dropCodebase(t, s, n)
			if err := s.AddCodebase(ctx, codebase.Codebase{Name: n, Image: "i", Port: 80, Docroot: "web"}); err != nil {
				t.Fatal(err)
			}
		}
		a, b, c := uniq("a"), uniq("b"), uniq("c")
		for _, st := range []site.Site{{Name: b, Codebase: cb, Status: "installing"}, {Name: a, Codebase: cb, Status: "active"}, {Name: c, Codebase: cb2, Status: "active"}} {
			if err := s.AddSite(ctx, st); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.AddSite(ctx, site.Site{Name: a, Codebase: cb, Status: "active"}); !errors.Is(err, errs.ErrExists) {
			t.Errorf("dup: %v", err)
		}
		if err := s.AddSite(ctx, site.Site{Name: "-x"}); err == nil {
			t.Error("invalid name: want error")
		}
		if err := s.AddSite(ctx, site.Site{Name: uniq("d"), Codebase: uniq("none"), Status: "active"}); err == nil || errors.Is(err, errs.ErrExists) {
			t.Errorf("unknown codebase: %v", err)
		}
		got, err := s.GetSite(ctx, b)
		if err != nil || got.Codebase != cb || got.Status != "installing" || got.CreatedAt.IsZero() {
			t.Errorf("get: %+v %v", got, err)
		}
		if _, err := s.GetSite(ctx, uniq("none")); !errors.Is(err, errs.ErrNotFound) {
			t.Errorf("get missing: %v", err)
		}
		list, err := s.ListSites(ctx, cb)
		if err != nil || len(list) != 2 || list[0].Name != a || list[1].Name != b {
			t.Errorf("list %s: %+v %v", cb, list, err)
		}
		all, err := s.ListSites(ctx, "")
		if err != nil || len(all) < 3 {
			t.Errorf("list all: %d %v", len(all), err)
		}

		if err := s.SetSiteStatus(ctx, b, "active"); err != nil {
			t.Error(err)
		}
		if err := s.SetSiteStatus(ctx, b, "active"); err != nil { // unchanged: 0 rows on MariaDB
			t.Errorf("unchanged status: %v", err)
		}
		if got, _ := s.GetSite(ctx, b); got.Status != "active" {
			t.Errorf("status %q", got.Status)
		}
		if err := s.SetSiteStatus(ctx, uniq("none"), "active"); !errors.Is(err, errs.ErrNotFound) {
			t.Errorf("status missing: %v", err)
		}
		if err := s.DeleteSite(ctx, a); err != nil {
			t.Error(err)
		}
		if err := s.DeleteSite(ctx, a); !errors.Is(err, errs.ErrNotFound) {
			t.Errorf("delete missing: %v", err)
		}
	})
}

func TestDomains(t *testing.T) {
	forEach(t, func(t *testing.T, e engine) {
		ctx := t.Context()
		s := newStore(t, e)
		cb, a, b := uniq("cb"), uniq("a"), uniq("b")
		dropCodebase(t, s, cb)
		if err := s.AddCodebase(ctx, codebase.Codebase{Name: cb, Image: "i", Port: 80, Docroot: "web"}); err != nil {
			t.Fatal(err)
		}
		for _, n := range []string{a, b} {
			if err := s.AddSite(ctx, site.Site{Name: n, Codebase: cb, Status: "active"}); err != nil {
				t.Fatal(err)
			}
		}
		h1, h2, h3 := a+".b.example", a+".a.example", b+".example"
		for _, d := range []site.Domain{{Host: h1, Site: a, Primary: true}, {Host: h2, Site: a}, {Host: h3, Site: b, Primary: true}} {
			if err := s.AddDomain(ctx, d); err != nil {
				t.Fatal(err)
			}
		}
		var taken site.ErrDomainTaken
		if err := s.AddDomain(ctx, site.Domain{Host: h1, Site: b}); !errors.As(err, &taken) || taken.Host != h1 || taken.Site != a {
			t.Errorf("taken: %v", err)
		}
		if err := s.AddDomain(ctx, site.Domain{Host: uniq("h"), Site: uniq("none")}); err == nil || errors.As(err, &taken) {
			t.Errorf("unknown site: %v", err)
		}
		list, err := s.ListDomains(ctx, a)
		want := []site.Domain{{Host: h2, Site: a}, {Host: h1, Site: a, Primary: true}}
		if err != nil || len(list) != 2 || list[0] != want[0] || list[1] != want[1] {
			t.Errorf("list %s: %+v %v", a, list, err)
		}
		all, err := s.ListDomains(ctx, "")
		if err != nil || len(all) < 3 {
			t.Errorf("list all: %d %v", len(all), err)
		}
		if err := s.MoveDomain(ctx, h2, b); err != nil {
			t.Error(err)
		}
		if list, _ := s.ListDomains(ctx, b); len(list) != 2 || list[0] != (site.Domain{Host: h2, Site: b}) {
			t.Errorf("moved: %+v", list)
		}
		if err := s.MoveDomain(ctx, uniq("h"), b); !errors.Is(err, errs.ErrNotFound) {
			t.Errorf("move missing: %v", err)
		}
		if err := s.RemoveDomain(ctx, h2); err != nil {
			t.Error(err)
		}
		if err := s.RemoveDomain(ctx, h2); !errors.Is(err, errs.ErrNotFound) {
			t.Errorf("remove missing: %v", err)
		}
		// Domains go with their site.
		if err := s.DeleteSite(ctx, b); err != nil {
			t.Fatal(err)
		}
		if list, _ := s.ListDomains(ctx, b); len(list) != 0 {
			t.Errorf("cascade: %+v", list)
		}
	})
}

// TestDomainTakenLookupFails: the owner lookup after a duplicate fails for a
// user that may insert domains but not read them.
func TestDomainTakenLookupFails(t *testing.T) {
	forEach(t, func(t *testing.T, e engine) {
		ctx := t.Context()
		s := newStore(t, e)
		cb, st, user := uniq("cb"), uniq("st"), uniq("t_")
		dropCodebase(t, s, cb)
		dropUser(t, s, e, user)
		if err := s.AddCodebase(ctx, codebase.Codebase{Name: cb, Image: "i", Port: 80, Docroot: "web"}); err != nil {
			t.Fatal(err)
		}
		if err := s.AddSite(ctx, site.Site{Name: st, Codebase: cb, Status: "active"}); err != nil {
			t.Fatal(err)
		}
		if err := s.AddDomain(ctx, site.Domain{Host: st + ".example", Site: st}); err != nil {
			t.Fatal(err)
		}
		if err := s.EnsureUser(ctx, user, "pw"); err != nil {
			t.Fatal(err)
		}
		if e.pg() {
			mustExec(t, s.db, "GRANT CONNECT ON DATABASE colony TO "+pgIdent(user))
			mustExec(t, s.db, "GRANT INSERT ON domains TO "+pgIdent(user))
		} else {
			mustExec(t, s.db, "GRANT INSERT ON colony.domains TO "+myIdent(user)+"@'%'")
		}
		ws, err := Open(e.name, userDSN(t, e, user, "pw"))
		if err != nil {
			t.Fatal(err)
		}
		defer ws.Close()
		err = ws.AddDomain(ctx, site.Domain{Host: st + ".example", Site: st})
		var taken site.ErrDomainTaken
		if err == nil || errors.As(err, &taken) {
			t.Errorf("want the lookup's error, got %v", err)
		}
	})
}

// TestScanErrors stores values the scans reject.
func TestScanErrors(t *testing.T) {
	forEach(t, func(t *testing.T, e engine) {
		ctx := t.Context()
		s := newStore(t, e)
		cb, st := uniq("cb"), uniq("st")
		dropCodebase(t, s, cb)
		if err := s.AddCodebase(ctx, codebase.Codebase{Name: cb, Image: "i", Port: 80, Docroot: "web"}); err != nil {
			t.Fatal(err)
		}
		if err := s.AddSite(ctx, site.Site{Name: st, Codebase: cb, Status: "active"}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.exec(ctx, "INSERT INTO domains(host,site,is_primary) VALUES (?,?,2)", st+".example", st); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ListDomains(ctx, st); err == nil {
			t.Error("is_primary 2: want error")
		}
		if !e.pg() {
			return // MariaDB has no TIMESTAMP value that fails to scan into time.Time
		}
		mustExec(t, s.db, "UPDATE codebases SET created_at='infinity' WHERE name=$1", cb)
		mustExec(t, s.db, "UPDATE sites SET created_at='infinity' WHERE name=$1", st)
		if _, err := s.ListCodebases(ctx); err == nil {
			t.Error("codebases: want error")
		}
		if _, err := s.ListSites(ctx, cb); err == nil {
			t.Error("sites: want error")
		}
	})
}

func TestClosedStore(t *testing.T) {
	forEach(t, func(t *testing.T, e engine) {
		ctx := t.Context()
		s := newStore(t, e)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		c := codebase.Codebase{Name: "closed"}
		for name, err := range map[string]error{
			"AddCodebase":    s.AddCodebase(ctx, c),
			"UpdateCodebase": s.UpdateCodebase(ctx, c),
			"DeleteCodebase": s.DeleteCodebase(ctx, "closed"),
			"SetSiteStatus":  s.SetSiteStatus(ctx, "closed", "active"),
			"DeleteSite":     s.DeleteSite(ctx, "closed"),
			"RemoveDomain":   s.RemoveDomain(ctx, "closed"),
			"MoveDomain":     s.MoveDomain(ctx, "closed", "closed"),
		} {
			if err == nil || errors.Is(err, errs.ErrNotFound) || errors.Is(err, errs.ErrExists) {
				t.Errorf("%s: %v", name, err)
			}
		}
		if _, err := s.ListCodebases(ctx); err == nil {
			t.Error("ListCodebases: want error")
		}
		if _, err := s.ListSites(ctx, ""); err == nil {
			t.Error("ListSites: want error")
		}
		if _, err := s.ListDomains(ctx, "x"); err == nil {
			t.Error("ListDomains: want error")
		}
		if _, err := s.Lock(ctx); err == nil {
			t.Error("Lock: want error")
		}
	})
}

func TestLock(t *testing.T) {
	forEach(t, func(t *testing.T, e engine) {
		ctx := t.Context()
		s := newStore(t, e)
		s2 := newStore(t, e) // another colony command
		defer func(d time.Duration) { lockTimeout = d }(lockTimeout)

		unlock, err := s.Lock(ctx)
		if err != nil {
			t.Fatal(err)
		}
		lockTimeout = 0
		if _, err := s2.Lock(ctx); err == nil || err.Error() != "another colony command is running" {
			t.Fatalf("second lock: %v", err)
		}

		// A cancelled wait is an error, before lockTimeout.
		lockTimeout = 5 * time.Second
		tctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		start := time.Now()
		_, err = s2.Lock(tctx)
		cancel()
		if err == nil || time.Since(start) > 3*time.Second {
			t.Errorf("cancelled wait: %v after %v", err, time.Since(start))
		}

		// The second waits until the first lets go.
		go func() {
			time.Sleep(time.Second)
			unlock()
		}()
		start = time.Now()
		unlock2, err := s2.Lock(ctx)
		if err != nil {
			t.Fatalf("waiting lock: %v", err)
		}
		if waited := time.Since(start); waited < 800*time.Millisecond {
			t.Errorf("got the lock after %v, while held", waited)
		}
		unlock2()
		// Released: free again at once.
		lockTimeout = 0
		unlock3, err := s.Lock(ctx)
		if err != nil {
			t.Fatalf("after release: %v", err)
		}
		unlock3()
		if _, err := s.Lock(cancelled()); err == nil {
			t.Error("cancelled context: want error")
		}
	})
}
