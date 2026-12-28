package localfs

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureDir(t *testing.T) {
	root := t.TempDir()
	d := filepath.Join(root, "a", "b")
	if err := ensureDir(d, 0o750); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(d); fi.Mode().Perm() != 0o750 {
		t.Errorf("mode %v", fi.Mode())
	}
	// different mode is applied, same mode is a no-op (no chmod call)
	calls := 0
	old := chmodDir
	chmodDir = func(p string, m fs.FileMode) error { calls++; return old(p, m) }
	defer func() { chmodDir = old }()
	if err := ensureDir(d, 0o750); err != nil || calls != 0 {
		t.Errorf("same mode: err=%v calls=%d", err, calls)
	}
	if err := ensureDir(d, 0o700); err != nil || calls != 1 {
		t.Errorf("new mode: err=%v calls=%d", err, calls)
	}
	if fi, _ := os.Stat(d); fi.Mode().Perm() != 0o700 {
		t.Errorf("mode %v", fi.Mode())
	}
	// setgid is part of the wanted mode
	if err := ensureDir(d, os.ModeSetgid|0o775); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(d); fi.Mode()&os.ModeSetgid == 0 {
		t.Errorf("setgid missing: %v", fi.Mode())
	}
}

func TestEnsureDirErrors(t *testing.T) {
	root := t.TempDir()
	f := filepath.Join(root, "file")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensureDir(filepath.Join(f, "sub"), 0o750); err == nil {
		t.Error("mkdir under a file succeeded")
	}
	oldStat, oldChmod := stat, chmodDir
	defer func() { stat, chmodDir = oldStat, oldChmod }()
	want := errors.New("boom")
	stat = func(string) (fs.FileInfo, error) { return nil, want }
	if err := ensureDir(filepath.Join(root, "d1"), 0o750); !errors.Is(err, want) {
		t.Errorf("stat: %v", err)
	}
	stat = oldStat
	chmodDir = func(string, fs.FileMode) error { return want }
	if err := os.Mkdir(filepath.Join(root, "d3"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ensureDir(filepath.Join(root, "d3"), 0o700); !errors.Is(err, want) {
		t.Errorf("chmod: %v", err)
	}
}
