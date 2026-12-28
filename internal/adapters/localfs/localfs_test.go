package localfs

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/bilaldmr/colony/internal/kernel"
)

var errBoom = errors.New("boom")

func newStorage(t *testing.T) (Storage, string) {
	t.Helper()
	dir := t.TempDir()
	for _, d := range []string{"backups", "files", "private", "tmp"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o775); err != nil {
			t.Fatal(err)
		}
	}
	return New(dir), dir
}

func mode(t *testing.T, p string) fs.FileMode {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode()
}

func wantDir(t *testing.T, p string) {
	t.Helper()
	if m := mode(t, p); !m.IsDir() || m&fs.ModeSetgid == 0 || m.Perm() != 0o775 {
		t.Errorf("%s mode %v, want setgid 775 dir", p, m)
	}
}

func writeT(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readT(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func gone(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s still there: %v", p, err)
	}
}

// seam swaps *v for x until the test ends.
func seam[T any](t *testing.T, v *T, x T) {
	t.Helper()
	old := *v
	*v = x
	t.Cleanup(func() { *v = old })
}

func nonRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
}

func TestCodebase(t *testing.T) {
	s, dir := newStorage(t)
	for range 2 { // idempotent
		if err := s.EnsureCodebase("cb"); err != nil {
			t.Fatal(err)
		}
	}
	wantDir(t, filepath.Join(dir, "files", "cb"))
	wantDir(t, filepath.Join(dir, "private", "cb"))
	wantDir(t, filepath.Join(dir, "tmp", "cb"))
	os.Remove(filepath.Join(dir, "private", "cb", "old"))
	os.Remove(filepath.Join(dir, "private", "cb", "stray"))

	// Remove keeps a tree with files in it.
	writeT(t, filepath.Join(dir, "files", "cb", "left"), "x")
	if err := s.RemoveCodebase("cb"); err != nil {
		t.Fatal(err)
	}
	readT(t, filepath.Join(dir, "files", "cb", "left"))
	gone(t, filepath.Join(dir, "private", "cb"))

	// A file where a directory is expected.
	s2, dir2 := newStorage(t)
	os.Remove(filepath.Join(dir2, "private"))
	writeT(t, filepath.Join(dir2, "private"), "")
	if err := s2.EnsureCodebase("cb"); err == nil {
		t.Error("want error")
	}
}

func TestSite(t *testing.T) {
	s, dir := newStorage(t)
	if err := s.EnsureSite("cb", "shop"); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"files", "private", "tmp"} {
		wantDir(t, filepath.Join(dir, k, "cb", "shop"))
	}
	writeT(t, filepath.Join(dir, "files", "cb", "shop", "a", "b.txt"), "x")
	b, err := fs.ReadFile(s.Tree(kernel.TreeFiles, "cb", "shop"), "a/b.txt")
	if err != nil || string(b) != "x" {
		t.Errorf("tree read %q %v", b, err)
	}
	if _, err := fs.Stat(s.Tree(kernel.TreeFiles, "cb", "none"), "."); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing tree: %v", err)
	}
	if err := s.RemoveSite("cb", "shop"); err != nil {
		t.Fatal(err)
	}
	gone(t, filepath.Join(dir, "files", "cb", "shop"))
	gone(t, filepath.Join(dir, "private", "cb", "shop"))
	gone(t, filepath.Join(dir, "tmp", "cb", "shop"))

	writeT(t, filepath.Join(dir, "files", "cb", "x"), "") // cb/x/... cannot be made
	if err := s.EnsureSite("x", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureSite("cb", "x"); err == nil {
		t.Error("ensure under a file: want error")
	}
}

func TestRemoveSiteFails(t *testing.T) {
	nonRoot(t)
	s, dir := newStorage(t)
	writeT(t, filepath.Join(dir, "files", "cb", "shop", "f"), "x")
	locked := filepath.Join(dir, "files", "cb", "shop")
	os.Chmod(locked, 0o500)
	defer os.Chmod(locked, 0o755)
	if err := s.RemoveSite("cb", "shop"); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("err = %v", err)
	}
}

