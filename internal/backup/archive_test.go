package backup

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"math/rand/v2"
	"reflect"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/bilaldmr/colony/internal/kernel"
)

func TestEntryPath(t *testing.T) {
	trees := map[string]kernel.TreeWriter{"files": nil, "private": nil}
	good := map[string][2]string{
		"site.json":       {"", "site.json"},
		"db.sql":          {"", "db.sql"},
		"files":           {"files", ""},
		"files/":          {"files", ""},
		"files/a/b.txt":   {"files", "a/b.txt"},
		"private/x/":      {"private", "x"},
		"private/.hidden": {"private", ".hidden"},
	}
	for name, want := range good {
		kind, rel, err := entryPath(name, trees)
		if err != nil || kind != want[0] || rel != want[1] {
			t.Errorf("entryPath(%q) = %q, %q, %v; want %v", name, kind, rel, err, want)
		}
	}
	bad := map[string]string{
		"":                 "unsafe",
		"/":                "unsafe",
		"/etc/passwd":      "unsafe",
		"/files/a":         "unsafe",
		"../x":             "unsafe",
		"files/../../x":    "unsafe",
		"files/..":         "unsafe",
		"./site.json":      "unsafe",
		"files/./a":        "unsafe",
		"files//a":         "unsafe",
		"other/x":          "unexpected",
		"evil.sh":          "unexpected",
		"db.sql/x":         "unexpected",
		"site.json.bak":    "unexpected",
		"files2/a":         "unexpected",
		"private-x/secret": "unexpected",
	}
	for name, sub := range bad {
		if kind, rel, err := entryPath(name, trees); !hasErr(err, sub) || kind != "" || rel != "" {
			t.Errorf("entryPath(%q) = %q, %q, %v; want error containing %q", name, kind, rel, err, sub)
		}
	}
}

// extractEnv is a scratch area and two staged trees in memory.
func extractEnv(t *testing.T) (*memStorage, kernel.Scratch, map[string]kernel.TreeWriter) {
	t.Helper()
	m := newMemStorage()
	sc, _ := m.Scratch()
	trees := map[string]kernel.TreeWriter{}
	for _, k := range kinds {
		trees[k], _ = m.NewTree(k)
	}
	return m, sc, trees
}

func TestExtract(t *testing.T) {
	m, sc, trees := extractEnv(t)
	c := &fakeCrypt{sealLimit: -1}
	if err := extract(bytes.NewReader(goodArchive(t, "shop", "cb", "mariadb")), "id.txt", c, sc, trees); err != nil {
		t.Fatal(err)
	}
	if c.identity != "id.txt" {
		t.Errorf("identity = %q", c.identity)
	}
	if b, _ := fs.ReadFile(sc, "db.sql"); string(b) != "-- restored\n" {
		t.Errorf("db.sql = %q", b)
	}
	if err := trees["files"].Replace("cb", "shop"); err != nil {
		t.Fatal(err)
	}
	if err := trees["private"].Replace("cb", "shop"); err != nil {
		t.Fatal(err)
	}
	if b, _ := m.get("files/cb/shop/a.txt"); b != "from archive" {
		t.Errorf("files/a.txt = %q", b)
	}
	if b, _ := m.get("private/cb/shop/k/s.txt"); b != "secret" {
		t.Errorf("private/k/s.txt = %q", b)
	}
}

func TestExtractDirs(t *testing.T) {
	m, sc, trees := extractEnv(t)
	data := buildArchive(t, []entry{{name: "files/", typ: tar.TypeDir}, {name: "files/empty/", typ: tar.TypeDir}})
	if err := extract(bytes.NewReader(data), "", &fakeCrypt{sealLimit: -1}, sc, trees); err != nil {
		t.Fatal(err)
	}
	if err := trees["files"].Replace("cb", "shop"); err != nil {
		t.Fatal(err)
	}
	if fi, err := fs.Stat(m.fs, "files/cb/shop/empty"); err != nil || !fi.IsDir() {
		t.Errorf("empty dir: %v %v", fi, err)
	}
}

