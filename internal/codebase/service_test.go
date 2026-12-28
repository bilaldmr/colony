package codebase

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

var drupal, _ = kernel.RuntimeNamed(kernel.RuntimeDrupal)

var errBoom = errors.New("boom")

type fakeRepo struct {
	rows                                    map[string]Codebase
	addErr, updErr, getErr, listErr, delErr error
	updated                                 []Codebase
	deleted                                 []string
}

func (f *fakeRepo) AddCodebase(_ context.Context, c Codebase) error {
	if f.addErr != nil {
		return f.addErr
	}
	if _, ok := f.rows[c.Name]; ok {
		return errs.ErrExists
	}
	f.rows[c.Name] = c
	return nil
}

func (f *fakeRepo) UpdateCodebase(_ context.Context, c Codebase) error {
	if f.updErr != nil {
		return f.updErr
	}
	f.updated = append(f.updated, c)
	f.rows[c.Name] = c
	return nil
}

func (f *fakeRepo) GetCodebase(_ context.Context, n string) (Codebase, error) {
	if f.getErr != nil {
		return Codebase{}, f.getErr
	}
	c, ok := f.rows[n]
	if !ok {
		return Codebase{}, errs.ErrNotFound
	}
	return c, nil
}

func (f *fakeRepo) ListCodebases(context.Context) ([]Codebase, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	var r []Codebase
	for _, c := range f.rows {
		r = append(r, c)
	}
	return r, nil
}

func (f *fakeRepo) DeleteCodebase(_ context.Context, n string) error {
	if f.delErr != nil {
		return f.delErr
	}
	f.deleted = append(f.deleted, n)
	delete(f.rows, n)
	return nil
}

type fakeUsers struct {
	err   error
	users map[string]string
}

func (f *fakeUsers) EnsureUser(_ context.Context, u, p string) error {
	if f.err != nil {
		return f.err
	}
	f.users[u] = p
	return nil
}

type fakeOrch struct {
	secrets                map[string][]byte
	ensureErr              map[string]error // by secret name
	removeErr              map[string]error
	upsertErr, removeCbErr error
	upserts                []Spec
	removedCb              []string
	removedSecrets         []string
	removeCtxErrs          []error
}

func (f *fakeOrch) EnsureSecret(_ context.Context, n string, v []byte) (bool, error) {
	if err := f.ensureErr[n]; err != nil {
		return false, err
	}
	if _, ok := f.secrets[n]; ok {
		return false, nil
	}
	f.secrets[n] = v
	return true, nil
}

func (f *fakeOrch) RemoveSecret(ctx context.Context, n string) error {
	f.removedSecrets = append(f.removedSecrets, n)
	f.removeCtxErrs = append(f.removeCtxErrs, ctx.Err())
	if err := f.removeErr[n]; err != nil {
		return err
	}
	delete(f.secrets, n)
	return nil
}

func (f *fakeOrch) UpsertCodebase(_ context.Context, s Spec) error {
	f.upserts = append(f.upserts, s)
	return f.upsertErr
}

func (f *fakeOrch) RemoveCodebase(_ context.Context, n string) error {
	f.removedCb = append(f.removedCb, n)
	return f.removeCbErr
}

type fakeSites struct {
	n   int
	err error
}

type fakeRoutes struct {
	calls int
	err   error
}

func (f *fakeRoutes) Sync(context.Context) error { f.calls++; return f.err }

type fakeLock struct {
	err      error
	unlocked bool
}

func (l *fakeLock) Lock(context.Context) (func(), error) {
	return func() { l.unlocked = true }, l.err
}

type rig struct {
	svc    *Service
	repo   *fakeRepo
	users  *fakeUsers
	orch   *fakeOrch
	sites  fakeSites
	routes *fakeRoutes
	lock   *fakeLock
	store  *fakeStorage
}

// fakeStorage records which codebases' trees were ensured and removed.
type fakeStorage struct {
	ensured, removed     []string
	ensureErr, removeErr error
}

func (f *fakeStorage) EnsureCodebase(name string) error {
	f.ensured = append(f.ensured, name)
	return f.ensureErr
}

