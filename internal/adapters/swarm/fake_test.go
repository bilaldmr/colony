package swarm

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	swarmtypes "github.com/moby/moby/api/types/swarm"
	"github.com/moby/moby/client"

	"github.com/bilaldmr/colony/internal/kernel"
)

// stackDB is the stack's database of engine.
func stackDB(engine string) kernel.Database { return kernel.Config{DB: engine}.Database() }

// myDB and pgDB are the stack's database.
var myDB, pgDB = stackDB(kernel.DBMariaDB), stackDB(kernel.DBPostgres)

// call is one request the fake Docker Engine API received.
type call struct {
	Method, Path string
	Query        url.Values
	Body         []byte
	Auth         string // X-Registry-Auth
}

// fakeAPI answers the Docker Engine API from scripted routes, keyed by
// "METHOD /path" without the version prefix; anything else is a 404.
type fakeAPI struct {
	t      *testing.T
	mu     sync.Mutex
	routes map[string]http.HandlerFunc
	calls  []call
}

var versionPrefix = regexp.MustCompile(`^/v[0-9]+\.[0-9]+`)

func newFake(t *testing.T) (*fakeAPI, *Orchestrator) {
	t.Helper()
	f := &fakeAPI{t: t, routes: map[string]http.HandlerFunc{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c, err := client.New(client.WithHost("tcp://" + srv.Listener.Addr().String()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return f, &Orchestrator{
		cli: c, dataDir: "/srv/colony", db: stackDB(kernel.DBMariaDB),
		auth: func(_ context.Context, image string) (string, error) { return "auth:" + image, nil },
	}
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := versionPrefix.ReplaceAllString(r.URL.Path, "")
	if p == "/_ping" {
		w.Header().Set("Api-Version", client.MaxAPIVersion)
		_, _ = io.WriteString(w, "OK")
		return
	}
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	key := r.Method + " " + p
	f.mu.Lock()
	f.calls = append(f.calls, call{Method: r.Method, Path: p, Query: r.URL.Query(), Body: body, Auth: r.Header.Get("X-Registry-Auth")})
	h := f.routes[key]
	f.mu.Unlock()
	if h == nil {
		errH(http.StatusNotFound)(w, r)
		return
	}
	h(w, r)
}

func (f *fakeAPI) on(key string, h http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[key] = h
}

// find returns the calls to METHOD /path.
func (f *fakeAPI) find(key string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if c.Method+" "+c.Path == key {
			out = append(out, c)
		}
	}
	return out
}

// last decodes the body of the last call to key into v.
func (f *fakeAPI) last(key string, v any) call {
	f.t.Helper()
	cs := f.find(key)
	if len(cs) == 0 {
		f.t.Fatalf("no call to %s", key)
	}
	c := cs[len(cs)-1]
	if v != nil {
		if err := json.Unmarshal(c.Body, v); err != nil {
			f.t.Fatalf("%s body: %v", key, err)
		}
	}
	return c
}

func jsonH(v any) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
}

func errH(code int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = io.WriteString(w, `{"message":"fake error `+http.StatusText(code)+`"}`)
	}
}

// seq answers with hs in turn, repeating the last one.
func seq(hs ...http.HandlerFunc) http.HandlerFunc {
	var mu sync.Mutex
	i := 0
	return func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		h := hs[min(i, len(hs)-1)]
		i++
		mu.Unlock()
		h(w, r)
	}
}

// filtersOf decodes the filters query parameter.
func filtersOf(t *testing.T, q url.Values) client.Filters {
	t.Helper()
	f := client.Filters{}
	if s := q.Get("filters"); s != "" {
		if err := json.Unmarshal([]byte(s), &f); err != nil {
			t.Fatalf("filters %q: %v", s, err)
		}
	}
	return f
}

// match applies the name (prefix, like the daemon) and label filters.
func match(f client.Filters, name string, labels map[string]string) bool {
	for n := range f["name"] {
		if !strings.HasPrefix(name, n) {
			return false
		}
	}
	for kv := range f["label"] {
		k, v, _ := strings.Cut(kv, "=")
		if labels[k] != v {
			return false
		}
	}
	return true
}

// secretsH lists items like GET /secrets with its filters.
func secretsH(t *testing.T, items ...swarmtypes.Secret) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		f := filtersOf(t, r.URL.Query())
		out := []swarmtypes.Secret{}
		for _, s := range items {
			if match(f, s.Spec.Name, s.Spec.Labels) {
				out = append(out, s)
			}
		}
		jsonH(out)(w, r)
	}
}

func sec(id, name string) swarmtypes.Secret {
	return swarmtypes.Secret{ID: id, Spec: swarmtypes.SecretSpec{Annotations: swarmtypes.Annotations{Name: name}}}
}

func appSec(id, codebase, site, name string, created time.Time) swarmtypes.Secret {
	s := sec(id, appPrefix+id)
	s.Spec.Labels = map[string]string{labelKind: kindApp, labelCodebase: codebase, labelSite: site, labelSecret: name}
	s.CreatedAt = created
	return s
}

func service(id string, spec swarmtypes.ServiceSpec, version uint64) swarmtypes.Service {
	s := swarmtypes.Service{ID: id, Spec: spec}
	s.Version.Index = version
	return s
}

func updating(st swarmtypes.UpdateState) http.HandlerFunc {
	return jsonH(swarmtypes.Service{ID: "x", UpdateStatus: &swarmtypes.UpdateStatus{State: st, Message: "msg"}})
}

// logFrame is one frame of a multiplexed (stdcopy) log stream.
func logFrame(stream byte, s string) []byte {
	h := make([]byte, 8, 8+len(s))
	h[0] = stream
	binary.BigEndian.PutUint32(h[4:], uint32(len(s)))
	return append(h, s...)
}

// fastPolls shrinks waitTimeout and pollInterval for the test.
func fastPolls(t *testing.T, timeout time.Duration) {
	t.Helper()
	wt, pi := waitTimeout, pollInterval
	waitTimeout, pollInterval = timeout, time.Millisecond
	t.Cleanup(func() { waitTimeout, pollInterval = wt, pi })
}
