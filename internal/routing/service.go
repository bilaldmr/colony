// Package routing keeps the edge router's routes in step with the registry.
package routing

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/bilaldmr/colony/internal/kernel/errs"
)

type Service struct {
	Codebases Codebases
	Sites     Sites
	Publisher Publisher
}

// Sync publishes the routes of the registry: every domain of every site,
// grouped by codebase. Status is not filtered here; the drop-in only serves
// active sites.
func (s *Service) Sync(ctx context.Context) error {
	ports, err := s.Codebases.Ports(ctx)
	if err != nil {
		return err
	}
	hosts, err := s.Sites.Hosts(ctx)
	if err != nil {
		return err
	}
	routes := make([]Route, 0, len(ports))
	for _, cb := range slices.Sorted(maps.Keys(ports)) {
		rt, err := s.Codebases.Runtime(ctx, cb)
		if errors.Is(err, errs.ErrNotFound) {
			continue // removed since Ports: nothing to route
		}
		if err != nil {
			return err
		}
		routes = append(routes, Route{Codebase: cb, Sites: hosts[cb], Port: ports[cb], Files: "/" + rt.Files + "/"})
	}
	return s.Publisher.Publish(ctx, routes)
}