func (f *fakeStorage) RemoveCodebase(name string) error {
	f.removed = append(f.removed, name)
	return f.removeErr
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{
		repo:   &fakeRepo{rows: map[string]Codebase{}},
		users:  &fakeUsers{users: map[string]string{}},
		orch:   &fakeOrch{secrets: map[string][]byte{}, ensureErr: map[string]error{}, removeErr: map[string]error{}},
		routes: &fakeRoutes{},
		lock:   &fakeLock{},
	}
	r.store = &fakeStorage{}
	r.svc = &Service{Repo: r.repo, Users: r.users, Orch: r.orch, Routes: r.routes, Lock: r.lock, Storage: r.store, Engine: kernel.DBMariaDB}
	r.svc.Sites = &r.sites
	return r
}

func (f *fakeSites) Count(context.Context, string) (int, error) { return f.n, f.err }

func TestAddNew(t *testing.T) {
	r := newRig(t)
	err := r.svc.Add(t.Context(), "my-cb", "", "img:1", 0, "", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.repo.rows["my-cb"]; got.Image != "img:1" || got.Port != 80 || got.Docroot != "/var/www/html/web" || got.Runtime != "drupal" {
		t.Errorf("row %+v", got)
	}
	db, salt := r.orch.secrets["colony_cb_my-cb_db"], r.orch.secrets["colony_cb_my-cb_salt"]
	if len(db) != 64 || len(salt) != 64 || string(db) == string(salt) {
		t.Errorf("secrets db=%q salt=%q", db, salt)
	}
	if r.users.users["cb_my_cb"] != string(db) {
		t.Errorf("db user password %q != secret %q", r.users.users["cb_my_cb"], db)
	}
	want := Spec{Name: "my-cb", Image: "img:1", Port: 80, Docroot: "/var/www/html/web", CronInterval: 5 * time.Minute, Runtime: drupal}
	if !reflect.DeepEqual(r.orch.upserts, []Spec{want}) {
		t.Errorf("upserts %+v", r.orch.upserts)
	}
	if r.routes.calls != 1 || !r.lock.unlocked {
		t.Errorf("routes %d unlocked %v", r.routes.calls, r.lock.unlocked)
	}
	if !reflect.DeepEqual(r.store.ensured, []string{"my-cb"}) {
		t.Errorf("storage ensured %v", r.store.ensured)
	}
}

func TestAddRerunKeepsSecretsAndUpdates(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	if err := r.svc.Add(ctx, "cb", "", "img:1", 80, ""); err != nil {
		t.Fatal(err)
	}
	pw := string(r.orch.secrets["colony_cb_cb_db"])
	r.users.users = map[string]string{}
	if err := r.svc.Add(ctx, "cb", "", "img:2", 8080, "/web"); err != nil {
		t.Fatal(err)
	}
	if string(r.orch.secrets["colony_cb_cb_db"]) != pw || len(r.users.users) != 0 {
		t.Error("existing secret must be kept and the user not re-set")
	}
	if got := r.repo.rows["cb"]; got.Image != "img:2" || got.Port != 8080 || got.Docroot != "/web" || len(r.repo.updated) != 1 {
		t.Errorf("row %+v", got)
	}
	if last := r.orch.upserts[1]; last.CronInterval != 0 || last.Port != 8080 {
		t.Errorf("spec %+v", last)
	}
	if len(r.orch.removedSecrets) != 0 {
		t.Error("nothing created, nothing to roll back")
	}
}

func TestAddRuntime(t *testing.T) {
	ctx := t.Context()
	r := newRig(t)
	if err := r.svc.Add(ctx, "wp", "wordpress", "i", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Add(ctx, "net", "dotnet", "i", 0, ""); err != nil || r.repo.rows["net"].Port != 8080 || r.repo.rows["net"].Docroot != "/app/wwwroot" {
		t.Errorf("dotnet defaults: %v %+v", err, r.repo.rows["net"])
	}
	if got := r.repo.rows["wp"]; got.Runtime != "wordpress" || got.Docroot != "/var/www/html" || r.orch.upserts[0].Runtime.Tool != "wp" {
		t.Errorf("row %+v spec %+v", got, r.orch.upserts[0])
	}
	if err := r.svc.Add(ctx, "wp", "", "i:2", 0, ""); err != nil || r.repo.rows["wp"].Runtime != "wordpress" {
		t.Errorf("re-run keeps the runtime: %v %+v", err, r.repo.rows["wp"])
	}
	if err := r.svc.Add(ctx, "wp", "drupal", "i", 0, ""); err == nil || err.Error() != "codebase wp runs wordpress; the runtime of a codebase is fixed" {
		t.Errorf("changed runtime: %v", err)
	}
	if err := r.svc.Add(ctx, "xx", "rails", "i", 0, ""); err == nil || !strings.Contains(err.Error(), `unknown runtime "rails"`) {
		t.Errorf("unknown runtime: %v", err)
	}
	for _, p := range []int{-1, 65536} {
		if err := r.svc.Add(ctx, "xx", "", "i", p, ""); err == nil || !strings.HasPrefix(err.Error(), "invalid port") {
			t.Errorf("port %d: %v", p, err)
		}
	}
	for _, d := range []string{"web", "/var/www/../x", "/var/www/", "/a b", "/a;b"} {
		if err := r.svc.Add(ctx, "xx", "", "i", 0, d); err == nil || !strings.HasPrefix(err.Error(), "invalid docroot") {
			t.Errorf("docroot %q: %v", d, err)
		}
	}
	r.svc.Engine = kernel.DBPostgres
	if err := r.svc.Add(ctx, "pg", "wordpress", "i", 0, ""); err == nil || err.Error() != "wordpress does not run on postgres" {
		t.Errorf("engine: %v", err)
	}
	r.repo.getErr = errBoom
	if err := r.svc.Add(ctx, "wp", "", "i", 0, ""); !errors.Is(err, errBoom) {
		t.Errorf("get: %v", err)
	}
}

func TestRuntime(t *testing.T) {
	r := newRig(t)
	r.repo.rows["wp"] = Codebase{Name: "wp", Runtime: "wordpress"}
	rt, err := r.svc.Runtime(t.Context(), "wp")
	if err != nil || rt.Name != "wordpress" {
		t.Errorf("%+v %v", rt, err)
	}
	if _, err := r.svc.Runtime(t.Context(), "none"); !errors.Is(err, errs.ErrNotFound) || !strings.HasPrefix(err.Error(), "codebase none: ") {
		t.Errorf("missing: %v", err)
	}
}

func TestAddValidation(t *testing.T) {
	r := newRig(t)
	if err := r.svc.Add(t.Context(), "Bad Name", "", "i", 0, ""); err == nil {
		t.Error("bad name accepted")
	}
	if err := r.svc.Add(t.Context(), "ok", "", "", 0, ""); err == nil || !strings.Contains(err.Error(), "image") {
		t.Errorf("empty image: %v", err)
	}
	r.lock.err = errBoom
	if err := r.svc.Add(t.Context(), "ok", "", "i", 0, ""); !errors.Is(err, errBoom) || len(r.orch.secrets) != 0 {
		t.Errorf("lock: %v", err)
	}
}

func TestAddFailuresRollBackCreatedSecrets(t *testing.T) {
	const db, salt = "colony_cb_cb_db", "colony_cb_cb_salt"
	tests := []struct {
		name        string
		setup       func(*rig)
		removed     []string
		secretsLeft int
	}{
		{"db secret", func(r *rig) { r.orch.ensureErr[db] = errBoom }, nil, 0},
		{"ensure user", func(r *rig) { r.users.err = errBoom }, []string{db}, 0},
		{"salt secret", func(r *rig) { r.orch.ensureErr[salt] = errBoom }, []string{db}, 0},
		{"repo add", func(r *rig) { r.repo.addErr = errBoom }, []string{db, salt}, 0},
		{"repo update", func(r *rig) {
			r.repo.rows["cb"] = Codebase{Name: "cb"}
			r.repo.updErr = errBoom
		}, []string{db, salt}, 0},
		{"upsert", func(r *rig) { r.orch.upsertErr = errBoom }, []string{db, salt}, 0},
		{"routes", func(r *rig) { r.routes.err = errBoom }, []string{db, salt}, 0},
	}
	for _, tc := range tests {
		r := newRig(t)
		tc.setup(r)
		ctx, cancel := context.WithCancel(t.Context())
		err := r.svc.Add(ctx, "cb", "", "i", 0, "")
		cancel()
		if !errors.Is(err, errBoom) {
			t.Errorf("%s: err %v", tc.name, err)
		}
		if !reflect.DeepEqual(r.orch.removedSecrets, tc.removed) || len(r.orch.secrets) != tc.secretsLeft {
			t.Errorf("%s: removed %v left %d", tc.name, r.orch.removedSecrets, len(r.orch.secrets))
		}
		if !r.lock.unlocked {
			t.Errorf("%s: lock held", tc.name)
		}
	}
}

func TestAddRollbackIgnoresRemoveErrorAndCancel(t *testing.T) {
	r := newRig(t)
	r.orch.removeErr["colony_cb_cb_db"] = errors.New("cannot remove")
	r.users.err = errBoom
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // rollback must still run on a live context
	if err := r.svc.Add(ctx, "cb", "", "i", 0, ""); !errors.Is(err, errBoom) {
		t.Fatalf("err %v", err)
	}
	if len(r.orch.removeCtxErrs) != 1 || r.orch.removeCtxErrs[0] != nil {
		t.Errorf("rollback ctx errs %v", r.orch.removeCtxErrs)
	}
}

func TestAddDirError(t *testing.T) {
	r := newRig(t)
	r.store.ensureErr = errBoom
	err := r.svc.Add(t.Context(), "cb", "", "i", 0, "")
	if err == nil || len(r.orch.upserts) != 0 || len(r.orch.secrets) != 0 {
		t.Errorf("err %v upserts %d secrets %d", err, len(r.orch.upserts), len(r.orch.secrets))
	}
}

func seed(t *testing.T, r *rig, name string) {
	t.Helper()
	if err := r.svc.Add(t.Context(), name, "", "i", 0, ""); err != nil {
		t.Fatal(err)
	}
	*r.orch = fakeOrch{secrets: r.orch.secrets, ensureErr: map[string]error{}, removeErr: map[string]error{}}
	r.routes.calls = 0
	r.lock.unlocked = false
}

func TestRemove(t *testing.T) {
	r := newRig(t)
	seed(t, r, "cb")
	if err := r.svc.Remove(t.Context(), "cb"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.orch.removedCb, []string{"cb"}) || len(r.orch.secrets) != 0 ||
		!reflect.DeepEqual(r.orch.removedSecrets, []string{"colony_cb_cb_db", "colony_cb_cb_salt"}) {
		t.Errorf("orch %+v", r.orch)
	}
	if !reflect.DeepEqual(r.repo.deleted, []string{"cb"}) || !r.lock.unlocked {
		t.Errorf("deleted %v", r.repo.deleted)
	}
	if !reflect.DeepEqual(r.store.removed, []string{"cb"}) {
		t.Errorf("storage removed %v", r.store.removed)
	}
}

func TestRemoveErrors(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*rig)
		check func(*testing.T, *rig, error)
	}{
		{"lock", func(r *rig) { r.lock.err = errBoom }, func(t *testing.T, r *rig, err error) {
			if !errors.Is(err, errBoom) || len(r.orch.removedCb) != 0 {
				t.Errorf("err %v", err)
			}
		}},
		{"missing", func(r *rig) { delete(r.repo.rows, "cb") }, func(t *testing.T, r *rig, err error) {
			if !errors.Is(err, errs.ErrNotFound) || !strings.HasPrefix(err.Error(), "codebase cb: ") {
				t.Errorf("err %v", err)
			}
		}},
		{"count error", func(r *rig) { r.sites.err = errBoom }, func(t *testing.T, r *rig, err error) {
			if !errors.Is(err, errBoom) || len(r.orch.removedCb) != 0 {
				t.Errorf("err %v", err)
			}
		}},
		{"has sites", func(r *rig) { r.sites.n = 3 }, func(t *testing.T, r *rig, err error) {
			if err == nil || err.Error() != "codebase cb still has 3 sites" || len(r.orch.removedCb) != 0 {
				t.Errorf("err %v", err)
			}
		}},
		{"remove services", func(r *rig) { r.orch.removeCbErr = errBoom }, func(t *testing.T, r *rig, err error) {
			if !errors.Is(err, errBoom) || len(r.orch.removedSecrets) != 0 || len(r.repo.deleted) != 0 {
				t.Errorf("err %v", err)
			}
		}},
		{"remove db secret", func(r *rig) { r.orch.removeErr["colony_cb_cb_db"] = errBoom }, func(t *testing.T, r *rig, err error) {
			if !errors.Is(err, errBoom) || len(r.repo.deleted) != 0 {
				t.Errorf("err %v", err)
			}
		}},
		{"remove salt secret", func(r *rig) { r.orch.removeErr["colony_cb_cb_salt"] = errBoom }, func(t *testing.T, r *rig, err error) {
			if !errors.Is(err, errBoom) || len(r.repo.deleted) != 0 {
				t.Errorf("err %v", err)
			}
		}},
		{"remove storage", func(r *rig) { r.store.removeErr = errBoom }, func(t *testing.T, r *rig, err error) {
			if !errors.Is(err, errBoom) || len(r.repo.deleted) != 0 {
				t.Errorf("err %v", err)
			}
		}},
		{"delete row", func(r *rig) { r.repo.delErr = errBoom }, func(t *testing.T, r *rig, err error) {
			if !errors.Is(err, errBoom) {
				t.Errorf("err %v", err)
			}
		}},
	}
	for _, tc := range tests {
		r := newRig(t)
		seed(t, r, "cb")
		tc.setup(r)
		err := r.svc.Remove(t.Context(), "cb")
		tc.check(t, r, err)
		if tc.name != "lock" && !r.lock.unlocked {
			t.Errorf("%s: lock held", tc.name)
		}
	}
}

