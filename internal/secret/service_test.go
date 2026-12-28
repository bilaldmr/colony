package secret

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

var errBoom = errors.New("boom")

type fakeStore struct {
	secrets  []Secret
	calls    []string
	skips    [][]string
	created  []byte
	failList error
	failCr   error
	failSync error
	failRm   map[string]error
}

func (f *fakeStore) CreateAppSecret(_ context.Context, s Secret, v []byte) error {
	f.calls = append(f.calls, "create")
	f.created = v
	if f.failCr != nil {
		return f.failCr
	}
	s.ID = "new"
	f.secrets = append(f.secrets, s)
	return nil
}

func (f *fakeStore) ListAppSecrets(_ context.Context, cb string) ([]Secret, error) {
	if f.failList != nil {
		return nil, f.failList
	}
	var out []Secret
	for _, s := range f.secrets {
		if cb == "" || s.Codebase == cb {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeStore) RemoveAppSecret(_ context.Context, id string) error {
	f.calls = append(f.calls, "remove:"+id)
	return f.failRm[id]
}

func (f *fakeStore) SyncAppSecrets(_ context.Context, cb string, skip ...string) error {
	f.calls = append(f.calls, "sync:"+cb)
	f.skips = append(f.skips, skip)
	return f.failSync
}

type fakeCBs struct {
	ok  bool
	err error
}

func (f fakeCBs) Exists(context.Context, string) (bool, error) { return f.ok, f.err }

type fakeSites struct {
	cb  string
	err error
}

func (f fakeSites) CodebaseOf(context.Context, string) (string, error) { return f.cb, f.err }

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

func newSvc() (*Service, *fakeStore, *fakeLock) {
	st := &fakeStore{}
	lk := &fakeLock{}
	return &Service{Store: st, Codebases: fakeCBs{ok: true}, Sites: fakeSites{cb: "blog"}, Lock: lk}, st, lk
}

func TestResolve(t *testing.T) {
	tests := []struct {
		name    string
		svc     *Service
		in, out Scope
		errSub  string
		errIs   error
	}{
		{"site fills codebase", &Service{Sites: fakeSites{cb: "blog"}}, Scope{Site: "shop"}, Scope{Codebase: "blog", Site: "shop"}, "", nil},
		{"site matching codebase", &Service{Sites: fakeSites{cb: "blog"}}, Scope{Codebase: "blog", Site: "shop"}, Scope{Codebase: "blog", Site: "shop"}, "", nil},
		{"site invalid name", &Service{}, Scope{Site: "BAD"}, Scope{Site: "BAD"}, "invalid name", nil},
		{"site lookup error", &Service{Sites: fakeSites{err: errBoom}}, Scope{Site: "shop"}, Scope{Site: "shop"}, "", errBoom},
		{"site codebase mismatch", &Service{Sites: fakeSites{cb: "blog"}}, Scope{Codebase: "other", Site: "shop"}, Scope{Codebase: "other", Site: "shop"}, "is in codebase blog, not other", nil},
		{"codebase ok", &Service{Codebases: fakeCBs{ok: true}}, Scope{Codebase: "blog"}, Scope{Codebase: "blog"}, "", nil},
		{"codebase invalid name", &Service{}, Scope{Codebase: "X"}, Scope{Codebase: "X"}, "invalid name", nil},
		{"codebase missing", &Service{Codebases: fakeCBs{}}, Scope{Codebase: "blog"}, Scope{Codebase: "blog"}, "does not exist", nil},
		{"codebase lookup error", &Service{Codebases: fakeCBs{err: errBoom}}, Scope{Codebase: "blog"}, Scope{Codebase: "blog"}, "", errBoom},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.svc.Resolve(t.Context(), tt.in)
			if got != tt.out {
				t.Errorf("scope = %+v, want %+v", got, tt.out)
			}
			switch {
			case tt.errIs != nil:
				if !errors.Is(err, tt.errIs) {
					t.Errorf("err = %v, want %v", err, tt.errIs)
				}
			case tt.errSub != "":
				if err == nil || !strings.Contains(err.Error(), tt.errSub) {
					t.Errorf("err = %v, want containing %q", err, tt.errSub)
				}
			case err != nil:
				t.Errorf("unexpected error %v", err)
			}
		})
	}
}

func TestCheckName(t *testing.T) {
	for _, n := range []string{"A", "STRIPE_KEY", "K1_2"} {
		if err := checkName(n); err != nil {
			t.Errorf("checkName(%q) = %v", n, err)
		}
	}
	for _, n := range []string{"", "lower", "1ABC", "A-B", strings.Repeat("A", 65)} {
		if err := checkName(n); err == nil || !strings.Contains(err.Error(), "invalid secret name") {
			t.Errorf("checkName(%q) = %v, want error", n, err)
		}
	}
}

