package dockerauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/registry"
)

// setup writes config.json (if not "") and helper scripts into fresh
// directories on DOCKER_CONFIG and PATH.
func setup(t *testing.T, cfg string, helpers map[string]string) {
	t.Helper()
	dir, bin := t.TempDir(), t.TempDir()
	if cfg != "" {
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, script := range helpers {
		if err := os.WriteFile(filepath.Join(bin, "docker-credential-"+name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("DOCKER_CONFIG", dir)
	t.Setenv("PATH", bin+":/usr/bin:/bin")
}

func decode(t *testing.T, h string) registry.AuthConfig {
	t.Helper()
	var a registry.AuthConfig
	b, err := base64.URLEncoding.DecodeString(h)
	if err != nil || json.Unmarshal(b, &a) != nil {
		t.Fatalf("bad header %q: %v", h, err)
	}
	return a
}

func TestRegistryHost(t *testing.T) {
	for img, want := range map[string]string{
		"drupal:11":        dockerHub,
		"acme/drupal:1":    dockerHub,
		"localhost/x":      "localhost",
		"localhost:5000/x": "localhost:5000",
		"123.dkr.ecr.eu-west-1.amazonaws.com/site:3": "123.dkr.ecr.eu-west-1.amazonaws.com",
		"europe-docker.pkg.dev/p/r/img@sha256:ab":    "europe-docker.pkg.dev",
	} {
		if got := registryHost(img); got != want {
			t.Errorf("%s: %s, want %s", img, got, want)
		}
	}
}

func TestHelper(t *testing.T) {
	// The helper reads the host on stdin; ECR's answers with a user and a token.
	setup(t, `{"credHelpers": {"123.dkr.ecr.eu-west-1.amazonaws.com": "ecr-login"}, "credsStore": "broken"}`, map[string]string{
		"ecr-login": `read h; echo "{\"ServerURL\":\"$h\",\"Username\":\"AWS\",\"Secret\":\"tok-$h\"}"`,
	})
	h, err := Header(t.Context(), "123.dkr.ecr.eu-west-1.amazonaws.com/site:3")
	if err != nil {
		t.Fatal(err)
	}
	a := decode(t, h)
	if a.Username != "AWS" || a.Password != "tok-123.dkr.ecr.eu-west-1.amazonaws.com" || a.ServerAddress != "123.dkr.ecr.eu-west-1.amazonaws.com" {
		t.Errorf("auth %+v", a)
	}
}

func TestStoreAndIdentityToken(t *testing.T) {
	setup(t, `{"credsStore": "store"}`, map[string]string{
		"store": `read h; [ "$h" = "` + dockerHub + `" ] || { echo "credentials not found in native keychain"; exit 1; }
echo '{"Username":"<token>","Secret":"refresh"}'`,
	})
	h, err := Header(t.Context(), "acme/drupal:1")
	if err != nil || decode(t, h).IdentityToken != "refresh" {
		t.Errorf("hub: %q %v", h, err)
	}
	// Not in the store: anonymous.
	if h, err := Header(t.Context(), "ghcr.io/acme/x"); h != "" || err != nil {
		t.Errorf("not found: %q %v", h, err)
	}
}

func TestAuths(t *testing.T) {
	basic := base64.StdEncoding.EncodeToString([]byte("bob:s3cr:et"))
	setup(t, `{"auths": {
		"https://index.docker.io/v1/": {"auth": "`+basic+`"},
		"https://ghcr.io/v2/": {"identitytoken": "idt"},
		"registry.example.com": {"auth": "`+basic+`"},
		"docker.io": {"auth": "`+basic+`"},
		"bad.example.com": {"auth": "!!"},
		"nocolon.example.com": {"auth": "`+base64.StdEncoding.EncodeToString([]byte("x"))+`"}
	}}`, nil)
	ctx := t.Context()
	if a := must(t, ctx, "drupal"); a.Username != "bob" || a.Password != "s3cr:et" || a.ServerAddress != dockerHub {
		t.Errorf("hub: %+v", a)
	}
	if a := must(t, ctx, "ghcr.io/acme/x"); a.IdentityToken != "idt" {
		t.Errorf("ghcr: %+v", a)
	}
	if a := must(t, ctx, "registry.example.com/x"); a.Username != "bob" {
		t.Errorf("plain key: %+v", a)
	}
	for _, img := range []string{"bad.example.com/x", "nocolon.example.com/x"} {
		if _, err := Header(ctx, img); err == nil || !strings.Contains(err.Error(), "invalid auth") {
			t.Errorf("%s: %v", img, err)
		}
	}
	if h, err := Header(ctx, "quay.io/x"); h != "" || err != nil {
		t.Errorf("unknown registry: %q %v", h, err)
	}
}

func must(t *testing.T, ctx context.Context, img string) registry.AuthConfig {
	t.Helper()
	h, err := Header(ctx, img)
	if err != nil {
		t.Fatal(err)
	}
	return decode(t, h)
}

func TestNoConfig(t *testing.T) {
	setup(t, "", nil)
	if h, err := Header(t.Context(), "drupal"); h != "" || err != nil {
		t.Errorf("no config: %q %v", h, err)
	}
	// Without DOCKER_CONFIG, ~/.docker is read.
	t.Setenv("DOCKER_CONFIG", "")
	t.Setenv("HOME", t.TempDir())
	if h, err := Header(t.Context(), "drupal"); h != "" || err != nil {
		t.Errorf("no home config: %q %v", h, err)
	}
}

func TestErrors(t *testing.T) {
	ctx := t.Context()
	setup(t, `{`, nil)
	if _, err := Header(ctx, "drupal"); err == nil || !strings.HasPrefix(err.Error(), "docker config:") {
		t.Errorf("bad json: %v", err)
	}
	setup(t, `{"credHelpers": {"a.io": "fails", "b.io": "garbage", "c.io": "missing"}}`, map[string]string{
		"fails":   `echo "no instance role" >&2; exit 1`,
		"garbage": `echo nope`,
	})
	for img, want := range map[string]string{
		"a.io/x": "no instance role",
		"b.io/x": "invalid character",
		"c.io/x": "docker-credential-missing for c.io",
	} {
		if _, err := Header(ctx, img); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", img, err, want)
		}
	}
	// A config that is a directory cannot be read.
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "config.json"), 0o700)
	t.Setenv("DOCKER_CONFIG", dir)
	if _, err := Header(ctx, "drupal"); err == nil {
		t.Error("unreadable config: want error")
	}
}