func TestListExistsSetImagePorts(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.repo.rows["a"] = Codebase{Name: "a", Image: "i", Port: 80}
	r.repo.rows["b"] = Codebase{Name: "b", Image: "i", Port: 8080}

	l, err := r.svc.List(ctx)
	if err != nil || len(l) != 2 {
		t.Errorf("list %v %v", l, err)
	}
	p, err := r.svc.Ports(ctx)
	if err != nil || !reflect.DeepEqual(p, map[string]int{"a": 80, "b": 8080}) {
		t.Errorf("ports %v %v", p, err)
	}
	if ok, err := r.svc.Exists(ctx, "a"); !ok || err != nil {
		t.Errorf("exists a: %v %v", ok, err)
	}
	if ok, err := r.svc.Exists(ctx, "zz"); ok || err != nil {
		t.Errorf("exists zz: %v %v", ok, err)
	}
	if err := r.svc.SetImage(ctx, "a", "new"); err != nil || r.repo.rows["a"].Image != "new" || r.repo.rows["a"].Port != 80 {
		t.Errorf("setimage %v %+v", err, r.repo.rows["a"])
	}
	if err := r.svc.SetImage(ctx, "zz", "x"); !errors.Is(err, errs.ErrNotFound) || !strings.HasPrefix(err.Error(), "codebase zz: ") {
		t.Errorf("setimage missing: %v", err)
	}
	r.repo.updErr = errBoom
	if err := r.svc.SetImage(ctx, "a", "x"); !errors.Is(err, errBoom) {
		t.Errorf("setimage update: %v", err)
	}

	r.repo.getErr, r.repo.listErr = errBoom, errBoom
	if ok, err := r.svc.Exists(ctx, "a"); ok || !errors.Is(err, errBoom) {
		t.Errorf("exists err: %v %v", ok, err)
	}
	if _, err := r.svc.List(ctx); !errors.Is(err, errBoom) {
		t.Errorf("list err %v", err)
	}
	if p, err := r.svc.Ports(ctx); p != nil || !errors.Is(err, errBoom) {
		t.Errorf("ports err %v %v", p, err)
	}
}