func TestScratch(t *testing.T) {
	s, dir := newStorage(t)
	sc, err := s.Scratch()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sc.ID(), ".tmp-") {
		t.Errorf("id %q", sc.ID())
	}
	p := filepath.Join(dir, "backups", sc.ID())
	if mode(t, p).Perm()&0o007 != 0 { // 0770 less the umask: never readable by others
		t.Errorf("mode %v", mode(t, p))
	}
	w, err := sc.Create("db.sql")
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(w, "-- dump")
	w.Close()
	if mode(t, filepath.Join(p, "db.sql")).Perm() != 0o664 {
		t.Error("file mode")
	}
	if b, _ := fs.ReadFile(sc, "db.sql"); string(b) != "-- dump" {
		t.Errorf("read back %q", b)
	}
	for _, bad := range []string{"../x", "/abs", ""} {
		if _, err := sc.Create(bad); err == nil {
			t.Errorf("Create(%q): want error", bad)
		}
	}
	if err := sc.Remove(); err != nil {
		t.Fatal(err)
	}
	gone(t, p)

	os.RemoveAll(filepath.Join(dir, "backups"))
	if _, err := s.Scratch(); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no backups dir: %v", err)
	}
}

func TestCreateFileFails(t *testing.T) {
	dir := t.TempDir()
	if _, err := createFile(filepath.Join(dir, "no", "f"), 0, 0o600); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("open: %v", err)
	}
	seam(t, &chmodFile, func(*os.File, os.FileMode) error { return errBoom })
	if _, err := createFile(filepath.Join(dir, "f"), 0, 0o600); !errors.Is(err, errBoom) {
		t.Errorf("chmod: %v", err)
	}
}

func TestTree(t *testing.T) {
	s, dir := newStorage(t)
	writeT(t, filepath.Join(dir, "files", "cb", "shop", "old.txt"), "old")
	tr, err := s.NewTree(kernel.TreeFiles)
	if err != nil {
		t.Fatal(err)
	}
	staged := tr.(*tree).dir
	if !strings.HasPrefix(filepath.Base(staged), ".restore-") || filepath.Dir(staged) != filepath.Join(dir, "files") {
		t.Errorf("staged in %s", staged)
	}
	wantDir(t, staged)
	if err := tr.Mkdir("a/b"); err != nil {
		t.Fatal(err)
	}
	wantDir(t, filepath.Join(staged, "a"))
	wantDir(t, filepath.Join(staged, "a", "b"))
	for _, rel := range []string{"top.txt", "c/d/e.txt"} {
		w, err := tr.Create(rel)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(w, rel)
		w.Close()
	}
	wantDir(t, filepath.Join(staged, "c", "d"))
	if mode(t, filepath.Join(staged, "top.txt")).Perm() != 0o664 {
		t.Error("file mode")
	}
	for _, bad := range []string{"../x", "/abs", ".", ""} {
		if err := tr.Mkdir(bad); err == nil {
			t.Errorf("Mkdir(%q): want error", bad)
		}
		if _, err := tr.Create(bad); err == nil {
			t.Errorf("Create(%q): want error", bad)
		}
	}
	if err := tr.Replace("cb", "shop"); err != nil {
		t.Fatal(err)
	}
	if readT(t, filepath.Join(dir, "files", "cb", "shop", "c", "d", "e.txt")) != "c/d/e.txt" {
		t.Error("not swapped in")
	}
	gone(t, filepath.Join(dir, "files", "cb", "shop", "old.txt"))
	gone(t, staged)
	// Done: only Discard, a no-op.
	if err := tr.Replace("cb", "shop"); err == nil {
		t.Error("second Replace: want error")
	}
	if err := tr.Mkdir("x"); err == nil {
		t.Error("Mkdir after Replace: want error")
	}
	if err := tr.Discard(); err != nil {
		t.Error(err)
	}

	tr2, _ := s.NewTree(kernel.TreePrivate)
	staged2 := tr2.(*tree).dir
	if err := tr2.Discard(); err != nil {
		t.Fatal(err)
	}
	gone(t, staged2)
	if err := tr2.Discard(); err != nil {
		t.Error(err)
	}
}

