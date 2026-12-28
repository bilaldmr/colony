package backup

import (
	"errors"
	"io/fs"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/bilaldmr/colony/internal/kernel"
)

// noStaging asserts that no scratch area, staged tree or archive part was
// left behind.
func noStaging(t *testing.T, e *env) {
	t.Helper()
	if len(e.store.open) != 0 {
		t.Errorf("left behind: %v", e.store.open)
	}
	if ls := e.store.list("staged"); len(ls) != 0 {
		t.Errorf("staged trees left: %v", ls)
	}
}

// putArchive stores a good archive of shop and returns its reference.
func putArchive(t *testing.T, e *env, db string) string {
	t.Helper()
	e.store.put("in/a.tar.gz.age", string(goodArchive(t, "shop", "cb", db)))
	return "in/a.tar.gz.age"
}

func readT(t *testing.T, e *env, name string) string {
	t.Helper()
	b, ok := e.store.get(name)
	if !ok {
		t.Fatalf("%s missing", name)
	}
	return b
}

func TestRestoreRoundTrip(t *testing.T) {
	ctx := t.Context()
	e := newEnv(t)
	e.addSite(t, "shop", "cb", map[string]string{"files/cb/shop/a.txt": "original", "private/cb/shop/k.txt": "key"})
	arch, err := e.Backup(ctx, "shop")
	if err != nil {
		t.Fatal(err)
	}
	// The site changes after the backup.
	e.store.put("files/cb/shop/a.txt", "changed")
	e.store.put("files/cb/shop/new.txt", "new")
	e.dumps.content = "-- later dump\n"
	e.sites.calls = nil
	e.dumps.calls = nil

	if err := e.Restore(ctx, "shop", arch, "", "id.key"); err != nil {
		t.Fatal(err)
	}
	if e.crypt.identity != "id.key" {
		t.Errorf("identity = %q", e.crypt.identity)
	}
	if readT(t, e, "files/cb/shop/a.txt") != "original" {
		t.Error("files not restored")
	}
	if _, ok := e.store.get("files/cb/shop/new.txt"); ok {
		t.Error("file added after the backup survived")
	}
	if readT(t, e, "private/cb/shop/k.txt") != "key" {
		t.Error("private not restored")
	}
	if e.dumps.loaded != "-- dump\n" {
		t.Errorf("loaded dump %q, want the archived one", e.dumps.loaded)
	}
	wantSites := []string{
		"Manifest:shop", "Manifest:shop", // prepareTarget, then Backup's own
		"Recreate:shop", "SetStatus:shop:installing",
		"ClearCache:shop", "SetStatus:shop:active",
	}
	if !reflect.DeepEqual(e.sites.calls, wantSites) {
		t.Errorf("sites calls = %v\nwant %v", e.sites.calls, wantSites)
	}
	if want := []string{"Validate:db.sql", "Dump:site_shop", "Validate:db.sql", "Load:site_shop:cb_cb"}; !reflect.DeepEqual(e.dumps.calls, want) {
		t.Errorf("dump calls = %v, want %v", e.dumps.calls, want)
	}
	if e.routes.n != 1 || !e.lock.unlocked {
		t.Errorf("routes %d unlocked %v", e.routes.n, e.lock.unlocked)
	}
	if e.sites.m["shop"].Status != kernel.StatusActive {
		t.Errorf("status = %s", e.sites.m["shop"].Status)
	}
	// The pre-restore backup of the live site exists next to the first one.
	if ls := e.store.list("backups/shop"); len(ls) != 2 {
		t.Errorf("backups = %v, want 2", ls)
	}
	noStaging(t, e)
}

func TestRestoreNewSite(t *testing.T) {
	for _, tt := range []struct {
		name, as    string
		target      string
		wantDomains int
	}{
		{"as a new name: only the primary domain", "copy", "copy", 0},
		{"site gone: manifest domains", "", "shop", 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			e := newEnv(t)
			arch := putArchive(t, e, "")
			if err := e.Restore(ctx, "shop", arch, tt.as, ""); err != nil {
				t.Fatal(err)
			}
			if got := e.sites.m[tt.target]; got.Status != kernel.StatusActive || len(got.Domains) != tt.wantDomains || got.Codebase != "cb" {
				t.Errorf("site = %+v", got)
			}
			if readT(t, e, "files/cb/"+tt.target+"/a.txt") != "from archive" {
				t.Error("files not in place")
			}
			if want := "Load:site_" + tt.target + ":cb_cb"; e.dumps.calls[len(e.dumps.calls)-1] != want {
				t.Errorf("dump calls = %v, want last %s", e.dumps.calls, want)
			}
			// Nothing was backed up: there was no live site.
			if ls := e.store.list("backups/" + tt.target); len(ls) != 0 {
				t.Error("pre-restore backup made for a missing site")
			}
			noStaging(t, e)
		})
	}
}

