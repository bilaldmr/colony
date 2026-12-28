package deploy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

type fakeLock struct {
	err      error
	unlocked bool
}

func (l *fakeLock) Lock(context.Context) (func(), error) {
	return func() { l.unlocked = true }, l.err
}

type fakeCodebases struct {
	exists            bool
	existsErr, setErr error
	image             string
	runtime           string
}

func (f *fakeCodebases) Runtime(context.Context, string) (kernel.Runtime, error) {
	if !f.exists && f.existsErr == nil {
		return kernel.Runtime{}, errs.Wrap("codebase cb", errs.ErrNotFound)
	}
	if f.existsErr != nil {
		return kernel.Runtime{}, errs.Wrap("codebase cb", f.existsErr)
	}
	return kernel.RuntimeNamed(f.runtime)
}

func (f *fakeCodebases) SetImage(_ context.Context, _, image string) error {
	f.image = image
	return f.setErr
}

type fakeImages struct {
	updErr, cronErr error
	calls           []string
}

func (f *fakeImages) UpdateImage(_ context.Context, cb, image string) error {
	f.calls = append(f.calls, "update "+cb+" "+image)
	return f.updErr
}

func (f *fakeImages) UpdateCronImage(_ context.Context, cb, image string) error {
	f.calls = append(f.calls, "cron "+cb+" "+image)
	return f.cronErr
}

type drushCall struct {
	site   string
	args   string
	ctxErr error
}

type fakeSites struct {
	activeErr error
	sites     []string
	// result per "site args"; default exit 0
	exits map[string]int
	errs  map[string]error
	// hook runs on each call, before returning
	hook func(site, args string)

	mu    sync.Mutex
	calls []drushCall
}

func (f *fakeSites) Active(context.Context, string) ([]string, error) { return f.sites, f.activeErr }

func (f *fakeSites) Exec(ctx context.Context, site, _ string, args []string, out io.Writer) (int, error) {
	a := strings.Join(args, " ")
	f.mu.Lock()
	f.calls = append(f.calls, drushCall{site, a, ctx.Err()})
	f.mu.Unlock()
	io.WriteString(out, "out:"+site+":"+args[0]+"\n")
	if f.hook != nil {
		f.hook(site, a)
	}
	return f.exits[site+" "+a], f.errs[site+" "+a]
}

func (f *fakeSites) forSite(site string) []string {
	var r []string
	for _, c := range f.calls {
		if c.site == site {
			r = append(r, c.args)
		}
	}
	return r
}

type rig struct {
	svc *Service
	lk  *fakeLock
	cb  *fakeCodebases
	im  *fakeImages
	st  *fakeSites
}

func newRig(sites ...string) *rig {
	r := &rig{lk: &fakeLock{}, cb: &fakeCodebases{exists: true}, im: &fakeImages{}, st: &fakeSites{sites: sites}}
	r.svc = &Service{Codebases: r.cb, Images: r.im, Sites: r.st, Lock: r.lk}
	return r
}

const (
	on   = "state:set system.maintenance_mode 1 --input-format=integer"
	off  = "state:set system.maintenance_mode 0 --input-format=integer"
	dep  = "deploy -y"
	updb = "updatedb -y"
	crb  = "cache:rebuild"
)

