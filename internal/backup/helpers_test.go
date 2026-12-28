package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"strings"
	"testing"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

var errBoom = errors.New("boom")

// fakeCrypt passes archives through. sealLimit >= 0 makes the sealed writer
// fail once more than that many bytes were written.
type fakeCrypt struct {
	ext       string
	sealErr   error
	openErr   error
	closeErr  error
	sealLimit int
	identity  string
}

func (c *fakeCrypt) Ext() string { return c.ext }

func (c *fakeCrypt) Seal(w io.Writer) (io.WriteCloser, error) {
	if c.sealErr != nil {
		return nil, c.sealErr
	}
	return &sealed{w: w, left: c.sealLimit, closeErr: c.closeErr}, nil
}

func (c *fakeCrypt) Open(r io.Reader, identity string) (io.Reader, error) {
	c.identity = identity
	if c.openErr != nil {
		return nil, c.openErr
	}
	return r, nil
}

type sealed struct {
	w        io.Writer
	left     int // < 0: unlimited
	closeErr error
}

func (s *sealed) Write(p []byte) (int, error) {
	if s.left >= 0 {
		if len(p) > s.left {
			return 0, errBoom
		}
		s.left -= len(p)
	}
	return s.w.Write(p)
}

func (s *sealed) Close() error { return s.closeErr }

// limitWriter fails once more than left bytes were written.
type limitWriter struct{ left int }

func (l *limitWriter) Write(p []byte) (int, error) {
	if len(p) > l.left {
		return 0, errBoom
	}
	l.left -= len(p)
	return len(p), nil
}

type fakeDumper struct {
	store       *memStorage
	content     string
	dumpErr     error
	loadErr     error
	validateErr error
	noFile      bool // Dump writes nothing
	calls       []string
	loaded      string // content of db.sql seen by Load
}

func (d *fakeDumper) Dump(_ context.Context, db, dir string) error {
	d.calls = append(d.calls, "Dump:"+db)
	if d.dumpErr != nil {
		return d.dumpErr
	}
	if d.noFile {
		return nil
	}
	d.store.put("backups/"+dir+"/db.sql", d.content)
	return nil
}

func (d *fakeDumper) Load(_ context.Context, db, user, dir string) error {
	d.calls = append(d.calls, "Load:"+db+":"+user)
	b, ok := d.store.get("backups/" + dir + "/db.sql")
	if !ok {
		return fs.ErrNotExist
	}
	d.loaded = b
	return d.loadErr
}

func (d *fakeDumper) Validate(fsys fs.FS, name string) error {
	d.calls = append(d.calls, "Validate:"+name)
	if _, err := fs.Stat(fsys, name); err != nil {
		return err
	}
	return d.validateErr
}

type fakeSites struct {
	m     map[string]kernel.SiteManifest
	rt    map[string]string // codebase -> runtime name; missing: errs.ErrNotFound
	err   map[string]error  // by method, or "SetStatus:<status>", "Manifest:<name>", "Runtime:<codebase>"
	calls []string
}

func (s *fakeSites) Runtime(_ context.Context, codebase string) (kernel.Runtime, error) {
	if err := s.err["Runtime:"+codebase]; err != nil {
		return kernel.Runtime{}, err
	}
	name, ok := s.rt[codebase]
	if !ok {
		return kernel.Runtime{}, errs.ErrNotFound
	}
	return kernel.RuntimeNamed(name)
}

func (s *fakeSites) Manifest(_ context.Context, name string) (kernel.SiteManifest, error) {
	s.calls = append(s.calls, "Manifest:"+name)
	if err := cmpOr(s.err["Manifest:"+name], s.err["Manifest"]); err != nil {
		return kernel.SiteManifest{}, err
	}
	m, ok := s.m[name]
	if !ok {
		return kernel.SiteManifest{}, errs.ErrNotFound
	}
	return m, nil
}

func (s *fakeSites) Recreate(_ context.Context, m kernel.SiteManifest) error {
	s.calls = append(s.calls, "Recreate:"+m.Name)
	if err := s.err["Recreate"]; err != nil {
		return err
	}
	if cur, ok := s.m[m.Name]; ok {
		m.Status = cur.Status
	} else {
		m.Status = kernel.StatusInstalling
	}
	s.m[m.Name] = m
	return nil
}