func TestRestoreUnfinishedTarget(t *testing.T) {
	e := newEnv(t)
	e.sites.m["shop"] = kernel.SiteManifest{Name: "shop", Codebase: "cb", Status: kernel.StatusFailed}
	arch := putArchive(t, e, "mariadb")
	if err := e.Restore(t.Context(), "shop", arch, "", ""); err != nil {
		t.Fatal(err)
	}
	if e.sites.m["shop"].Status != kernel.StatusActive {
		t.Error("not active")
	}
	for _, c := range e.dumps.calls {
		if strings.HasPrefix(c, "Dump:") {
			t.Error("a failed site must not be backed up")
		}
	}
}

func TestRestoreErrors(t *testing.T) {
	type tc struct {
		name  string
		name_ string // site name argument ("" = shop)
		as    string
		setup func(t *testing.T, e *env, archive string)
		sub   string
		is    error
	}
	tests := []tc{
		{name: "invalid name", name_: "X", sub: "invalid name"},
		{name: "invalid as", as: "Bad", sub: "invalid name"},
		{name: "lock", setup: func(_ *testing.T, e *env, _ string) { e.lock.err = errBoom }, is: errBoom},
		{name: "scratch", setup: func(_ *testing.T, e *env, _ string) { e.store.fail["Scratch"] = errBoom }, is: errBoom},
		{name: "stage files", setup: func(_ *testing.T, e *env, _ string) { e.store.fail["NewTree:files"] = errBoom }, is: errBoom},
		{name: "stage private", setup: func(_ *testing.T, e *env, _ string) { e.store.fail["NewTree:private"] = errBoom }, is: errBoom},
		{name: "archive missing", setup: func(t *testing.T, e *env, a string) { delete(e.store.fs, a) }, sub: "archive ", is: fs.ErrNotExist},
		{name: "open archive", setup: func(t *testing.T, e *env, _ string) { e.store.fail["OpenArchive"] = errBoom }, sub: "archive ", is: errBoom},
		{name: "unsafe archive", setup: func(t *testing.T, e *env, a string) {
			e.store.put(a, string(buildArchive(t, []entry{{name: "../evil", body: "x"}})))
		}, sub: "unsafe entry"},
		{name: "no site.json", setup: func(t *testing.T, e *env, a string) {
			e.store.put(a, string(buildArchive(t, []entry{{name: "db.sql", body: "x"}})))
		}, sub: "archive ", is: fs.ErrNotExist},
		{name: "bad site.json", setup: func(t *testing.T, e *env, a string) {
			e.store.put(a, string(buildArchive(t, []entry{{name: "site.json", body: "{nope"}, {name: "db.sql", body: "x"}})))
		}, sub: "site.json"},
		{name: "other site", name_: "blog", sub: "is a backup of site shop, not blog"},
		{name: "other engine", setup: func(t *testing.T, e *env, a string) { e.store.put(a, string(goodArchive(t, "shop", "cb", "postgres"))) }, sub: "holds a postgres dump, this colony runs mariadb"},
		{name: "old archive, other engine", setup: func(_ *testing.T, e *env, _ string) { e.DB = "postgres" }, sub: "holds a mariadb dump, this colony runs postgres"},
		{name: "truncated dump", setup: func(_ *testing.T, e *env, _ string) { e.dumps.validateErr = errBoom }, sub: "db.sql", is: errBoom},
		{name: "manifest lookup", setup: func(_ *testing.T, e *env, _ string) { e.sites.err["Manifest"] = errBoom }, is: errBoom},
		{name: "recreate new", setup: func(_ *testing.T, e *env, _ string) { e.sites.err["Recreate"] = errBoom }, is: errBoom},
		{name: "other codebase", setup: func(_ *testing.T, e *env, _ string) {
			e.sites.m["shop"] = kernel.SiteManifest{Name: "shop", Codebase: "elsewhere", Status: kernel.StatusActive}
		}, sub: "site shop is in codebase elsewhere, the backup is from cb"},
		{name: "deleting target", setup: func(_ *testing.T, e *env, _ string) {
			e.sites.m["shop"] = kernel.SiteManifest{Name: "shop", Codebase: "cb", Status: kernel.StatusDeleting}
		}, sub: "site shop is deleting"},
		{name: "pre-backup fails", setup: func(_ *testing.T, e *env, _ string) {
			e.addSite(t0, "shop", "cb", nil)
			e.dumps.dumpErr = errBoom
		}, sub: "backup of the current site shop", is: errBoom},
		{name: "recreate live", setup: func(_ *testing.T, e *env, _ string) {
			e.addSite(t0, "shop", "cb", nil)
			e.sites.err["Recreate"] = errBoom
		}, is: errBoom},
		{name: "set installing", setup: func(_ *testing.T, e *env, _ string) {
			e.addSite(t0, "shop", "cb", nil)
			e.sites.err["SetStatus:installing"] = errBoom
		}, is: errBoom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			arch := putArchive(t, e, "")
			if tt.setup != nil {
				t0 = t
				tt.setup(t, e, arch)
			}
			n := tt.name_
			if n == "" {
				n = "shop"
			}
			err := e.Restore(t.Context(), n, arch, tt.as, "")
			if err == nil {
				t.Fatal("want error")
			}
			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Errorf("err = %v, want %v", err, tt.is)
			}
			if tt.sub != "" && !hasErr(err, tt.sub) {
				t.Errorf("err = %v, want containing %q", err, tt.sub)
			}
			for _, c := range e.dumps.calls {
				if strings.HasPrefix(c, "Load:") {
					t.Error("database replaced despite an earlier failure")
				}
			}
			noStaging(t, e)
		})
	}
}