func TestExtractRejects(t *testing.T) {
	tests := []struct {
		name string
		e    []entry
		sub  string
	}{
		{"absolute", []entry{{name: "/etc/cron.d/x", body: "x"}}, "unsafe entry"},
		{"dotdot", []entry{{name: "files/../../escape", body: "x"}}, "unsafe entry"},
		{"unknown top", []entry{{name: "evil/x", body: "x"}}, "unexpected entry"},
		{"symlink", []entry{{name: "files/l", typ: tar.TypeSymlink}}, "only regular files and directories"},
		{"hardlink", []entry{{name: "files/l", typ: tar.TypeLink}}, "only regular files and directories"},
		{"fifo", []entry{{name: "private/p", typ: tar.TypeFifo}}, "only regular files and directories"},
		{"tree root as a file", []entry{{name: "files", body: "x"}}, "only regular files and directories"},
		{"site.json as a dir", []entry{{name: "site.json/", typ: tar.TypeDir}}, "only regular files and directories"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, sc, trees := extractEnv(t)
			err := extract(bytes.NewReader(buildArchive(t, tt.e)), "", &fakeCrypt{sealLimit: -1}, sc, trees)
			if !hasErr(err, tt.sub) {
				t.Errorf("err = %v, want containing %q", err, tt.sub)
			}
			if len(m.fs) != 0 {
				t.Errorf("written: %v", m.list("."))
			}
		})
	}
}

func TestExtractBadInput(t *testing.T) {
	raw := goodArchive(t, "shop", "cb", "")
	var garbage bytes.Buffer
	buildRaw(t, &garbage, bytes.Repeat([]byte{0x7f}, 1024)) // gzip holding garbage instead of a tar header
	tests := []struct {
		name  string
		data  []byte
		crypt *fakeCrypt
		is    error
	}{
		{"open refused", raw, &fakeCrypt{sealLimit: -1, openErr: errBoom}, errBoom},
		{"not gzip", []byte("hello, not gzip at all"), &fakeCrypt{sealLimit: -1}, nil},
		{"garbage tar", garbage.Bytes(), &fakeCrypt{sealLimit: -1}, nil},
		{"truncated", raw[:len(raw)/2], &fakeCrypt{sealLimit: -1}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, sc, trees := extractEnv(t)
			err := extract(bytes.NewReader(tt.data), "", tt.crypt, sc, trees)
			if err == nil {
				t.Fatal("want error")
			}
			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Errorf("err = %v, want %v", err, tt.is)
			}
		})
	}
}

func buildRaw(t *testing.T, buf *bytes.Buffer, data []byte) {
	t.Helper()
	gzw := newGzip(buf)
	if _, err := gzw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := gzw.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestExtractWriteFailures(t *testing.T) {
	for _, tt := range []struct {
		name, fail string
		e          []entry
	}{
		{"mkdir", "Mkdir", []entry{{name: "files/sub/", typ: tar.TypeDir}}},
		{"tree file", "Create", []entry{{name: "files/f", body: "x"}}},
		{"scratch file", "Create", []entry{{name: "db.sql", body: "x"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, sc, trees := extractEnv(t)
			m.fail[tt.fail] = errBoom
			if err := extract(bytes.NewReader(buildArchive(t, tt.e)), "", &fakeCrypt{sealLimit: -1}, sc, trees); !errors.Is(err, errBoom) {
				t.Errorf("err = %v", err)
			}
		})
	}
	t.Run("body cut short", func(t *testing.T) {
		_, sc, trees := extractEnv(t)
		var buf, tb bytes.Buffer
		// A header promising 1000 bytes, followed by 10.
		tw := tar.NewWriter(&tb)
		tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "files/f", Mode: 0o644, Size: 1000})
		tw.Write(make([]byte, 10))
		buildRaw(t, &buf, tb.Bytes())
		if err := extract(&buf, "", &fakeCrypt{sealLimit: -1}, sc, trees); err == nil {
			t.Error("want error")
		}
	})
}