func TestSetRotates(t *testing.T) {
	s, st, lk := newSvc()
	st.secrets = []Secret{
		{ID: "o1", Codebase: "blog", Site: "", Name: "KEY"},
		{ID: "o2", Codebase: "blog", Site: "", Name: "KEY"},
		{ID: "x", Codebase: "blog", Site: "", Name: "OTHER"},
		{ID: "y", Codebase: "blog", Site: "shop", Name: "KEY"},
	}
	if err := s.Set(t.Context(), Scope{Codebase: "blog"}, "KEY", []byte("v")); err != nil {
		t.Fatal(err)
	}
	want := []string{"create", "sync:blog", "remove:o1", "remove:o2"}
	if !reflect.DeepEqual(st.calls, want) {
		t.Errorf("calls = %v, want %v", st.calls, want)
	}
	if len(st.skips[0]) != 0 {
		t.Errorf("sync skip = %v, want none", st.skips[0])
	}
	if string(st.created) != "v" {
		t.Errorf("value = %q", st.created)
	}
	if !lk.unlocked {
		t.Error("lock not released")
	}
}

func TestSetErrors(t *testing.T) {
	sc := Scope{Codebase: "blog"}
	tests := []struct {
		name  string
		setup func(*Service, *fakeStore, *fakeLock)
		key   string
		val   string
		err   error
		sub   string
		calls []string
	}{
		{"bad name", func(*Service, *fakeStore, *fakeLock) {}, "bad", "v", nil, "invalid secret name", nil},
		{"empty value", func(*Service, *fakeStore, *fakeLock) {}, "KEY", "", nil, "empty secret value", nil},
		{"lock", func(_ *Service, _ *fakeStore, l *fakeLock) { l.err = errBoom }, "KEY", "v", errBoom, "", nil},
		{"resolve", func(s *Service, _ *fakeStore, _ *fakeLock) { s.Codebases = fakeCBs{} }, "KEY", "v", nil, "does not exist", nil},
		{"versions", func(_ *Service, st *fakeStore, _ *fakeLock) { st.failList = errBoom }, "KEY", "v", errBoom, "", nil},
		{"create", func(_ *Service, st *fakeStore, _ *fakeLock) { st.failCr = errBoom }, "KEY", "v", errBoom, "", []string{"create"}},
		{"sync", func(_ *Service, st *fakeStore, _ *fakeLock) { st.failSync = errBoom }, "KEY", "v", errBoom, "", []string{"create", "sync:blog"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, st, lk := newSvc()
			tt.setup(s, st, lk)
			err := s.Set(t.Context(), sc, tt.key, []byte(tt.val))
			if tt.err != nil && !errors.Is(err, tt.err) {
				t.Errorf("err = %v, want %v", err, tt.err)
			}
			if tt.sub != "" && (err == nil || !strings.Contains(err.Error(), tt.sub)) {
				t.Errorf("err = %v, want containing %q", err, tt.sub)
			}
			if !reflect.DeepEqual(st.calls, tt.calls) {
				t.Errorf("calls = %v, want %v", st.calls, tt.calls)
			}
		})
	}
}

func TestSetReportsRemoveFailures(t *testing.T) {
	s, st, _ := newSvc()
	st.secrets = []Secret{{ID: "o1", Codebase: "blog", Name: "KEY"}, {ID: "o2", Codebase: "blog", Name: "KEY"}}
	st.failRm = map[string]error{"o1": errBoom}
	err := s.Set(t.Context(), Scope{Codebase: "blog"}, "KEY", []byte("v"))
	if !errors.Is(err, errBoom) {
		t.Fatalf("err = %v", err)
	}
	if got := st.calls[len(st.calls)-1]; got != "remove:o2" {
		t.Errorf("last call %q: removal must continue after a failure", got)
	}
}

func TestRemove(t *testing.T) {
	s, st, lk := newSvc()
	st.secrets = []Secret{
		{ID: "a", Codebase: "blog", Site: "shop", Name: "KEY"},
		{ID: "b", Codebase: "blog", Site: "shop", Name: "KEY"},
		{ID: "c", Codebase: "blog", Site: "", Name: "KEY"},
	}
	if err := s.Remove(t.Context(), Scope{Site: "shop"}, "KEY"); err != nil {
		t.Fatal(err)
	}
	want := []string{"sync:blog", "remove:a", "remove:b"}
	if !reflect.DeepEqual(st.calls, want) {
		t.Errorf("calls = %v, want %v", st.calls, want)
	}
	if !reflect.DeepEqual(st.skips[0], []string{"a", "b"}) {
		t.Errorf("skip = %v", st.skips[0])
	}
	if !lk.unlocked {
		t.Error("lock not released")
	}
}

