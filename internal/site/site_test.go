package site

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

var errBoom = errors.New("boom")

// fakeRepo is an in-memory Repo. fail maps a method name (or
// "SetSiteStatus:<status>") to the error it returns.
type fakeRepo struct {
	sites   map[string]Site
	domains []Domain
	fail    map[string]error
	calls   *[]string
	listN   int // ListDomains calls so far, for "ListDomains#<n>" failures
}

func (r *fakeRepo) rec(name string) error {
	*r.calls = append(*r.calls, name)
	return r.fail[name]
}

func (r *fakeRepo) AddSite(_ context.Context, s Site) error {
	if err := r.rec("AddSite"); err != nil {
		return err
	}
	if _, ok := r.sites[s.Name]; ok {
		return errs.ErrExists
	}
	r.sites[s.Name] = s
	return nil
}

func (r *fakeRepo) GetSite(_ context.Context, name string) (Site, error) {
	if err := r.rec("GetSite"); err != nil {
		return Site{}, err
	}
	s, ok := r.sites[name]
	if !ok {
		return Site{}, errs.ErrNotFound
	}
	return s, nil
}

func (r *fakeRepo) ListSites(_ context.Context, cb string) ([]Site, error) {
	if err := r.rec("ListSites"); err != nil {
		return nil, err
	}
	var out []Site
	for _, s := range r.sites {
		if cb == "" || s.Codebase == cb {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (r *fakeRepo) SetSiteStatus(_ context.Context, name, status string) error {
	*r.calls = append(*r.calls, "SetSiteStatus:"+status)
	if err := r.fail["SetSiteStatus:"+status]; err != nil {
		return err
	}
	if err := r.fail["SetSiteStatus"]; err != nil {
		return err
	}
	s := r.sites[name]
	s.Status = status
	r.sites[name] = s
	return nil
}

func (r *fakeRepo) DeleteSite(_ context.Context, name string) error {
	if err := r.rec("DeleteSite"); err != nil {
		return err
	}
	delete(r.sites, name)
	return nil
}

func (r *fakeRepo) AddDomain(_ context.Context, d Domain) error {
	if err := r.rec("AddDomain"); err != nil {
		return err
	}
	for _, x := range r.domains {
		if x.Host == d.Host {
			return ErrDomainTaken{Host: x.Host, Site: x.Site}
		}
	}
	r.domains = append(r.domains, d)
	return nil
}

func (r *fakeRepo) RemoveDomain(_ context.Context, host string) error {
	if err := r.rec("RemoveDomain"); err != nil {
		return err
	}
	for i, x := range r.domains {
		if x.Host == host {
			r.domains = append(r.domains[:i], r.domains[i+1:]...)
			return nil
		}
	}
	return errs.ErrNotFound
}

func (r *fakeRepo) MoveDomain(_ context.Context, host, site string) error {
	if err := r.rec("MoveDomain"); err != nil {
		return err
	}
	for i, x := range r.domains {
		if x.Host == host {
			r.domains[i].Site = site
			return nil
		}
	}
	return errs.ErrNotFound
}

func (r *fakeRepo) ListDomains(_ context.Context, site string) ([]Domain, error) {
	if err := r.rec("ListDomains"); err != nil {
		return nil, err
	}
	r.listN++
	if err := r.fail["ListDomains#"+strconv.Itoa(r.listN)]; err != nil {
		return nil, err
	}
	var out []Domain
	for _, d := range r.domains {
		if site == "" || d.Site == site {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out, nil
}

type fakeDBs struct {
	calls *[]string
	fail  map[string]error
}

func (f fakeDBs) CreateSiteDatabase(_ context.Context, db, user string) error {
	*f.calls = append(*f.calls, "CreateDB:"+db+":"+user)
	return f.fail["CreateDB"]
}

func (f fakeDBs) DropSiteDatabase(_ context.Context, db, user string) error {
	*f.calls = append(*f.calls, "DropDB:"+db+":"+user)
	return f.fail["DropDB"]
}

type drushCall struct {
	codebase, uri string
	args          []string
}

// fakeDrush is the Runner; it records cmd as tool (Command's first word), URL and args.

type fakeDrush struct {
	calls []drushCall
	tools []string
	exit  int
	err   error
	out   string
}

func (f *fakeDrush) Run(_ context.Context, cb string, cmd []string, out io.Writer) (int, error) {
	_, uri, _ := strings.Cut(cmd[1], "=")
	f.tools = append(f.tools, cmd[0])
	f.calls = append(f.calls, drushCall{cb, uri, cmd[2:]})
	io.WriteString(out, f.out)
	return f.exit, f.err
}

type fakeCodebases struct {
	ok      bool
	err     error
	runtime string // "" is drupal
}

func (f fakeCodebases) Runtime(context.Context, string) (kernel.Runtime, error) {
	if !f.ok && f.err == nil {
		return kernel.Runtime{}, errs.Wrap("codebase x", errs.ErrNotFound)
	}
	rt, _ := kernel.RuntimeNamed(f.runtime)
	return rt, f.err
}

type fakeRoutes struct {
	calls *[]string
	err   error
}

func (f fakeRoutes) Sync(context.Context) error {
	*f.calls = append(*f.calls, "Sync")
	return f.err
}

type fakeBackups struct {
	calls *[]string
	path  string
	err   error
}

func (f fakeBackups) Backup(_ context.Context, site string) (string, error) {
	*f.calls = append(*f.calls, "Backup:"+site)
	return f.path, f.err
}

type fakeSecrets struct {
	calls *[]string
	err   error
}

func (f fakeSecrets) RemoveSite(_ context.Context, cb, site string) error {
	*f.calls = append(*f.calls, "RemoveSecrets:"+cb+":"+site)
	return f.err
}

type fakeLock struct {
	err      error
	unlocked bool
}

func (f *fakeLock) Lock(context.Context) (func(), error) {
	if f.err != nil {
		return nil, f.err
	}
	return func() { f.unlocked = true }, nil
}

type env struct {
	*Service
	repo    *fakeRepo
	drush   *fakeDrush
	lock    *fakeLock
	cbs     *fakeCodebases
	routes  *fakeRoutes
	backups *fakeBackups
	secrets *fakeSecrets
	dbs     *fakeDBs
	calls   *[]string
	store   *fakeStorage
}

func newEnv(t *testing.T) *env {
	t.Helper()
	calls := &[]string{}
	e := &env{
		repo:    &fakeRepo{sites: map[string]Site{}, fail: map[string]error{}, calls: calls},
		drush:   &fakeDrush{out: "installed\n"},
		lock:    &fakeLock{},
		cbs:     &fakeCodebases{ok: true},
		routes:  &fakeRoutes{calls: calls},
		backups: &fakeBackups{calls: calls, path: "/b/x.tar.gz"},
		secrets: &fakeSecrets{calls: calls},
		dbs:     &fakeDBs{calls: calls, fail: map[string]error{}},
		calls:   calls,
		store:   &fakeStorage{trees: map[string]bool{}},
	}
	e.Service = &Service{
		Repo: e.repo, DBs: e.dbs, Runner: e.drush, Codebases: e.cbs, Routes: e.routes,
		Backups: e.backups, Secrets: e.secrets, Lock: e.lock,
		BaseDomain: "example.com", Storage: e.store,
	}
	return e
}

// fakeStorage keeps the set of sites whose trees exist.
type fakeStorage struct {
	trees                map[string]bool // "<codebase>/<site>"
	ensureErr, removeErr error
}

func (f *fakeStorage) EnsureSite(codebase, site string) error {
	if f.ensureErr != nil {
		return f.ensureErr
	}
	f.trees[codebase+"/"+site] = true
	return nil
}

func (f *fakeStorage) RemoveSite(codebase, site string) error {
	if f.removeErr != nil {
		return f.removeErr
	}
	delete(f.trees, codebase+"/"+site)
	return nil
}

func (e *env) addSite(name, cb, status string, hosts ...string) {
	e.repo.sites[name] = Site{Name: name, Codebase: cb, Status: status}
	for i, h := range hosts {
		e.repo.domains = append(e.repo.domains, Domain{Host: h, Site: name, Primary: i == 0})
	}
}

func TestRandomPassword(t *testing.T) {
	re := regexp.MustCompile(`^[A-Za-z0-9]{20}$`)
	a, b := randomPassword(), randomPassword()
	if !re.MatchString(a) || !re.MatchString(b) || a == b {
		t.Errorf("passwords %q %q", a, b)
	}
}

func TestQueries(t *testing.T) {
	ctx := t.Context()
	e := newEnv(t)
	e.repo.sites["b"] = Site{Name: "b", Codebase: "one", Status: kernel.StatusActive}
	e.repo.sites["a"] = Site{Name: "a", Codebase: "one", Status: kernel.StatusFailed}
	e.repo.sites["c"] = Site{Name: "c", Codebase: "two", Status: kernel.StatusActive}
	e.repo.sites["d"] = Site{Name: "d", Codebase: "one", Status: kernel.StatusActive}

	l, err := e.List(ctx)
	if err != nil || len(l) != 4 || l[0].Name != "a" {
		t.Errorf("List = %v, %v", l, err)
	}
	if n, err := e.Count(ctx, "one"); n != 3 || err != nil {
		t.Errorf("Count = %d, %v", n, err)
	}
	act, err := e.Active(ctx, "one")
	if err != nil || !reflect.DeepEqual(act, []string{"b", "d"}) {
		t.Errorf("Active = %v, %v", act, err)
	}
	if cb, err := e.CodebaseOf(ctx, "c"); cb != "two" || err != nil {
		t.Errorf("CodebaseOf = %q, %v", cb, err)
	}
	if err := e.SetStatus(ctx, "a", kernel.StatusActive); err != nil || e.repo.sites["a"].Status != kernel.StatusActive {
		t.Errorf("SetStatus: %v", err)
	}

	// Errors.
	if _, err := e.CodebaseOf(ctx, "zz"); !errors.Is(err, errs.ErrNotFound) || !strings.Contains(err.Error(), "site zz") {
		t.Errorf("CodebaseOf missing = %v", err)
	}
	e.repo.fail["ListSites"] = errBoom
	if _, err := e.Active(ctx, "one"); !errors.Is(err, errBoom) {
		t.Errorf("Active err = %v", err)
	}
	if _, err := e.List(ctx); !errors.Is(err, errBoom) {
		t.Errorf("List err = %v", err)
	}
	if n, err := e.Count(ctx, "one"); n != 0 || !errors.Is(err, errBoom) {
		t.Errorf("Count err = %d %v", n, err)
	}
	e.repo.fail["SetSiteStatus"] = errBoom
	if err := e.SetStatus(ctx, "a", "x"); !errors.Is(err, errBoom) {
		t.Errorf("SetStatus err = %v", err)
	}
}

func TestInfo(t *testing.T) {
	ctx := t.Context()
	e := newEnv(t)
	e.addSite("shop", "cb", kernel.StatusActive, "shop.example.com", "www.shop.test")
	st, doms, err := e.Info(ctx, "shop")
	if err != nil || st.Codebase != "cb" || len(doms) != 2 {
		t.Fatalf("Info = %v %v %v", st, doms, err)
	}
	if _, _, err := e.Info(ctx, "none"); !errors.Is(err, errs.ErrNotFound) {
		t.Errorf("missing = %v", err)
	}
	e.repo.fail["ListDomains"] = errBoom
	if _, _, err := e.Info(ctx, "shop"); !errors.Is(err, errBoom) {
		t.Errorf("domains err = %v", err)
	}
}

func TestManifest(t *testing.T) {
	ctx := t.Context()
	e := newEnv(t)
	ts := time.Unix(5000, 0)
	e.repo.sites["shop"] = Site{Name: "shop", Codebase: "cb", Status: kernel.StatusActive, CreatedAt: ts}
	e.repo.domains = []Domain{{Host: "shop.example.com", Site: "shop", Primary: true}, {Host: "x.test", Site: "shop"}}
	m, err := e.Manifest(ctx, "shop")
	if err != nil {
		t.Fatal(err)
	}
	want := kernel.SiteManifest{
		Name: "shop", Codebase: "cb", CreatedAt: ts, Status: kernel.StatusActive,
		Domains: []kernel.ManifestDomain{{Host: "shop.example.com", Primary: true}, {Host: "x.test"}},
	}
	if !reflect.DeepEqual(m, want) {
		t.Errorf("manifest = %+v, want %+v", m, want)
	}
	if _, err := e.Manifest(ctx, "none"); !errors.Is(err, errs.ErrNotFound) {
		t.Errorf("missing = %v", err)
	}
}

func TestDrush(t *testing.T) {
	ctx := t.Context()
	e := newEnv(t)
	e.addSite("shop", "cb", kernel.StatusActive, "shop.example.com")
	e.addSite("inst", "cb", kernel.StatusInstalling, "inst.example.com")
	e.addSite("bad", "cb", kernel.StatusFailed, "bad.example.com")
	e.addSite("nodom", "cb", kernel.StatusActive)
	e.repo.domains = append(e.repo.domains, Domain{Host: "nonprimary.test", Site: "nodom"})
	e.drush.exit = 3

	var out bytes.Buffer
	exit, err := e.Exec(ctx, "shop", "drush", []string{"st"}, &out)
	if exit != 3 || err != nil || out.String() != "installed\n" {
		t.Errorf("exit %d err %v out %q", exit, err, out.String())
	}
	if _, err := e.Exec(ctx, "inst", "", []string{"st"}, io.Discard); err != nil {
		t.Errorf("installing: %v", err)
	}
	if want := (drushCall{"cb", "https://shop.example.com", []string{"st"}}); !reflect.DeepEqual(e.drush.calls[0], want) {
		t.Errorf("call = %+v", e.drush.calls[0])
	}

	tests := []struct {
		site, sub string
		is        error
	}{
		{"none", "site none", errs.ErrNotFound},
		{"bad", "site bad is failed", nil},
		{"nodom", "has no primary domain", nil},
	}
	for _, tt := range tests {
		_, err := e.Exec(ctx, tt.site, "", nil, io.Discard)
		if err == nil || !strings.Contains(err.Error(), tt.sub) || (tt.is != nil && !errors.Is(err, tt.is)) {
			t.Errorf("%s: %v", tt.site, err)
		}
	}
	if _, err := e.Exec(ctx, "shop", "wp", nil, io.Discard); err == nil || err.Error() != "site shop runs drupal: use colony drush" {
		t.Errorf("wrong tool = %v", err)
	}
	e.repo.fail["ListDomains"] = errBoom
	if _, err := e.Exec(ctx, "shop", "", nil, io.Discard); !errors.Is(err, errBoom) {
		t.Errorf("list err = %v", err)
	}
	e.cbs.err = errBoom
	if _, err := e.Exec(ctx, "shop", "", nil, io.Discard); !errors.Is(err, errBoom) {
		t.Errorf("runtime err = %v", err)
	}
}

func TestClearCache(t *testing.T) {
	ctx := t.Context()
	e := newEnv(t)
	e.addSite("shop", "cb", kernel.StatusActive, "shop.example.com")
	e.cbs.runtime = kernel.RuntimeWordPress
	if err := e.ClearCache(ctx, "shop"); err != nil || e.drush.tools[0] != "wp" || !reflect.DeepEqual(e.drush.calls[0].args, []string{"cache", "flush"}) {
		t.Errorf("%v %v %+v", err, e.drush.tools, e.drush.calls)
	}
	e.drush.exit = 1
	if err := e.ClearCache(ctx, "shop"); err == nil || err.Error() != "wp cache flush exited with status 1: installed" {
		t.Errorf("exit: %v", err)
	}
	if err := e.ClearCache(ctx, "none"); !errors.Is(err, errs.ErrNotFound) {
		t.Errorf("missing: %v", err)
	}
	e.cbs.err = errBoom
	if err := e.ClearCache(ctx, "shop"); !errors.Is(err, errBoom) {
		t.Errorf("runtime: %v", err)
	}
}

func TestCreateWordPress(t *testing.T) {
	e := newEnv(t)
	e.cbs.runtime = kernel.RuntimeWordPress
	c, err := e.Create(t.Context(), "blog", CreateOpts{Codebase: "wp"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"core", "install", "--url=https://blog.example.com", "--title=blog", "--admin_user=admin",
		"--admin_password=" + c.AdminPassword, "--admin_email=admin@blog.example.com", "--skip-email",
	}
	if e.drush.tools[0] != "wp" || e.drush.calls[0].uri != "https://blog.example.com" || !reflect.DeepEqual(e.drush.calls[0].args, want) {
		t.Errorf("%v %+v", e.drush.tools, e.drush.calls[0])
	}
}

func TestDomains(t *testing.T) {
	ctx := t.Context()
	e := newEnv(t)
	e.addSite("shop", "cb", kernel.StatusActive, "shop.example.com")
	e.addSite("blog", "cb", kernel.StatusActive, "blog.example.com")

	if d, err := e.Domains(ctx, "shop"); err != nil || len(d) != 1 {
		t.Errorf("Domains = %v %v", d, err)
	}

	// AddDomain normalizes, then syncs routes under the lock.
	if err := e.AddDomain(ctx, "shop", " WWW.Shop.Test:443 "); err != nil {
		t.Fatal(err)
	}
	if !e.lock.unlocked {
		t.Error("lock not released")
	}
	if got := (*e.calls)[len(*e.calls)-1]; got != "Sync" {
		t.Errorf("last call %q, want Sync", got)
	}
	d, _ := e.Domains(ctx, "shop")
	if len(d) != 2 || d[1].Host != "www.shop.test" || d[1].Primary {
		t.Errorf("domains = %v", d)
	}

	// Errors.
	var taken ErrDomainTaken
	if err := e.AddDomain(ctx, "blog", "www.shop.test"); !errors.As(err, &taken) || taken.Site != "shop" ||
		!strings.Contains(err.Error(), "domain www.shop.test already belongs to site shop") {
		t.Errorf("taken = %v", err)
	}
	if err := e.AddDomain(ctx, "shop", "bad host"); err == nil || !strings.Contains(err.Error(), "invalid host") {
		t.Errorf("bad host = %v", err)
	}
	if err := e.AddDomain(ctx, "none", "a.test"); !errors.Is(err, errs.ErrNotFound) {
		t.Errorf("missing site = %v", err)
	}
	e.lock.err = errBoom
	if err := e.AddDomain(ctx, "shop", "a.test"); !errors.Is(err, errBoom) {
		t.Errorf("lock = %v", err)
	}
	e.lock.err = nil
	e.routes.err = errBoom
	if err := e.AddDomain(ctx, "shop", "a.test"); !errors.Is(err, errBoom) {
		t.Errorf("sync = %v", err)
	}
}

func TestRemoveDomain(t *testing.T) {
	ctx := t.Context()
	e := newEnv(t)
	e.addSite("shop", "cb", kernel.StatusActive, "shop.example.com", "extra.test")

	if err := e.RemoveDomain(ctx, "EXTRA.test."); err != nil {
		t.Fatal(err)
	}
	if got := (*e.calls)[len(*e.calls)-1]; got != "Sync" {
		t.Errorf("last call %q", got)
	}
	if d, _ := e.Domains(ctx, "shop"); len(d) != 1 {
		t.Errorf("domains = %v", d)
	}
	if err := e.RemoveDomain(ctx, "shop.example.com"); err == nil || !strings.Contains(err.Error(), "cannot remove the primary domain of shop") {
		t.Errorf("primary = %v", err)
	}
	if err := e.RemoveDomain(ctx, "gone.test"); !errors.Is(err, errs.ErrNotFound) || !strings.Contains(err.Error(), "domain gone.test") {
		t.Errorf("missing = %v", err)
	}
	if err := e.RemoveDomain(ctx, "x y"); err == nil {
		t.Error("invalid host accepted")
	}
	e.repo.fail["ListDomains"] = errBoom
	if err := e.RemoveDomain(ctx, "a.test"); !errors.Is(err, errBoom) {
		t.Errorf("list = %v", err)
	}
	delete(e.repo.fail, "ListDomains")
	e.lock.err = errBoom
	if err := e.RemoveDomain(ctx, "a.test"); !errors.Is(err, errBoom) {
		t.Errorf("lock = %v", err)
	}
	e.lock.err = nil
	e.addSite("blog", "cb", kernel.StatusActive, "blog.example.com", "b2.test")
	e.routes.err = errBoom
	if err := e.RemoveDomain(ctx, "b2.test"); !errors.Is(err, errBoom) {
		t.Errorf("sync = %v", err)
	}
}

func TestMoveDomain(t *testing.T) {
	ctx := t.Context()
	e := newEnv(t)
	e.addSite("blog", "cb", kernel.StatusActive, "blog.example.com", "www.blog.test")
	e.addSite("blog2", "cb", kernel.StatusActive, "blog2.example.com")

	if err := e.MoveDomain(ctx, "WWW.blog.test.", "blog2"); err != nil {
		t.Fatal(err)
	}
	if got := (*e.calls)[len(*e.calls)-1]; got != "Sync" {
		t.Errorf("last call %q", got)
	}
	if d, _ := e.Domains(ctx, "blog2"); len(d) != 2 {
		t.Errorf("blog2 domains = %v", d)
	}
	if err := e.MoveDomain(ctx, "blog.example.com", "blog2"); err == nil || !strings.Contains(err.Error(), "cannot move the primary domain of blog") {
		t.Errorf("primary = %v", err)
	}
	if err := e.MoveDomain(ctx, "www.blog.test", "nope"); !errors.Is(err, errs.ErrNotFound) || !strings.Contains(err.Error(), "site nope") {
		t.Errorf("missing site = %v", err)
	}
	if err := e.MoveDomain(ctx, "gone.test", "blog"); !errors.Is(err, errs.ErrNotFound) || !strings.Contains(err.Error(), "domain gone.test") {
		t.Errorf("missing domain = %v", err)
	}
	if err := e.MoveDomain(ctx, "x y", "blog"); err == nil {
		t.Error("invalid host accepted")
	}
	e.routes.err = errBoom
	if err := e.MoveDomain(ctx, "www.blog.test", "blog"); !errors.Is(err, errBoom) {
		t.Errorf("sync = %v", err)
	}
}

func TestHosts(t *testing.T) {
	ctx := t.Context()
	e := newEnv(t)
	e.addSite("a", "one", kernel.StatusActive, "a.test", "a2.test")
	e.addSite("b", "two", kernel.StatusActive, "b.test")
	got, err := e.Hosts(ctx)
	want := map[string]map[string][]string{"one": {"a": {"a.test", "a2.test"}}, "two": {"b": {"b.test"}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Hosts = %v %v", got, err)
	}
	e.repo.fail["ListDomains"] = errBoom
	if _, err := e.Hosts(ctx); !errors.Is(err, errBoom) {
		t.Errorf("domains = %v", err)
	}
	e.repo.fail["ListSites"] = errBoom
	if _, err := e.Hosts(ctx); !errors.Is(err, errBoom) {
		t.Errorf("sites = %v", err)
	}
}

func TestCreate(t *testing.T) {
	ctx := t.Context()
	e := newEnv(t)
	var out bytes.Buffer
	c, err := e.Create(ctx, "shop", CreateOpts{ExistingConfig: true}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "shop" || c.URL != "https://shop.example.com" || len(c.AdminPassword) != 20 {
		t.Errorf("created = %+v", c)
	}
	if out.String() != "installed\n" || strings.Contains(out.String(), c.AdminPassword) {
		t.Errorf("out = %q", out.String())
	}
	if e.repo.sites["shop"].Status != kernel.StatusActive || e.repo.sites["shop"].Codebase != "default" {
		t.Errorf("site = %+v", e.repo.sites["shop"])
	}
	if d := e.repo.domains; len(d) != 1 || d[0] != (Domain{Host: "shop.example.com", Site: "shop", Primary: true}) {
		t.Errorf("domains = %v", d)
	}
	if !e.store.trees["default/shop"] {
		t.Error("site trees not created")
	}
	wantArgs := []string{"site:install", "standard", "--site-name=shop", "--account-name=admin", "--account-pass=" + c.AdminPassword, "-y", "--existing-config"}
	wantCall := drushCall{"default", "https://shop.example.com", wantArgs}
	if len(e.drush.calls) != 1 || !reflect.DeepEqual(e.drush.calls[0], wantCall) {
		t.Errorf("drush = %+v", e.drush.calls)
	}
	wantOrder := []string{"GetSite", "AddSite", "CreateDB:site_shop:cb_default", "Sync", "SetSiteStatus:active"}
	var order []string
	for _, c := range *e.calls {
		if c == "GetSite" || c == "AddSite" || strings.HasPrefix(c, "CreateDB") || c == "Sync" || strings.HasPrefix(c, "SetSiteStatus") {
			order = append(order, c)
		}
	}
	if !reflect.DeepEqual(order, wantOrder) {
		t.Errorf("order = %v, want %v", order, wantOrder)
	}
	if !e.lock.unlocked {
		t.Error("lock not released")
	}
}

func TestCreateOptions(t *testing.T) {
	e := newEnv(t)
	_, err := e.Create(t.Context(), "shop", CreateOpts{Codebase: "cb", Profile: "minimal"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	a := e.drush.calls[0].args
	if a[1] != "minimal" || e.drush.calls[0].codebase != "cb" || a[len(a)-1] != "-y" {
		t.Errorf("drush = %+v", e.drush.calls[0])
	}
}

func TestCreateRetriesUnfinishedSite(t *testing.T) {
	for _, status := range []string{kernel.StatusInstalling, kernel.StatusFailed} {
		t.Run(status, func(t *testing.T) {
			e := newEnv(t)
			e.addSite("shop", "default", status, "shop.example.com")
			if _, err := e.Create(t.Context(), "shop", CreateOpts{}, io.Discard); err != nil {
				t.Fatal(err)
			}
			if len(e.repo.domains) != 1 {
				t.Errorf("domains = %v: existing primary must not be added twice", e.repo.domains)
			}
			if e.repo.sites["shop"].Status != kernel.StatusActive {
				t.Errorf("status = %s", e.repo.sites["shop"].Status)
			}
			if !slices.Contains(*e.calls, "SetSiteStatus:installing") {
				t.Errorf("calls = %v", *e.calls)
			}
		})
	}
}

func TestCreateErrors(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*env)
		sub   string
		is    error
		name_ string
	}{
		{"invalid name", func(e *env) {}, "invalid name", nil, "X"},
		{"lock", func(e *env) { e.lock.err = errBoom }, "", errBoom, ""},
		{"codebase error", func(e *env) { e.cbs.err = errBoom }, "", errBoom, ""},
		{"codebase missing", func(e *env) { e.cbs.ok = false }, "codebase default does not exist", nil, ""},
		{"hosts list", func(e *env) { e.repo.fail["ListDomains"] = errBoom }, "", errBoom, ""},
		{"domain taken", func(e *env) { e.addSite("other", "default", kernel.StatusActive, "shop.example.com") }, "already belongs to site other", nil, ""},
		{"active", func(e *env) { e.addSite("shop", "default", kernel.StatusActive, "shop.example.com") }, "already exists", errs.ErrExists, ""},
		{"deleting", func(e *env) { e.addSite("shop", "default", kernel.StatusDeleting, "shop.example.com") }, "site shop is deleting", nil, ""},
		{"other codebase", func(e *env) { e.addSite("shop", "elsewhere", kernel.StatusFailed, "shop.example.com") }, "was created in codebase elsewhere, not default", nil, ""},
		{"claim retry status", func(e *env) {
			e.addSite("shop", "default", kernel.StatusFailed, "shop.example.com")
			e.repo.fail["SetSiteStatus:installing"] = errBoom
		}, "", errBoom, ""},
		{"claim get", func(e *env) { e.repo.fail["GetSite"] = errBoom }, "", errBoom, ""},
		{"claim add", func(e *env) { e.repo.fail["AddSite"] = errBoom }, "", errBoom, ""},
		{"provision list", func(e *env) { e.repo.fail["ListDomains#2"] = errBoom }, "", errBoom, ""},
		{"provision add domain", func(e *env) { e.repo.fail["AddDomain"] = errBoom }, "", errBoom, ""},
		{"provision db", func(e *env) { e.dbs.fail["CreateDB"] = errBoom }, "", errBoom, ""},
		{"provision storage", func(e *env) { e.store.ensureErr = errBoom }, "", errBoom, ""},
		{"provision sync", func(e *env) { e.routes.err = errBoom }, "", errBoom, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			tt.setup(e)
			n := tt.name_
			if n == "" {
				n = "shop"
			}
			c, err := e.Create(t.Context(), n, CreateOpts{}, io.Discard)
			if err == nil {
				t.Fatal("want error")
			}
			if c != (Created{}) {
				t.Errorf("created = %+v on error", c)
			}
			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Errorf("err = %v, want %v", err, tt.is)
			}
			if tt.sub != "" && !strings.Contains(err.Error(), tt.sub) {
				t.Errorf("err = %v, want containing %q", err, tt.sub)
			}
			if len(e.drush.calls) != 0 {
				t.Error("drush ran despite earlier failure")
			}
		})
	}
}

func TestCreateActiveStatusFails(t *testing.T) {
	e := newEnv(t)
	e.repo.fail["SetSiteStatus:active"] = errBoom
	c, err := e.Create(t.Context(), "shop", CreateOpts{}, io.Discard)
	if !errors.Is(err, errBoom) || c != (Created{}) {
		t.Errorf("c %+v err %v", c, err)
	}
}

func TestCreateDrushFailure(t *testing.T) {
	for _, tt := range []struct {
		name string
		exit int
		err  error
		sub  string
	}{
		{"error", 0, errBoom, "boom"},
		{"exit status", 2, nil, "drush site:install exited with status 2"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			e.drush.exit, e.drush.err = tt.exit, tt.err
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			_, err := e.Create(ctx, "shop", CreateOpts{}, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tt.sub) {
				t.Fatalf("err = %v", err)
			}
			if e.repo.sites["shop"].Status != kernel.StatusFailed {
				t.Errorf("status = %s, want failed", e.repo.sites["shop"].Status)
			}
		})
	}
}

func TestDelete(t *testing.T) {
	ctx := t.Context()
	e := newEnv(t)
	e.addSite("shop", "cb", kernel.StatusActive, "shop.example.com")
	e.store.trees["cb/shop"] = true
	*e.calls = nil
	path, err := e.Delete(ctx, "shop", true)
	if err != nil || path != "/b/x.tar.gz" {
		t.Fatalf("path %q err %v", path, err)
	}
	want := []string{"GetSite", "Backup:shop", "SetSiteStatus:deleting", "DropDB:site_shop:cb_cb", "RemoveSecrets:cb:shop", "DeleteSite", "Sync"}
	if !reflect.DeepEqual(*e.calls, want) {
		t.Errorf("calls = %v\nwant    %v", *e.calls, want)
	}
	if e.store.trees["cb/shop"] {
		t.Error("site trees still there")
	}
	if _, ok := e.repo.sites["shop"]; ok {
		t.Error("site row remains")
	}
	if !e.lock.unlocked {
		t.Error("lock not released")
	}
}

func TestDeleteNoBackup(t *testing.T) {
	e := newEnv(t)
	e.addSite("shop", "cb", kernel.StatusFailed)
	path, err := e.Delete(t.Context(), "shop", false)
	if err != nil || path != "" {
		t.Fatalf("path %q err %v", path, err)
	}
	for _, c := range *e.calls {
		if strings.HasPrefix(c, "Backup") {
			t.Errorf("backup ran: %v", *e.calls)
		}
	}
}

func TestDeleteErrors(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*env)
		sub   string
		is    error
		path  string
		last  string // last call expected
	}{
		{"lock", func(e *env) { e.lock.err = errBoom }, "", errBoom, "", ""},
		{"missing", func(e *env) { delete(e.repo.sites, "shop") }, "site shop", errs.ErrNotFound, "", "GetSite"},
		{"backup", func(e *env) { e.backups.err = errBoom }, "backup before delete (--no-backup skips it)", errBoom, "", "Backup:shop"},
		{"status", func(e *env) { e.repo.fail["SetSiteStatus:deleting"] = errBoom }, "", errBoom, "", "SetSiteStatus:deleting"},
		{"drop db", func(e *env) { e.dbs.fail["DropDB"] = errBoom }, "", errBoom, "/b/x.tar.gz", "DropDB:site_shop:cb_cb"},
		{"secrets", func(e *env) { e.secrets.err = errBoom }, "", errBoom, "/b/x.tar.gz", "RemoveSecrets:cb:shop"},
		{"delete row", func(e *env) { e.repo.fail["DeleteSite"] = errBoom }, "", errBoom, "/b/x.tar.gz", "DeleteSite"},
		{"routes", func(e *env) { e.routes.err = errBoom }, "", errBoom, "/b/x.tar.gz", "Sync"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			e.addSite("shop", "cb", kernel.StatusActive, "shop.example.com")
			tt.setup(e)
			*e.calls = nil
			path, err := e.Delete(t.Context(), "shop", true)
			if err == nil {
				t.Fatal("want error")
			}
			if path != tt.path {
				t.Errorf("path = %q, want %q", path, tt.path)
			}
			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Errorf("err = %v, want %v", err, tt.is)
			}
			if tt.sub != "" && !strings.Contains(err.Error(), tt.sub) {
				t.Errorf("err = %v, want containing %q", err, tt.sub)
			}
			if n := len(*e.calls); tt.last != "" && (n == 0 || (*e.calls)[n-1] != tt.last) {
				t.Errorf("calls = %v, want last %q", *e.calls, tt.last)
			}
		})
	}
	t.Run("invalid name", func(t *testing.T) {
		if _, err := newEnv(t).Delete(t.Context(), "X", false); err == nil {
			t.Error("want error")
		}
	})
}

func TestDeleteStorageFails(t *testing.T) {
	e := newEnv(t)
	e.addSite("shop", "cb", kernel.StatusActive)
	e.store.removeErr = errBoom
	_, err := e.Delete(t.Context(), "shop", false)
	if err == nil {
		t.Fatal("want error")
	}
	for _, c := range *e.calls {
		if strings.HasPrefix(c, "RemoveSecrets") || c == "DeleteSite" {
			t.Errorf("went on after failed removal: %v", *e.calls)
		}
	}
}

func TestRecreate(t *testing.T) {
	ctx := t.Context()
	e := newEnv(t)
	m := kernel.SiteManifest{Name: "shop", Codebase: "cb", Domains: []kernel.ManifestDomain{
		{Host: "old.example.org", Primary: true}, // ignored: the primary follows the target
		{Host: "WWW.Shop.Test", Primary: false},
		{Host: "shop.example.com"}, // same as the new primary: not added twice
	}}
	for i := range 2 { // second run: idempotent
		if err := e.Recreate(ctx, m); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
	}
	if s := e.repo.sites["shop"]; s.Status != kernel.StatusInstalling || s.Codebase != "cb" {
		t.Errorf("site = %+v", s)
	}
	want := []Domain{{Host: "shop.example.com", Site: "shop", Primary: true}, {Host: "www.shop.test", Site: "shop"}}
	if !reflect.DeepEqual(e.repo.domains, want) {
		t.Errorf("domains = %v, want %v", e.repo.domains, want)
	}
	if !e.store.trees["cb/shop"] {
		t.Error("site trees not created")
	}
	found := false
	for _, c := range *e.calls {
		found = found || c == "CreateDB:site_shop:cb_cb"
	}
	if !found {
		t.Errorf("database not created: %v", *e.calls)
	}
}

func TestRecreateErrors(t *testing.T) {
	good := kernel.SiteManifest{Name: "shop", Codebase: "cb", Domains: []kernel.ManifestDomain{{Host: "x.test"}}}
	tests := []struct {
		name  string
		m     func() kernel.SiteManifest
		setup func(*env)
		sub   string
		is    error
	}{
		{"invalid name", func() kernel.SiteManifest { m := good; m.Name = "X"; return m }, func(*env) {}, "invalid name", nil},
		{"codebase err", func() kernel.SiteManifest { return good }, func(e *env) { e.cbs.err = errBoom }, "", errBoom},
		{"codebase missing", func() kernel.SiteManifest { return good }, func(e *env) { e.cbs.ok = false }, "codebase cb does not exist", nil},
		{"bad host", func() kernel.SiteManifest {
			m := good
			m.Domains = []kernel.ManifestDomain{{Host: "bad host"}}
			return m
		}, func(*env) {}, "invalid host", nil},
		{"hosts taken", func() kernel.SiteManifest { return good }, func(e *env) { e.addSite("other", "cb", kernel.StatusActive, "x.test") }, "already belongs to site other", nil},
		{"hosts list", func() kernel.SiteManifest { return good }, func(e *env) { e.repo.fail["ListDomains"] = errBoom }, "", errBoom},
		{"add site", func() kernel.SiteManifest { return good }, func(e *env) { e.repo.fail["AddSite"] = errBoom }, "", errBoom},
		{"add domain", func() kernel.SiteManifest { return good }, func(e *env) { e.repo.fail["AddDomain"] = errBoom }, "", errBoom},
		{"db", func() kernel.SiteManifest { return good }, func(e *env) { e.dbs.fail["CreateDB"] = errBoom }, "", errBoom},
		{"storage", func() kernel.SiteManifest { return good }, func(e *env) { e.store.ensureErr = errBoom }, "", errBoom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			tt.setup(e)
			err := e.Recreate(t.Context(), tt.m())
			if err == nil {
				t.Fatal("want error")
			}
			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Errorf("err = %v, want %v", err, tt.is)
			}
			if tt.sub != "" && !strings.Contains(err.Error(), tt.sub) {
				t.Errorf("err = %v, want containing %q", err, tt.sub)
			}
		})
	}
}

// A domain taken by another site, raced in after the host check, still fails.
type racyRepo struct {
	*fakeRepo
	err error
}

func (r racyRepo) AddDomain(context.Context, Domain) error { return r.err }

func TestRecreateAddDomainTaken(t *testing.T) {
	for _, tt := range []struct {
		owner string
		fail  bool
	}{{"shop", false}, {"other", true}} {
		e := newEnv(t)
		e.Repo = racyRepo{e.repo, ErrDomainTaken{Host: "x.test", Site: tt.owner}}
		err := e.Recreate(t.Context(), kernel.SiteManifest{Name: "shop", Codebase: "cb"})
		if (err != nil) != tt.fail {
			t.Errorf("owner %s: err = %v", tt.owner, err)
		}
	}
}

func TestErrDomainTakenMessage(t *testing.T) {
	if got := (ErrDomainTaken{Host: "a.test", Site: "s"}).Error(); got != "domain a.test already belongs to site s" {
		t.Error(got)
	}
}
