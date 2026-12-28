package routing

import (
	"context"

	"github.com/bilaldmr/colony/internal/kernel"
)

// Route maps a codebase to the sites its service serves, each with its hosts.
type Route struct {
	Codebase string
	Sites    map[string][]string // site -> hosts
	Port     int
	Files    string // the public files URL prefix, /<kernel.Runtime.Files>/
}

// Codebases reports every codebase with its HTTP port and runtime. Satisfied by codebase.Service.
type Codebases interface {
	Ports(ctx context.Context) (map[string]int, error)
	Runtime(ctx context.Context, name string) (kernel.Runtime, error)
}

// Sites reports every domain host, grouped by codebase and site. Satisfied by site.Service.
type Sites interface {
	Hosts(ctx context.Context) (map[string]map[string][]string, error)
}

// Publisher makes the edge router serve routes, replacing what it served
// before. Satisfied by adapters/traefik (a file provider's config); an
// Ingress or Gateway API adapter would apply objects instead.
type Publisher interface {
	Publish(ctx context.Context, routes []Route) error
}
