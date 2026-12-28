package backup

import (
	"bytes"
	"io"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing/fstest"

	"github.com/bilaldmr/colony/internal/kernel"
)

// memStorage is Storage in memory, laid out like adapters/localfs:
// files/<cb>/<site>/..., private/..., backups/<site>/<archive>, and
// backups/<scratch id>/... . Staged trees live under staged/<id>/.
// fail makes an operation fail: "Scratch", "NewTree:<kind>", "NewArchive",
// "OpenArchive", "Mkdir", "Create", "Replace:<kind>", "Commit", "Write".
type memStorage struct {
	fs   fstest.MapFS
	fail map[string]error
	open map[string]bool // work areas not yet removed, discarded, replaced or committed
	n    int
}

func newMemStorage() *memStorage {
	return &memStorage{fs: fstest.MapFS{}, fail: map[string]error{}, open: map[string]bool{}}
}

func (m *memStorage) put(name, body string) { m.fs[name] = &fstest.MapFile{Data: []byte(body)} }

func (m *memStorage) get(name string) (string, bool) {
	f, ok := m.fs[name]
	if !ok || f.Mode.IsDir() {
		return "", false
	}
	return string(f.Data), true
}

// list returns the names under prefix/, sorted.
func (m *memStorage) list(prefix string) []string {
	var out []string
	for n := range m.fs {
		if strings.HasPrefix(n, prefix+"/") {
			out = append(out, strings.TrimPrefix(n, prefix+"/"))
		}
	}
	slices.Sort(out)
	return out
}

func (m *memStorage) removeAll(prefix string) {
	for n := range m.fs {
		if strings.HasPrefix(n, prefix+"/") || n == prefix {
			delete(m.fs, n)
		}
	}
}

func (m *memStorage) id(prefix string) string {
	m.n++
	return prefix + strconv.Itoa(m.n)
}

func (m *memStorage) Scratch() (kernel.Scratch, error) {
	if err := m.fail["Scratch"]; err != nil {
		return nil, err
	}
	id := m.id(".tmp-")
	m.open[id] = true
	return &memScratch{m: m, id: id}, nil
}

func (m *memStorage) Tree(kind, codebase, site string) fs.FS {
	sub, _ := fs.Sub(m.fs, path.Join(kind, codebase, site)) // valid paths: never fails
	return sub
}

func (m *memStorage) NewTree(kind string) (kernel.TreeWriter, error) {
	if err := m.fail["NewTree:"+kind]; err != nil {
		return nil, err
	}
	id := m.id(".restore-")
	m.open[id] = true
	return &memTree{m: m, kind: kind, id: id}, nil
}

func (m *memStorage) NewArchive(site, stamp, ext string) (kernel.ArchiveWriter, error) {
	if err := m.fail["NewArchive"]; err != nil {
		return nil, err
	}
	id := m.id(".part-")
	m.open[id] = true
	return &memArchive{m: m, id: id, base: "backups/" + site + "/" + stamp, ext: ".tar.gz" + ext}, nil
}

func (m *memStorage) OpenArchive(ref string) (io.ReadCloser, error) {
	if err := m.fail["OpenArchive"]; err != nil {
		return nil, err
	}
	b, ok := m.get(ref)
	if !ok {
		return nil, fs.ErrNotExist
	}
	return io.NopCloser(strings.NewReader(b)), nil
}

// memFile is stored on Close.
type memFile struct {
	m    *memStorage
	name string
	bytes.Buffer
}

func (f *memFile) Close() error { f.m.put(f.name, f.String()); return nil }

type memScratch struct {
	m  *memStorage
	id string
}

func (c *memScratch) Open(name string) (fs.File, error) {
	sub, _ := fs.Sub(c.m.fs, "backups/"+c.id)
	return sub.Open(name)
}

func (c *memScratch) ID() string { return c.id }

func (c *memScratch) Create(name string) (io.WriteCloser, error) {
	if err := c.m.fail["Create"]; err != nil {
		return nil, err
	}
	return &memFile{m: c.m, name: "backups/" + c.id + "/" + name}, nil
}

func (c *memScratch) Remove() error {
	c.m.removeAll("backups/" + c.id)
	delete(c.m.open, c.id)
	return nil
}

type memTree struct {
	m        *memStorage
	kind, id string
}

func (t *memTree) dir() string { return "staged/" + t.id }

func (t *memTree) Mkdir(rel string) error {
	if err := t.m.fail["Mkdir"]; err != nil {
		return err
	}
	t.m.fs[t.dir()+"/"+rel] = &fstest.MapFile{Mode: fs.ModeDir | 0o775}
	return nil
}

func (t *memTree) Create(rel string) (io.WriteCloser, error) {
	if err := t.m.fail["Create"]; err != nil {
		return nil, err
	}
	return &memFile{m: t.m, name: t.dir() + "/" + rel}, nil
}

func (t *memTree) Replace(codebase, site string) error {
	if err := t.m.fail["Replace:"+t.kind]; err != nil {
		return err
	}
	dst := path.Join(t.kind, codebase, site)
	t.m.removeAll(dst)
	for _, rel := range t.m.list(t.dir()) {
		t.m.fs[dst+"/"+rel] = t.m.fs[t.dir()+"/"+rel]
	}
	t.m.fs[dst] = &fstest.MapFile{Mode: fs.ModeDir | 0o775}
	return t.Discard()
}

func (t *memTree) Discard() error {
	t.m.removeAll(t.dir())
	delete(t.m.open, t.id)
	return nil
}

type memArchive struct {
	m             *memStorage
	id, base, ext string
	buf           bytes.Buffer
}

func (a *memArchive) Write(p []byte) (int, error) {
	if err := a.m.fail["Write"]; err != nil {
		return 0, err
	}
	return a.buf.Write(p)
}

func (a *memArchive) Commit() (string, error) {
	if err := a.m.fail["Commit"]; err != nil {
		return "", err
	}
	for i := 0; ; i++ {
		final := a.base + a.ext
		if i > 0 {
			final = a.base + "-" + strconv.Itoa(i) + a.ext
		}
		if _, taken := a.m.fs[final]; !taken {
			a.m.put(final, a.buf.String())
			return final, a.Discard()
		}
	}
}

func (a *memArchive) Discard() error {
	delete(a.m.open, a.id)
	return nil
}