func TestTreeErrors(t *testing.T) {
	s, dir := newStorage(t)
	if _, err := s.NewTree("other"); err == nil {
		t.Error("unknown kind: want error")
	}
	os.RemoveAll(filepath.Join(dir, "private"))
	if _, err := s.NewTree(kernel.TreePrivate); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no private dir: %v", err)
	}
	seam(t, &chmodDir, func(string, os.FileMode) error { return errBoom })
	if _, err := s.NewTree(kernel.TreeFiles); !errors.Is(err, errBoom) {
		t.Errorf("chmod: %v", err)
	}
	if ents, _ := os.ReadDir(filepath.Join(dir, "files")); len(ents) != 0 {
		t.Errorf("left behind: %v", ents)
	}
	chmodDir = os.Chmod

	tr, _ := s.NewTree(kernel.TreeFiles)
	staged := tr.(*tree).dir
	writeT(t, filepath.Join(staged, "f"), "")
	if err := tr.Mkdir("f/sub"); err == nil {
		t.Error("mkdir under a file: want error")
	}
	if _, err := tr.Create("f/sub/x"); err == nil {
		t.Error("create under a file: want error")
	}
	if err := os.Mkdir(filepath.Join(staged, "d"), 0o775); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Create("d"); err == nil {
		t.Error("create onto a directory: want error")
	}
	// The site's codebase directory is missing: the rename fails.
	if err := tr.Replace("nocb", "shop"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("rename: %v", err)
	}
	tr.Discard()
}

func TestTreeReplaceRemoveFails(t *testing.T) {
	nonRoot(t)
	s, dir := newStorage(t)
	dst := filepath.Join(dir, "files", "cb", "shop")
	writeT(t, filepath.Join(dst, "f"), "x")
	os.Chmod(dst, 0o500)
	defer os.Chmod(dst, 0o755)
	tr, _ := s.NewTree(kernel.TreeFiles)
	defer tr.Discard()
	if err := tr.Replace("cb", "shop"); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("err = %v", err)
	}
}

func TestArchive(t *testing.T) {
	s, dir := newStorage(t)
	var refs []string
	for range 3 {
		a, err := s.NewArchive("shop", "20260102T030405Z", ".age")
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(a, "archive")
		ref, err := a.Commit()
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, filepath.Base(ref))
		if readT(t, ref) != "archive" || mode(t, ref).Perm() != 0o600 {
			t.Errorf("%s: content or mode", ref)
		}
		rc, err := s.OpenArchive(ref)
		if err != nil {
			t.Fatal(err)
		}
		rc.Close()
		if err := a.Discard(); err != nil { // a no-op once committed
			t.Error(err)
		}
		if _, err := a.Commit(); err == nil {
			t.Error("second Commit: want error")
		}
	}
	if strings.Join(refs, ",") != "20260102T030405Z.tar.gz.age,20260102T030405Z-1.tar.gz.age,20260102T030405Z-2.tar.gz.age" {
		t.Errorf("refs %v", refs)
	}
	if mode(t, filepath.Join(dir, "backups", "shop")).Perm() != 0o700 {
		t.Error("backup dir mode")
	}
	ents, _ := os.ReadDir(filepath.Join(dir, "backups", "shop"))
	if len(ents) != 3 {
		t.Errorf("entries %v (part files left?)", ents)
	}

	a, _ := s.NewArchive("shop", "x", "")
	if err := a.Discard(); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(filepath.Join(dir, "backups", "shop")); len(ents) != 3 {
		t.Errorf("discarded part left: %v", ents)
	}
	if _, err := s.OpenArchive(filepath.Join(dir, "none")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("open missing: %v", err)
	}
}

func TestArchiveErrors(t *testing.T) {
	s, dir := newStorage(t)
	writeT(t, filepath.Join(dir, "backups", "file"), "")
	if _, err := s.NewArchive("file", "x", ""); err == nil {
		t.Error("backup dir is a file: want error")
	}

	// Close fails (already closed): nothing is published.
	a, _ := s.NewArchive("shop", "closed", "")
	a.(*archive).Close()
	if _, err := a.Commit(); !errors.Is(err, os.ErrClosed) {
		t.Errorf("close: %v", err)
	}

	seam(t, &link, func(string, string) error { return syscall.EXDEV })
	a, _ = s.NewArchive("shop", "link", "")
	if _, err := a.Commit(); !errors.Is(err, syscall.EXDEV) {
		t.Errorf("link: %v", err)
	}
	if ents, _ := os.ReadDir(filepath.Join(dir, "backups", "shop")); len(ents) != 0 {
		t.Errorf("left behind: %v", ents)
	}

	seam(t, &chmodFile, func(*os.File, os.FileMode) error { return errBoom })
	if _, err := s.NewArchive("shop", "chmod", ""); !errors.Is(err, errBoom) {
		t.Errorf("chmod: %v", err)
	}
}
