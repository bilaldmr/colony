// Package dockerauth finds registry credentials for an image the way
// `docker service create --with-registry-auth` does: from root's Docker CLI
// config (credHelpers, credsStore, auths). A credential helper is asked on
// every call, so short-lived tokens are always fresh:
// docker-credential-ecr-login (ECR, with the instance role),
// docker-credential-gcr (Artifact Registry), docker-credential-acr-env (ACR).
package dockerauth

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/moby/moby/api/types/registry"
)

// dockerHub is the key Docker uses for Docker Hub in its config and helpers.
const dockerHub = "https://index.docker.io/v1/"

type config struct {
	Auths       map[string]struct{ Auth, IdentityToken string } `json:"auths"`
	CredsStore  string                                          `json:"credsStore"`
	CredHelpers map[string]string                               `json:"credHelpers"`
}

// Header returns the X-Registry-Auth value for image, or "" when the config
// has no credentials for its registry (a public image).
func Header(ctx context.Context, image string) (string, error) {
	host := registryHost(image)
	cfg, err := load()
	if err != nil {
		return "", err
	}
	auth, err := lookup(ctx, cfg, host)
	if err != nil || auth == nil {
		return "", err
	}
	auth.ServerAddress = host
	b, _ := json.Marshal(auth) //nolint:gosec // the header carries the credential; a struct of strings cannot fail to marshal
	return base64.URLEncoding.EncodeToString(b), nil
}

// registryHost is the registry part of an image reference, as Docker reads it.
func registryHost(image string) string {
	h, _, ok := strings.Cut(image, "/")
	if !ok || !strings.ContainsAny(h, ".:") && h != "localhost" {
		return dockerHub
	}
	return h
}

func load() (config, error) {
	dir := os.Getenv("DOCKER_CONFIG")
	if dir == "" {
		home, _ := os.UserHomeDir() // "" (cwd) when unknown: then no config
		dir = filepath.Join(home, ".docker")
	}
	var cfg config
	b, err := os.ReadFile(filepath.Join(dir, "config.json")) //nolint:gosec // root's own DOCKER_CONFIG, as the docker CLI reads it
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &cfg)
	}
	if err != nil {
		return cfg, errors.New("docker config: " + err.Error())
	}
	return cfg, nil
}

// normalize reduces a config key ("https://ghcr.io/v2/") to its host.
func normalize(key string) string {
	if key == dockerHub {
		return key
	}
	key = strings.TrimPrefix(strings.TrimPrefix(key, "https://"), "http://")
	h, _, _ := strings.Cut(key, "/")
	if h == "index.docker.io" || h == "docker.io" || h == "registry-1.docker.io" {
		return dockerHub
	}
	return h
}

func lookup(ctx context.Context, cfg config, host string) (*registry.AuthConfig, error) {
	if h := cfg.CredHelpers[host]; h != "" {
		return helper(ctx, h, host)
	}
	if cfg.CredsStore != "" {
		if a, err := helper(ctx, cfg.CredsStore, host); a != nil || err != nil {
			return a, err
		}
	}
	for key, a := range cfg.Auths {
		if normalize(key) != host {
			continue
		}
		if a.IdentityToken != "" {
			return &registry.AuthConfig{IdentityToken: a.IdentityToken}, nil
		}
		raw, err := base64.StdEncoding.DecodeString(a.Auth)
		user, pass, ok := strings.Cut(string(raw), ":")
		if err != nil || !ok {
			return nil, errors.New("docker config: invalid auth for " + key)
		}
		return &registry.AuthConfig{Username: user, Password: pass}, nil
	}
	return nil, nil
}

// helper runs docker-credential-<name> get. "credentials not found" is no
// credentials, not an error.
func helper(ctx context.Context, name, host string) (*registry.AuthConfig, error) {
	cmd := exec.CommandContext(ctx, "docker-credential-"+name, "get")
	cmd.Stdin = strings.NewReader(host)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(string(out) + " " + stderr.String())
		if strings.Contains(msg, "credentials not found") {
			return nil, nil
		}
		return nil, errors.New("docker-credential-" + name + " for " + host + ": " + strings.TrimSpace(err.Error()+" "+msg))
	}
	var c struct{ Username, Secret string }
	if err := json.Unmarshal(out, &c); err != nil {
		return nil, errors.New("docker-credential-" + name + " for " + host + ": " + err.Error())
	}
	if c.Username == "<token>" {
		return &registry.AuthConfig{IdentityToken: c.Secret}, nil
	}
	return &registry.AuthConfig{Username: c.Username, Password: c.Secret}, nil
}