func TestDeployWordPress(t *testing.T) {
	r := newRig("a")
	r.cb.runtime = kernel.RuntimeWordPress
	if _, err := r.svc.Deploy(t.Context(), "cb", Opts{Image: "i", SkipConfig: true}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := r.st.forSite("a"); !reflect.DeepEqual(got, []string{"core update-db", "cache flush"}) {
		t.Errorf("steps %v", got)
	}
	_, err := r.svc.Deploy(t.Context(), "cb", Opts{Image: "i", Maintenance: true}, io.Discard)
	if err == nil || err.Error() != "--maintenance: colony cannot switch wordpress to maintenance mode" || len(r.im.calls) != 2 {
		t.Errorf("maintenance: %v %v", err, r.im.calls)
	}
}

func TestDeployHappy(t *testing.T) {
	r := newRig("a", "b", "c")
	var out bytes.Buffer
	res, err := r.svc.Deploy(t.Context(), "cb", Opts{Image: "img:2", Batch: 2}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Deployed, []string{"a", "b", "c"}) || len(res.Failed) != 0 {
		t.Errorf("res %+v", res)
	}
	if !reflect.DeepEqual(r.im.calls, []string{"update cb img:2", "cron cb img:2"}) || r.cb.image != "img:2" {
		t.Errorf("images %v, recorded %q", r.im.calls, r.cb.image)
	}
	for _, s := range []string{"a", "b", "c"} {
		if got := r.st.forSite(s); !reflect.DeepEqual(got, []string{dep}) {
			t.Errorf("%s: %v", s, got)
		}
	}
	want := "==> a\nout:a:deploy\n==> b\nout:b:deploy\n==> c\nout:c:deploy\n"
	if out.String() != want {
		t.Errorf("out %q", out.String())
	}
	if !r.lk.unlocked {
		t.Error("lock not released")
	}
}

func TestDeployDefaultBatchAndNoSites(t *testing.T) {
	r := newRig()
	res, err := r.svc.Deploy(t.Context(), "cb", Opts{Image: "i"}, io.Discard)
	if err != nil || len(res.Deployed) != 0 || len(r.st.calls) != 0 {
		t.Errorf("res %+v err %v", res, err)
	}
	// five sites, default batch 4: second batch starts only after first completes
	r = newRig("1", "2", "3", "4", "5")
	var mu sync.Mutex
	done := map[string]bool{}
	var early bool
	r.st.hook = func(site, _ string) {
		mu.Lock()
		defer mu.Unlock()
		if site == "5" && len(done) < 4 {
			early = true
		}
		done[site] = true
	}
	if _, err := r.svc.Deploy(t.Context(), "cb", Opts{Image: "i", Batch: -1}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if early {
		t.Error("site 5 ran before the first batch of 4 finished")
	}
}

func TestDeployModes(t *testing.T) {
	tests := []struct {
		name string
		o    Opts
		want []string
	}{
		{"maintenance", Opts{Maintenance: true}, []string{on, dep, off}},
		{"skip config", Opts{SkipConfig: true}, []string{updb, crb}},
		{"both", Opts{Maintenance: true, SkipConfig: true}, []string{on, updb, crb, off}},
	}
	for _, tc := range tests {
		r := newRig("a")
		tc.o.Image = "i"
		if _, err := r.svc.Deploy(t.Context(), "cb", tc.o, io.Discard); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := r.st.forSite("a"); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v want %v", tc.name, got, tc.want)
		}
	}
}

func TestDeploySiteFailures(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name    string
		o       Opts
		exits   map[string]int
		errs    map[string]error
		calls   []string
		message string
	}{
		{"deploy exit", Opts{}, map[string]int{"a " + dep: 2}, nil, []string{dep}, "drush deploy exited with status 2"},
		{"deploy err", Opts{}, nil, map[string]error{"a " + dep: boom}, []string{dep}, "boom"},
		{"updb fails", Opts{SkipConfig: true}, map[string]int{"a " + updb: 1}, nil, []string{updb}, "drush updatedb exited with status 1"},
		{"cache fails", Opts{SkipConfig: true}, map[string]int{"a " + crb: 1}, nil, []string{updb, crb}, "drush cache:rebuild exited with status 1"},
		{"maint on fails still turns off", Opts{Maintenance: true}, map[string]int{"a " + on: 1}, nil, []string{on, off}, "drush state:set exited with status 1"},
		{"deploy fails still turns off", Opts{Maintenance: true}, nil, map[string]error{"a " + dep: boom}, []string{on, dep, off}, "boom"},
		{"maint off fails", Opts{Maintenance: true}, map[string]int{"a " + off: 3}, nil, []string{on, dep, off}, "drush state:set exited with status 3"},
		{"deploy error wins over off error", Opts{Maintenance: true}, map[string]int{"a " + off: 3}, map[string]error{"a " + dep: boom}, []string{on, dep, off}, "boom"},
	}
	for _, tc := range tests {
		r := newRig("a", "b")
		r.st.exits, r.st.errs = tc.exits, tc.errs
		tc.o.Image = "i"
		var out bytes.Buffer
		res, err := r.svc.Deploy(t.Context(), "cb", tc.o, &out)
		if err == nil || err.Error() != "deploy failed on: a" {
			t.Errorf("%s: err %v", tc.name, err)
		}
		if !reflect.DeepEqual(res.Failed, []string{"a"}) || !reflect.DeepEqual(res.Deployed, []string{"b"}) {
			t.Errorf("%s: res %+v", tc.name, res)
		}
		if got := r.st.forSite("a"); !reflect.DeepEqual(got, tc.calls) {
			t.Errorf("%s: calls %v want %v", tc.name, got, tc.calls)
		}
		if !strings.Contains(out.String(), "==> a\n") || !strings.Contains(out.String(), "FAILED: "+tc.message+"\n") {
			t.Errorf("%s: out %q", tc.name, out.String())
		}
	}
}