func (s *fakeSites) SetStatus(_ context.Context, name, status string) error {
	s.calls = append(s.calls, "SetStatus:"+name+":"+status)
	if err := s.err["SetStatus:"+status]; err != nil {
		return err
	}
	m := s.m[name]
	m.Status = status
	s.m[name] = m
	return nil
}

func (s *fakeSites) ClearCache(_ context.Context, site string) error {
	s.calls = append(s.calls, "ClearCache:"+site)
	return s.err["ClearCache"]
}

type fakeRoutes struct {
	n   int
	err error
}

func (r *fakeRoutes) Sync(context.Context) error { r.n++; return r.err }

type fakeLock struct {
	err      error
	unlocked bool
}

func (l *fakeLock) Lock(context.Context) (func(), error) {
	if l.err != nil {
		return nil, l.err
	}
	return func() { l.unlocked = true }, nil
}

type env struct {
	*Service
	sites  *fakeSites
	routes *fakeRoutes
	dumps  *fakeDumper
	crypt  *fakeCrypt
	lock   *fakeLock
	store  *memStorage
}

func newEnv(t *testing.T) *env {
	t.Helper()
	store := newMemStorage()
	e := &env{
		sites:  &fakeSites{m: map[string]kernel.SiteManifest{}, rt: map[string]string{}, err: map[string]error{}},
		routes: &fakeRoutes{},
		dumps:  &fakeDumper{store: store, content: "-- dump\n"},
		crypt:  &fakeCrypt{ext: ".age", sealLimit: -1},
		lock:   &fakeLock{},
		store:  store,
	}
	e.Service = &Service{Sites: e.sites, Routes: e.routes, Dumps: e.dumps, Crypt: e.crypt, Lock: e.lock, Storage: store, DB: kernel.DBMariaDB}
	return e
}

// addSite registers an active site with a codebase and stores files
// (paths like files/<codebase>/<site>/a.txt).
func (e *env) addSite(_ *testing.T, name, cb string, files map[string]string) {
	e.sites.m[name] = kernel.SiteManifest{
		Name: name, Codebase: cb, Status: kernel.StatusActive,
		Domains: []kernel.ManifestDomain{{Host: name + ".example.com", Primary: true}, {Host: "alt-" + name + ".test"}},
	}
	for rel, body := range files {
		e.store.put(rel, body)
	}
}

type entry struct {
	name string
	typ  byte
	body string
}

// buildArchive returns a plain (pass-through) tar.gz of entries.
func buildArchive(t *testing.T, entries []entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Typeflag: typ, Name: e.name, Mode: 0o644}
		if typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if typ == tar.TypeSymlink {
			h.Linkname = "/etc/passwd"
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// goodArchive builds an archive of site name in cb, with db engine db.
func goodArchive(t *testing.T, name, cb, db string) []byte {
	t.Helper()
	m, _ := json.Marshal(kernel.SiteManifest{
		Name: name, Codebase: cb, DB: db,
		Domains: []kernel.ManifestDomain{{Host: name + ".old.test", Primary: true}, {Host: "extra.test"}},
	})
	return buildArchive(t, []entry{
		{name: "site.json", body: string(m)},
		{name: "db.sql", body: "-- restored\n"},
		{name: "files/", typ: tar.TypeDir},
		{name: "files/a.txt", body: "from archive"},
		{name: "private/", typ: tar.TypeDir},
		{name: "private/k/s.txt", body: "secret"},
	})
}

// readPlain reads an archive written by Backup with the pass-through Crypt.
func readPlain(t *testing.T, data []byte) map[string]entry {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	out := map[string]entry{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		out[h.Name] = entry{h.Name, h.Typeflag, string(b)}
	}
}

func hasErr(err error, sub string) bool { return err != nil && strings.Contains(err.Error(), sub) }

func newGzip(w io.Writer) *gzip.Writer { return gzip.NewWriter(w) }

func cmpOr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}
