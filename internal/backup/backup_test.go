package backup

import (
	"errors"
	"path"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

func TestBackup(t *testing.T) {
	e := newEnv(t)
	e.addSite(t, "shop", "cb", map[string]string{
		"files/cb/shop/a.txt":        "A",
		"files/cb/shop/styles/x.css": "derived",
		"private/cb/shop/k.txt":      "K",
	})
	p, err := e.Backup(t.Context(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	if path.Dir(p) != "backups/shop" || !strings.HasSuffix(p, ".tar.gz.age") {
		t.Errorf("ref = %s", p)
	}
	data, _ := e.store.get(p)
	got := readPlain(t, []byte(data))
	if got["files/a.txt"].body != "A" || got["private/k.txt"].body != "K" || got["db.sql"].body != "-- dump\n" {
		t.Errorf("entries = %v", got)
	}
	if _, ok := got["files/styles/x.css"]; ok {
		t.Error("derived directory archived")
	}
	if !strings.Contains(got["site.json"].body, `"db": "mariadb"`) || !strings.Contains(got["site.json"].body, "alt-shop.test") {
		t.Errorf("site.json = %s", got["site.json"].body)
	}
	// db dumped, validated; scratch removed.
	if want := []string{"Dump:site_shop", "Validate:db.sql"}; !reflect.DeepEqual(e.dumps.calls, want) {
		t.Errorf("dump calls = %v", e.dumps.calls)
	}
	if ls := e.store.list("backups"); len(ls) != 1 || ls[0] != strings.TrimPrefix(p, "backups/") {
		t.Errorf("backups = %v", ls)
	}
	noStaging(t, e)
}

func TestBackupSameSecond(t *testing.T) {
	e := newEnv(t)
	e.addSite(t, "shop", "cb", nil)
	old := now
	now = func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
	defer func() { now = old }()
	var got []string
	for range 3 {
		p, err := e.Backup(t.Context(), "shop")
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, path.Base(p))
	}
	want := []string{"20260102T030405Z.tar.gz.age", "20260102T030405Z-1.tar.gz.age", "20260102T030405Z-2.tar.gz.age"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("names = %v, want %v", got, want)
	}
}

func TestBackupErrors(t *testing.T) {
	tests := []struct {
		name  string
		site  string
		setup func(*env)
		sub   string
		is    error
	}{
		{"invalid name", "X", func(*env) {}, "invalid name", nil},
		{"missing site", "ghost", func(*env) {}, "", errs.ErrNotFound},
		{"installing", "shop", func(e *env) { e.sites.m["shop"] = withStatus(e.sites.m["shop"], kernel.StatusInstalling) }, "site shop is installing", nil},
		{"deleting", "shop", func(e *env) { e.sites.m["shop"] = withStatus(e.sites.m["shop"], kernel.StatusDeleting) }, "site shop is deleting", nil},
		{"scratch", "shop", func(e *env) { e.store.fail["Scratch"] = errBoom }, "", errBoom},
		{"dump", "shop", func(e *env) { e.dumps.dumpErr = errBoom }, "", errBoom},
		{"no dump file", "shop", func(e *env) { e.dumps.noFile = true }, "database dump", nil},
		{"validate", "shop", func(e *env) { e.dumps.validateErr = errBoom }, "database dump", errBoom},
		{"new archive", "shop", func(e *env) { e.store.fail["NewArchive"] = errBoom }, "", errBoom},
		{"seal", "shop", func(e *env) { e.crypt.sealErr = errBoom }, "", errBoom},
		{"write", "shop", func(e *env) { e.store.fail["Write"] = errBoom }, "", errBoom},
		{"commit", "shop", func(e *env) { e.store.fail["Commit"] = errBoom }, "", errBoom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			e.addSite(t, "shop", "cb", nil)
			tt.setup(e)
			p, err := e.Backup(t.Context(), tt.site)
			if err == nil || p != "" {
				t.Fatalf("ref %q err %v", p, err)
			}
			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Errorf("err = %v, want %v", err, tt.is)
			}
			if tt.sub != "" && !hasErr(err, tt.sub) {
				t.Errorf("err = %v, want containing %q", err, tt.sub)
			}
			if ls := e.store.list("backups"); len(ls) != 0 {
				t.Errorf("left behind: %v", ls)
			}
			noStaging(t, e)
		})
	}
}

func withStatus(m kernel.SiteManifest, s string) kernel.SiteManifest { m.Status = s; return m }