// failFS fails Open of the names in fail, and Stat of the files in noStat.
type failFS struct {
	fs.FS
	fail, noStat map[string]bool
}

func (f failFS) Open(name string) (fs.File, error) {
	if f.fail[name] {
		return nil, errBoom
	}
	file, err := f.FS.Open(name)
	if err == nil && f.noStat[name] {
		return statFails{file}, nil
	}
	return file, err
}

type statFails struct{ fs.File }

func (statFails) Stat() (fs.FileInfo, error) { return nil, errBoom }

// ReadDir keeps fs.WalkDir walking into directories wrapped by statFails.
func (s statFails) ReadDir(n int) ([]fs.DirEntry, error) { return s.File.(fs.ReadDirFile).ReadDir(n) }

func TestAddFile(t *testing.T) {
	fsys := fstest.MapFS{"f": {Data: []byte("0123456789")}}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := addFile(tw, "db.sql", fsys, "f"); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	h, err := tar.NewReader(&buf).Next()
	if err != nil || h.Name != "db.sql" || h.Size != 10 || h.Mode != 0o664 {
		t.Errorf("header %+v err %v", h, err)
	}

	if err := addFile(tar.NewWriter(&buf), "x", fsys, "missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing: %v", err)
	}
	if err := addFile(tar.NewWriter(&buf), "x", failFS{FS: fsys, noStat: map[string]bool{"f": true}}, "f"); !errors.Is(err, errBoom) {
		t.Errorf("stat: %v", err)
	}
	if err := addFile(tar.NewWriter(&limitWriter{left: 0}), "x", fsys, "f"); !errors.Is(err, errBoom) {
		t.Errorf("header write: %v", err)
	}
	if err := addFile(tar.NewWriter(&limitWriter{left: 512}), "x", fsys, "f"); !errors.Is(err, errBoom) {
		t.Errorf("body write: %v", err)
	}
}

func names(t *testing.T, b []byte) []string {
	t.Helper()
	tr := tar.NewReader(bytes.NewReader(b))
	var out []string
	for {
		h, err := tr.Next()
		if err != nil {
			return out
		}
		out = append(out, h.Name)
	}
}

