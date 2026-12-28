package site

import (
	"context"
	"errors"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

// Domains returns the domains of site ("" = every site), in host order.
func (s *Service) Domains(ctx context.Context, site string) ([]Domain, error) {
	return s.Repo.ListDomains(ctx, site)
}

// AddDomain attaches host to site. A host owned by any site is refused.
func (s *Service) AddDomain(ctx context.Context, site, host string) error {
	h, err := kernel.NormalizeHost(host)
	if err != nil {
		return err
	}
	unlock, err := s.Lock.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := s.Repo.GetSite(ctx, site); err != nil {
		return errs.Wrap("site "+site, err)
	}
	if err := s.Repo.AddDomain(ctx, Domain{Host: h, Site: site}); err != nil {
		return err
	}
	return s.Routes.Sync(ctx)
}

// RemoveDomain detaches a non-primary host.
func (s *Service) RemoveDomain(ctx context.Context, host string) error {
	return s.changeDomain(ctx, host, "remove", func(h string) error {
		return errs.Wrap("domain "+h, s.Repo.RemoveDomain(ctx, h))
	})
}

// MoveDomain points a non-primary host at another site in one step: the
// blue/green switch to a clone (restore --as). File URLs are the same on
// every site, so the content keeps working.
func (s *Service) MoveDomain(ctx context.Context, host, site string) error {
	return s.changeDomain(ctx, host, "move", func(h string) error {
		if _, err := s.Repo.GetSite(ctx, site); err != nil {
			return errs.Wrap("site "+site, err)
		}
		if err := s.Repo.MoveDomain(ctx, h, site); err != nil {
			return errs.Wrap("domain "+h, err)
		}
		return nil
	})
}

// changeDomain runs change on a non-primary host under the lock, then syncs routes.
func (s *Service) changeDomain(ctx context.Context, host, verb string, change func(h string) error) error {
	h, err := kernel.NormalizeHost(host)
	if err != nil {
		return err
	}
	unlock, err := s.Lock.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	doms, err := s.Repo.ListDomains(ctx, "")
	if err != nil {
		return err
	}
	for _, d := range doms {
		if d.Host == h && d.Primary {
			return errors.New("cannot " + verb + " the primary domain of " + d.Site)
		}
	}
	if err := change(h); err != nil {
		return err
	}
	return s.Routes.Sync(ctx)
}

// Hosts returns every domain host, grouped by codebase and site.
func (s *Service) Hosts(ctx context.Context) (map[string]map[string][]string, error) {
	sites, err := s.Repo.ListSites(ctx, "")
	if err != nil {
		return nil, err
	}
	domains, err := s.Repo.ListDomains(ctx, "")
	if err != nil {
		return nil, err
	}
	siteCB := map[string]string{}
	for _, st := range sites {
		siteCB[st.Name] = st.Codebase
	}
	hosts := map[string]map[string][]string{}
	for _, d := range domains {
		cb := siteCB[d.Site]
		if hosts[cb] == nil {
			hosts[cb] = map[string][]string{}
		}
		hosts[cb][d.Site] = append(hosts[cb][d.Site], d.Host)
	}
	return hosts, nil
}