func TestDeployMultipleFailuresListed(t *testing.T) {
	r := newRig("a", "b", "c")
	r.st.exits = map[string]int{"a " + dep: 1, "c " + dep: 1}
	_, err := r.svc.Deploy(t.Context(), "cb", Opts{Image: "i"}, io.Discard)
	if err == nil || err.Error() != "deploy failed on: a, c" {
		t.Errorf("err %v", err)
	}
}

func TestDeployMaintenanceOffSurvivesCancel(t *testing.T) {
	r := newRig("a")
	ctx, cancel := context.WithCancel(t.Context())
	r.st.hook = func(_, args string) {
		if args == dep {
			cancel()
		}
	}
	_, err := r.svc.Deploy(ctx, "cb", Opts{Image: "i", Maintenance: true}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	c := r.st.calls
	if len(c) != 3 || c[2].args != off || c[2].ctxErr != nil {
		t.Errorf("maintenance off must run on an uncancelled ctx: %+v", c)
	}
}

func TestDeployCancelledBetweenBatches(t *testing.T) {
	r := newRig("a", "b", "c")
	ctx, cancel := context.WithCancel(t.Context())
	r.st.hook = func(string, string) { cancel() }
	var out bytes.Buffer
	res, err := r.svc.Deploy(ctx, "cb", Opts{Image: "i", Batch: 1}, &out)
	if err == nil || err.Error() != "deploy failed on: b, c" {
		t.Errorf("err %v", err)
	}
	if !reflect.DeepEqual(res.Deployed, []string{"a"}) || !reflect.DeepEqual(res.Failed, []string{"b", "c"}) {
		t.Errorf("res %+v", res)
	}
	if len(r.st.calls) != 1 {
		t.Errorf("calls after cancel: %+v", r.st.calls)
	}
	if !strings.Contains(out.String(), "==> b\nFAILED: context canceled\n==> c\nFAILED: context canceled\n") {
		t.Errorf("out %q", out.String())
	}
}

func TestDeployPreflightErrors(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name  string
		setup func(*rig)
		check func(*testing.T, *rig, error)
	}{
		{"lock", func(r *rig) { r.lk.err = boom }, func(t *testing.T, r *rig, err error) {
			if !errors.Is(err, boom) || len(r.im.calls) != 0 {
				t.Errorf("err %v", err)
			}
		}},
		{"exists err", func(r *rig) { r.cb.existsErr = boom }, func(t *testing.T, r *rig, err error) {
			if !errors.Is(err, boom) || !strings.HasPrefix(err.Error(), "codebase cb: ") || len(r.im.calls) != 0 {
				t.Errorf("err %v", err)
			}
		}},
		{"missing", func(r *rig) { r.cb.exists = false }, func(t *testing.T, r *rig, err error) {
			if !errors.Is(err, errs.ErrNotFound) || len(r.im.calls) != 0 {
				t.Errorf("err %v", err)
			}
		}},
		{"update image", func(r *rig) { r.im.updErr = boom }, func(t *testing.T, r *rig, err error) {
			if !errors.Is(err, boom) || r.cb.image != "" || len(r.im.calls) != 1 {
				t.Errorf("err %v image %q calls %v", err, r.cb.image, r.im.calls)
			}
		}},
		{"set image", func(r *rig) { r.cb.setErr = boom }, func(t *testing.T, r *rig, err error) {
			if !errors.Is(err, boom) || len(r.im.calls) != 1 {
				t.Errorf("err %v calls %v", err, r.im.calls)
			}
		}},
		{"cron image", func(r *rig) { r.im.cronErr = boom }, func(t *testing.T, r *rig, err error) {
			if !errors.Is(err, boom) || !strings.HasPrefix(err.Error(), "cron: ") || len(r.st.calls) != 0 {
				t.Errorf("err %v", err)
			}
		}},
		{"active", func(r *rig) { r.st.activeErr = boom }, func(t *testing.T, r *rig, err error) {
			if !errors.Is(err, boom) || r.cb.image != "i" {
				t.Errorf("err %v", err)
			}
		}},
	}
	for _, tc := range tests {
		r := newRig("a")
		tc.setup(r)
		_, err := r.svc.Deploy(t.Context(), "cb", Opts{Image: "i"}, io.Discard)
		tc.check(t, r, err)
		if tc.name != "lock" && !r.lk.unlocked {
			t.Errorf("%s: lock not released", tc.name)
		}
	}
}