func TestAddTree(t *testing.T) {
	root := fstest.MapFS{
		"a.txt":               {Data: []byte("a")},
		"sub/b.txt":           {Data: []byte("b")},
		"styles/x.css":        {Data: []byte("skip me")},
		"sub/styles/keep.txt": {Data: []byte("only top-level is skipped")},
		"link":                {Mode: fs.ModeSymlink, Data: []byte("/etc/passwd")},
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := addTree(tw, "files", root, derived); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	got := names(t, buf.Bytes())
	sort.Strings(got)
	want := []string{"files/", "files/a.txt", "files/sub/", "files/sub/b.txt", "files/sub/styles/", "files/sub/styles/keep.txt"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("names = %v, want %v", got, want)
	}

	// Without skip, the derived directory is archived.
	buf.Reset()
	tw = tar.NewWriter(&buf)
	addTree(tw, "private", root, nil)
	tw.Close()
	if !strings.Contains(strings.Join(names(t, buf.Bytes()), " "), "private/styles/x.css") {
		t.Error("nil skip must archive everything")
	}
}

func TestAddTreeErrors(t *testing.T) {
	root := fstest.MapFS{"a.txt": {Data: []byte("a")}, "d/b": {Data: []byte("b")}}

	// A missing tree is archived as nothing.
	var buf bytes.Buffer
	missing, _ := fs.Sub(fstest.MapFS{}, "none")
	if err := addTree(tar.NewWriter(&buf), "files", missing, nil); err != nil || buf.Len() != 0 {
		t.Errorf("missing root: %v, %d bytes", err, buf.Len())
	}
	// Any other error opening the root is an error, not "missing".
	if err := addTree(tar.NewWriter(&buf), "files", failFS{FS: root, fail: map[string]bool{".": true}}, nil); !errors.Is(err, errBoom) {
		t.Errorf("root: %v", err)
	}
	// So is an unreadable directory below it.
	if err := addTree(tar.NewWriter(&buf), "files", failFS{FS: root, fail: map[string]bool{"d": true}}, nil); !errors.Is(err, errBoom) {
		t.Errorf("subdirectory: %v", err)
	}
	if err := addTree(tar.NewWriter(&limitWriter{left: 0}), "files", root, nil); !errors.Is(err, errBoom) {
		t.Errorf("dir header: %v", err)
	}
	if err := addTree(tar.NewWriter(&limitWriter{left: 512}), "files", root, nil); !errors.Is(err, errBoom) {
		t.Errorf("file header: %v", err)
	}
}

func treesOf() (dump, files, private fstest.MapFS) {
	return fstest.MapFS{"db.sql": {Data: []byte("-- dump")}},
		fstest.MapFS{"a": {Data: []byte("A")}, "css/x": {Data: []byte("derived")}},
		fstest.MapFS{"p": {Data: []byte("P")}}
}

func TestWriteArchive(t *testing.T) {
	dump, files, private := treesOf()
	m := kernel.SiteManifest{Name: "shop", Codebase: "cb", DB: "mariadb", Status: "active"}
	var out bytes.Buffer
	if err := writeArchive(&out, &fakeCrypt{sealLimit: -1}, m, dump, files, private); err != nil {
		t.Fatal(err)
	}
	got := readPlain(t, out.Bytes())
	var names []string
	for n := range got {
		names = append(names, n)
	}
	sort.Strings(names)
	if want := []string{"db.sql", "files/", "files/a", "private/", "private/p", "site.json"}; !reflect.DeepEqual(names, want) {
		t.Errorf("entries = %v, want %v", names, want)
	}
	if !strings.Contains(got["site.json"].body, `"codebase": "cb"`) || strings.Contains(got["site.json"].body, "status") {
		t.Errorf("site.json = %s", got["site.json"].body)
	}
	if got["db.sql"].body != "-- dump" || got["files/a"].body != "A" || got["private/p"].body != "P" {
		t.Error("content mismatch")
	}
}

func TestWriteArchiveErrors(t *testing.T) {
	dump, files, private := treesOf()
	m := kernel.SiteManifest{Name: "shop"}
	rnd := rand.New(rand.NewPCG(1, 2))
	big := make([]byte, 200000)
	for i := range big {
		big[i] = "0123456789abcdef"[rnd.IntN(16)]
	}
	bigM := kernel.SiteManifest{Name: "shop", Codebase: string(big)}
	broken := failFS{FS: fstest.MapFS{}, fail: map[string]bool{".": true}}

	tests := []struct {
		name                 string
		crypt                *fakeCrypt
		m                    kernel.SiteManifest
		dump, files, private fs.FS
		is                   error
	}{
		{"seal", &fakeCrypt{sealLimit: -1, sealErr: errBoom}, m, dump, files, private, errBoom},
		{"manifest json", &fakeCrypt{sealLimit: -1}, kernel.SiteManifest{CreatedAt: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}, dump, files, private, nil},
		{"first write", &fakeCrypt{sealLimit: 0}, m, dump, files, private, errBoom},
		{"manifest body", &fakeCrypt{sealLimit: 10}, bigM, dump, files, private, errBoom},
		{"final flush", &fakeCrypt{sealLimit: 10}, m, dump, files, private, errBoom},
		{"seal close", &fakeCrypt{sealLimit: -1, closeErr: errBoom}, m, dump, files, private, errBoom},
		{"missing dump", &fakeCrypt{sealLimit: -1}, m, fstest.MapFS{}, files, private, fs.ErrNotExist},
		{"files tree", &fakeCrypt{sealLimit: -1}, m, dump, broken, private, errBoom},
		{"private tree", &fakeCrypt{sealLimit: -1}, m, dump, files, broken, errBoom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := writeArchive(io.Discard, tt.crypt, tt.m, tt.dump, tt.files, tt.private)
			if err == nil {
				t.Fatal("want error")
			}
			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Errorf("err = %v, want %v", err, tt.is)
			}
		})
	}
}
