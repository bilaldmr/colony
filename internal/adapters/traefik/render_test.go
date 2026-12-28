package traefik

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/bilaldmr/colony/internal/routing"
)

func TestRender(t *testing.T) {
	b, err := Render([]routing.Route{
		{Codebase: "shop", Sites: map[string][]string{"main": {"b.example", "a.example"}, "outlet": {"o.example"}}, Port: 8080, Files: "/sites/default/files/"},
		{Codebase: "wp", Sites: map[string][]string{"blog": {"w.example"}}, Port: 80, Files: "/wp-content/uploads/"},
		{Codebase: "idle", Port: 80},                                       // no sites: omitted
		{Codebase: "bare", Sites: map[string][]string{"x": nil}, Port: 80}, // a site without hosts: no codebase router
	}, "le")
	if err != nil {
		t.Fatal(err)
	}
	type router struct {
		Rule        string
		Priority    int
		EntryPoints []string `yaml:"entryPoints"`
		Middlewares []string
		Service     string
		TLS         map[string]string
	}
	var got struct {
		HTTP struct {
			Routers  map[string]router
			Services map[string]struct {
				LoadBalancer struct {
					Servers []struct{ URL string }
				} `yaml:"loadBalancer"`
			}
			Middlewares map[string]struct {
				ReplacePathRegex struct{ Regex, Replacement string } `yaml:"replacePathRegex"`
			}
		}
	}
	if err := yaml.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	tls := map[string]string{"certResolver": "le"}
	web := []string{"websecure"}
	want := map[string]router{
		"cb-shop": {
			Rule: "Host(`a.example`) || Host(`b.example`) || Host(`o.example`)", Priority: 1,
			EntryPoints: web, Service: "cb-shop", TLS: tls,
		},
		"files-main": {
			Rule: "(Host(`a.example`) || Host(`b.example`)) && PathPrefix(`/sites/default/files/`)", Priority: 2,
			EntryPoints: web, Middlewares: []string{"files-main"}, Service: "cb-shop", TLS: tls,
		},
		"files-outlet": {
			Rule: "(Host(`o.example`)) && PathPrefix(`/sites/default/files/`)", Priority: 2,
			EntryPoints: web, Middlewares: []string{"files-outlet"}, Service: "cb-shop", TLS: tls,
		},
		"cb-wp": {Rule: "Host(`w.example`)", Priority: 1, EntryPoints: web, Service: "cb-wp", TLS: tls},
		"files-blog": {
			Rule: "(Host(`w.example`)) && PathPrefix(`/wp-content/uploads/`)", Priority: 2,
			EntryPoints: web, Middlewares: []string{"files-blog"}, Service: "cb-wp", TLS: tls,
		},
	}
	if !reflect.DeepEqual(got.HTTP.Routers, want) {
		t.Errorf("routers:\n got %+v\nwant %+v", got.HTTP.Routers, want)
	}
	m := got.HTTP.Middlewares["files-outlet"].ReplacePathRegex
	if m.Regex != "^/sites/default/files/(.*)" || m.Replacement != "/sites/default/files/outlet/$1" {
		t.Errorf("middleware: %+v", m)
	}
	if m := got.HTTP.Middlewares["files-blog"].ReplacePathRegex; m.Regex != "^/wp-content/uploads/(.*)" || m.Replacement != "/wp-content/uploads/blog/$1" {
		t.Errorf("wp middleware: %+v", m)
	}
	s := got.HTTP.Services["cb-shop"].LoadBalancer.Servers
	if len(s) != 1 || s[0].URL != "http://colony-cb-shop:8080" || len(got.HTTP.Services) != 2 {
		t.Errorf("services: %+v", got.HTTP.Services)
	}
	if !strings.HasPrefix(string(b), "http:\n  middlewares:") {
		t.Errorf("want 2-space indent:\n%s", b)
	}
}

func TestRenderEmpty(t *testing.T) {
	b, err := Render(nil, Resolver)
	if err != nil || string(b) != "{}\n" {
		t.Errorf("got %q, %v", b, err)
	}
}

func TestRenderRejectsBacktick(t *testing.T) {
	_, err := Render([]routing.Route{{Codebase: "x", Sites: map[string][]string{"s": {"a`) || Host(`evil"}}}}, Resolver)
	if err == nil || !strings.Contains(err.Error(), "backtick") {
		t.Errorf("got %v", err)
	}
}

func TestFileWrite(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "colony.yml")
	if err := os.WriteFile(p, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := File{Path: p}
	if err := f.Publish(t.Context(), []routing.Route{{Codebase: "a", Sites: map[string][]string{"a": {"a.example"}}, Port: 80}}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil || !strings.Contains(string(b), "certResolver: le") {
		t.Errorf("got %q, %v", b, err)
	}
	fi, _ := os.Stat(p)
	if fi.Mode().Perm() != 0o644 {
		t.Errorf("mode %v", fi.Mode())
	}
	if err := f.Publish(t.Context(), []routing.Route{{Codebase: "a", Sites: map[string][]string{"a": {"`"}}}}); err == nil {
		t.Error("render error not returned")
	}
	assertOnly(t, dir, "colony.yml")
}

func TestWriteAtomicErrors(t *testing.T) {
	dir := t.TempDir()
	if err := WriteAtomic(filepath.Join(dir, "missing", "colony.yml"), nil); err == nil {
		t.Error("missing dir: want error")
	}
	// Renaming a file over a non-empty directory fails: the temp file must go.
	target := filepath.Join(dir, "colony.yml")
	if err := os.MkdirAll(filepath.Join(target, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteAtomic(target, []byte("x")); err == nil {
		t.Error("rename over directory: want error")
	}
	assertOnly(t, dir, "colony.yml")
}

func assertOnly(t *testing.T, dir, name string) {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil || len(es) != 1 || es[0].Name() != name {
		t.Errorf("dir holds %v (%v), want only %s", es, err, name)
	}
}
