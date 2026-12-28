package backup

import (
	"errors"
	"io/fs"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

func copyEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.sites.rt["cb"], e.sites.rt["stage"], e.sites.rt["wp"] = kernel.RuntimeDrupal, kernel.RuntimeDrupal, kernel.RuntimeWordPress
	e.addSite(t, "shop", "cb", map[string]string{
		"files/cb/shop/a.txt":        "A",
		"files/cb/shop/sub/b.txt":    "B",
		"files/cb/shop/styles/x.css": "derived",
		"private/cb/shop/k.txt":      "K",
	})
	return e
}

func TestCopyToNewSite(t *testing.T) {
	e := copyEnv(t)
	if err := e.Copy(t.Context(), "shop", "shop-stage", "stage"); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"files/stage/shop-stage/a.txt": "A", "files/stage/shop-stage/sub/b.txt": "B", "private/stage/shop-stage/k.txt": "K",
		"files/cb/shop/a.txt": "A", // the source is untouched
	} {
		if got, _ := e.store.get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if _, ok := e.store.get("files/stage/shop-stage/styles/x.css"); ok {
		t.Error("derived directory copied")
	}
	m := e.sites.m["shop-stage"]
	if m.Codebase != "stage" || m.Status != kernel.StatusActive || len(m.Domains) != 0 {
		t.Errorf("target = %+v (only its primary domain, from Recreate)", m)
	}
	if !slices.Equal(e.dumps.calls, []string{"Dump:site_shop", "Validate:db.sql", "Load:site_shop_stage:cb_stage"}) || e.dumps.loaded != "-- dump\n" {
		t.Errorf("dumps = %v, loaded %q", e.dumps.calls, e.dumps.loaded)
	}
	if e.routes.n != 1 || !slices.Contains(e.sites.calls, "ClearCache:shop-stage") || !e.lock.unlocked {
		t.Errorf("routes %d, calls %v, unlocked %v", e.routes.n, e.sites.calls, e.lock.unlocked)
	}
	if ls := e.store.list("backups"); len(ls) != 0 {
		t.Errorf("a new target needs no backup: %v", ls)
	}
	noStaging(t, e)
}

// Onto a live site: its codebase by default, its domains kept, backed up first.
func TestCopyOntoLiveSite(t *testing.T) {
	e := copyEnv(t)
	e.addSite(t, "shop-stage", "stage", map[string]string{"files/stage/shop-stage/old.txt": "old"})
	if err := e.Copy(t.Context(), "shop", "shop-stage", ""); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.store.get("files/stage/shop-stage/old.txt"); ok {
		t.Error("old files kept")
	}
	if got, _ := e.store.get("files/stage/shop-stage/a.txt"); got != "A" {
		t.Errorf("a.txt = %q", got)
	}
	if m := e.sites.m["shop-stage"]; m.Codebase != "stage" || len(m.Domains) != 2 || m.Status != kernel.StatusActive {
		t.Errorf("target = %+v", m)
	}
	if ls := e.store.list("backups/shop-stage"); len(ls) != 1 {
		t.Errorf("backup of the live target: %v", ls)
	}
	noStaging(t, e)
}

func TestCopyErrors(t *testing.T) {
	tests := []struct {
		name         string
		src, dst, cb string
		setup        func(*env)
		want         string
		is           error
	}{
		{"invalid source", "X", "copy", "", func(*env) {}, "invalid name", nil},
		{"invalid target", "shop", "X", "", func(*env) {}, "invalid name", nil},
		{"onto itself", "shop", "shop", "", func(*env) {}, "onto itself", nil},
		{"lock", "shop", "copy", "", func(e *env) { e.lock.err = errBoom }, "", errBoom},
		{"missing source", "ghost", "copy", "", func(*env) {}, "site ghost", errs.ErrNotFound},
		{"inactive source", "shop", "copy", "", func(e *env) {
			e.sites.m["shop"] = kernel.SiteManifest{Name: "shop", Codebase: "cb", Status: kernel.StatusFailed}
		}, "site shop is failed", nil},
		{"target lookup", "shop", "copy", "", func(e *env) { e.sites.err["Manifest:copy"] = errBoom }, "", errBoom},
		{"other runtime", "shop", "copy", "wp", func(*env) {}, "codebase cb runs drupal, wp runs wordpress", nil},
		{"source runtime", "shop", "copy", "stage", func(e *env) { e.sites.err["Runtime:cb"] = errBoom }, "", errBoom},
		{"target runtime", "shop", "copy", "nope", func(*env) {}, "", errs.ErrNotFound},
		{"scratch", "shop", "copy", "", func(e *env) { e.store.fail["Scratch"] = errBoom }, "", errBoom},
		{"dump", "shop", "copy", "", func(e *env) { e.dumps.dumpErr = errBoom }, "", errBoom},
		{"truncated dump", "shop", "copy", "", func(e *env) { e.dumps.validateErr = errBoom }, "database dump", errBoom},
		{"stage tree", "shop", "copy", "", func(e *env) { e.store.fail["NewTree:private"] = errBoom }, "", errBoom},
		{"copy files", "shop", "copy", "", func(e *env) { e.store.fail["Mkdir"] = errBoom }, "site shop files", errBoom},
		{"install", "shop", "copy", "", func(e *env) { e.dumps.loadErr = errBoom }, "", errBoom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := copyEnv(t)
			tt.setup(e)
			err := e.Copy(t.Context(), tt.src, tt.dst, tt.cb)
			if err == nil || (tt.want != "" && !hasErr(err, tt.want)) || (tt.is != nil && !errors.Is(err, tt.is)) {
				t.Fatalf("err = %v, want %q / %v", err, tt.want, tt.is)
			}
			if tt.name != "lock" && !e.lock.unlocked && e.lock.err == nil && tt.want != "invalid name" && tt.want != "onto itself" {
				t.Error("lock not released")
			}
			noStaging(t, e)
		})
	}
}

func TestCopyTree(t *testing.T) {
	src := fstest.MapFS{
		"d/f.txt": {Data: []byte("F")},
		"link":    {Mode: fs.ModeSymlink, Data: []byte("/etc/passwd")},
	}
	store := newMemStorage()
	w, _ := store.NewTree(kernel.TreeFiles)
	if err := copyTree(src, w, nil); err != nil {
		t.Fatal(err)
	}
	if ls := store.list("staged"); !slices.Equal(ls, []string{".restore-1/d", ".restore-1/d/f.txt"}) {
		t.Errorf("staged = %v (symlinks skipped)", ls)
	}
	for _, bad := range []string{"d", "d/f.txt"} {
		if err := copyTree(failFS{FS: src, fail: map[string]bool{bad: true}}, w, nil); !errors.Is(err, errBoom) {
			t.Errorf("open %s: err = %v", bad, err)
		}
	}
	missing, _ := fs.Sub(src, "nope")
	if err := copyTree(missing, w, nil); err != nil {
		t.Errorf("a missing tree: %v", err)
	}
}
