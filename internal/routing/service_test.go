package routing

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

type fakeCB struct {
	ports   map[string]int
	err     error
	runtime map[string]string // by codebase; "" is drupal
	rtErr   error
}

func (f fakeCB) Ports(context.Context) (map[string]int, error) { return f.ports, f.err }
func (f fakeCB) Runtime(_ context.Context, name string) (kernel.Runtime, error) {
	if name == "gone" {
		return kernel.Runtime{}, errs.Wrap("codebase gone", errs.ErrNotFound)
	}
	if f.rtErr != nil {
		return kernel.Runtime{}, f.rtErr
	}
	return kernel.RuntimeNamed(f.runtime[name])
}

type fakeSites struct {
	hosts map[string]map[string][]string
	err   error
}

func (f fakeSites) Hosts(context.Context) (map[string]map[string][]string, error) {
	return f.hosts, f.err
}

type fakeFile struct {
	routes []Route
	calls  int
	err    error
}

func (f *fakeFile) Publish(_ context.Context, r []Route) error { f.calls++; f.routes = r; return f.err }

func TestSync(t *testing.T) {
	f := &fakeFile{}
	s := &Service{
		Codebases: fakeCB{ports: map[string]int{"zeta": 8080, "alpha": 80, "empty": 81, "gone": 82}, runtime: map[string]string{"zeta": "wordpress"}},
		Sites: fakeSites{hosts: map[string]map[string][]string{
			"alpha": {"a": {"a.org"}, "b": {"b.org"}}, "zeta": {"z": {"z.org"}}, "orphan": {"o": {"o.org"}},
		}},
		Publisher: f,
	}
	if err := s.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []Route{
		{Codebase: "alpha", Sites: map[string][]string{"a": {"a.org"}, "b": {"b.org"}}, Port: 80, Files: "/sites/default/files/"},
		{Codebase: "empty", Port: 81, Files: "/sites/default/files/"},
		{Codebase: "zeta", Sites: map[string][]string{"z": {"z.org"}}, Port: 8080, Files: "/wp-content/uploads/"},
	}
	if !reflect.DeepEqual(f.routes, want) {
		t.Errorf("got %+v want %+v", f.routes, want)
	}
}

func TestSyncNoCodebasesWritesEmpty(t *testing.T) {
	f := &fakeFile{}
	s := &Service{Codebases: fakeCB{}, Sites: fakeSites{}, Publisher: f}
	if err := s.Sync(t.Context()); err != nil || f.calls != 1 || len(f.routes) != 0 {
		t.Errorf("err=%v calls=%d routes=%v", err, f.calls, f.routes)
	}
}

func TestSyncErrors(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name string
		s    Service
		file *fakeFile
	}{
		{"ports", Service{Codebases: fakeCB{err: boom}, Sites: fakeSites{}}, &fakeFile{}},
		{"hosts", Service{Codebases: fakeCB{}, Sites: fakeSites{err: boom}}, &fakeFile{}},
		{"runtime", Service{Codebases: fakeCB{ports: map[string]int{"a": 80}, rtErr: boom}, Sites: fakeSites{}}, &fakeFile{}},
		{"write", Service{Codebases: fakeCB{}, Sites: fakeSites{}}, &fakeFile{err: boom}},
	}
	for _, tc := range tests {
		tc.s.Publisher = tc.file
		if err := tc.s.Sync(t.Context()); !errors.Is(err, boom) {
			t.Errorf("%s: got %v", tc.name, err)
		}
		if tc.name != "write" && tc.file.calls != 0 {
			t.Errorf("%s: file written despite error", tc.name)
		}
	}
}