var t0 *testing.T // for addSite inside table setups

// A failure after the target was prepared marks it failed and, when the
// live site was backed up first, names that backup.
func TestRestoreFailureAfterPrepare(t *testing.T) {
	tests := []struct {
		name  string
		live  bool
		setup func(*env)
		sub   string
		is    error
	}{
		{"load", false, func(e *env) { e.dumps.loadErr = errBoom }, "", errBoom},
		{"load keeps the pre-restore backup", true, func(e *env) { e.dumps.loadErr = errBoom }, "failed; the site as it was is in ", errBoom},
		{"replace files", false, func(e *env) { e.store.fail["Replace:files"] = errBoom }, "", errBoom},
		{"replace private", false, func(e *env) { e.store.fail["Replace:private"] = errBoom }, "", errBoom},
		{"routes", false, func(e *env) { e.routes.err = errBoom }, "", errBoom},
		{"cache clear", false, func(e *env) { e.sites.err["ClearCache"] = errBoom }, "", errBoom},
		{"activate", false, func(e *env) { e.sites.err["SetStatus:active"] = errBoom }, "", errBoom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			arch := putArchive(t, e, "")
			if tt.live {
				e.addSite(t, "shop", "cb", nil)
			}
			tt.setup(e)
			err := e.Restore(t.Context(), "shop", arch, "", "")
			if err == nil {
				t.Fatal("want error")
			}
			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Errorf("err = %v, want %v", err, tt.is)
			}
			if tt.sub != "" && !hasErr(err, tt.sub) {
				t.Errorf("err = %v, want containing %q", err, tt.sub)
			}
			if tt.live != hasErr(err, "failed; the site as it was is in") {
				t.Errorf("pre-restore backup mention = %v, want %v (%v)", !tt.live, tt.live, err)
			}
			if got := e.sites.m["shop"].Status; got != kernel.StatusFailed {
				t.Errorf("status = %s, want failed", got)
			}
			noStaging(t, e)
		})
	}
}

func TestReadManifestEmptyEngineIsMariaDB(t *testing.T) {
	e := newEnv(t)
	sc := fstest.MapFS{"site.json": {Data: []byte(`{"name":"shop","codebase":"cb"}`)}, "db.sql": {}}
	m, err := e.readManifest("a", sc, "shop")
	if err != nil || m.DB != kernel.DBMariaDB {
		t.Errorf("m = %+v, err = %v", m, err)
	}
}