func TestRemoveErrors(t *testing.T) {
	sc := Scope{Codebase: "blog"}
	tests := []struct {
		name  string
		setup func(*Service, *fakeStore, *fakeLock)
		key   string
		sc    Scope
		err   error
		sub   string
	}{
		{"bad name", func(*Service, *fakeStore, *fakeLock) {}, "x", sc, nil, "invalid secret name"},
		{"lock", func(_ *Service, _ *fakeStore, l *fakeLock) { l.err = errBoom }, "KEY", sc, errBoom, ""},
		{"resolve", func(s *Service, _ *fakeStore, _ *fakeLock) { s.Codebases = fakeCBs{} }, "KEY", sc, nil, "does not exist"},
		{"versions", func(_ *Service, st *fakeStore, _ *fakeLock) { st.failList = errBoom }, "KEY", sc, errBoom, ""},
		{"none in codebase", func(*Service, *fakeStore, *fakeLock) {}, "KEY", sc, nil, "no secret KEY in codebase blog"},
		{"none in site", func(*Service, *fakeStore, *fakeLock) {}, "KEY", Scope{Site: "shop"}, nil, "no secret KEY in site shop"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, st, lk := newSvc()
			tt.setup(s, st, lk)
			err := s.Remove(t.Context(), tt.sc, tt.key)
			if tt.err != nil && !errors.Is(err, tt.err) {
				t.Errorf("err = %v, want %v", err, tt.err)
			}
			if tt.sub != "" && (err == nil || !strings.Contains(err.Error(), tt.sub)) {
				t.Errorf("err = %v, want containing %q", err, tt.sub)
			}
			if len(st.calls) != 0 {
				t.Errorf("calls = %v, want none", st.calls)
			}
		})
	}
}

func TestRemoveSite(t *testing.T) {
	s, st, _ := newSvc()
	st.secrets = []Secret{
		{ID: "a", Codebase: "blog", Site: "shop", Name: "K1"},
		{ID: "b", Codebase: "blog", Site: "", Name: "K2"},
		{ID: "c", Codebase: "blog", Site: "shop", Name: "K3"},
	}
	if err := s.RemoveSite(t.Context(), "blog", "shop"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"sync:blog", "remove:a", "remove:c"}; !reflect.DeepEqual(st.calls, want) {
		t.Errorf("calls = %v, want %v", st.calls, want)
	}
	if !reflect.DeepEqual(st.skips[0], []string{"a", "c"}) {
		t.Errorf("skip = %v", st.skips[0])
	}

	// Nothing of that site: no calls at all.
	st.calls = nil
	if err := s.RemoveSite(t.Context(), "blog", "ghost"); err != nil || len(st.calls) != 0 {
		t.Errorf("err = %v, calls = %v", err, st.calls)
	}

	st.failList = errBoom
	if err := s.RemoveSite(t.Context(), "blog", "shop"); !errors.Is(err, errBoom) {
		t.Errorf("err = %v", err)
	}
}

func TestUnmountSyncFailureKeepsSecrets(t *testing.T) {
	s, st, _ := newSvc()
	st.secrets = []Secret{{ID: "a", Codebase: "blog", Site: "shop", Name: "K"}}
	st.failSync = errBoom
	if err := s.RemoveSite(t.Context(), "blog", "shop"); !errors.Is(err, errBoom) {
		t.Fatalf("err = %v", err)
	}
	if want := []string{"sync:blog"}; !reflect.DeepEqual(st.calls, want) {
		t.Errorf("calls = %v: nothing may be removed while still mounted", st.calls)
	}
}

func TestList(t *testing.T) {
	s, st, _ := newSvc()
	t0 := time.Unix(1000, 0)
	st.secrets = []Secret{
		{ID: "1", Codebase: "b", Site: "", Name: "Z", CreatedAt: t0},
		{ID: "2", Codebase: "b", Site: "", Name: "Z", CreatedAt: t0.Add(time.Hour)},
		{ID: "3", Codebase: "b", Site: "", Name: "Z", CreatedAt: t0.Add(-time.Hour)},
		{ID: "4", Codebase: "b", Site: "s", Name: "A", CreatedAt: t0},
		{ID: "5", Codebase: "b", Site: "", Name: "A", CreatedAt: t0},
		{ID: "6", Codebase: "a", Site: "s", Name: "M", CreatedAt: t0},
	}
	got, err := s.List(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, x := range got {
		ids = append(ids, x.ID)
	}
	// codebase, then site, then name; newest version of Z is 2.
	if want := []string{"6", "5", "2", "4"}; !reflect.DeepEqual(ids, want) {
		t.Errorf("ids = %v, want %v", ids, want)
	}

	st.failList = errBoom
	if _, err := s.List(t.Context(), ""); !errors.Is(err, errBoom) {
		t.Errorf("err = %v", err)
	}
}
