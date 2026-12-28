package site

import (
	"context"
	"errors"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

// Manifest returns the description of a site that a backup archives, with
// its live status. A missing site is errs.ErrNotFound.
func (s *Service) Manifest(ctx context.Context, name string) (kernel.SiteManifest, error) {
	st, doms, err := s.Info(ctx, name)
	if err != nil {
		return kernel.SiteManifest{}, err
	}
	m := kernel.SiteManifest{Name: st.Name, Codebase: st.Codebase, CreatedAt: st.CreatedAt, Status: st.Status}
	for _, d := range doms {
		m.Domains = append(m.Domains, kernel.ManifestDomain{Host: d.Host, Primary: d.Primary})
	}
	return m, nil
}

// Recreate re-creates a site from a manifest, in status installing: the
// registry row, the primary domain <name>.<BaseDomain>, the manifest's other
// domains, the database and the directories. It is idempotent, so an
// interrupted restore can be re-run. It takes no lock: the caller (restore)
// holds it.
func (s *Service) Recreate(ctx context.Context, m kernel.SiteManifest) error {
	if err := kernel.ValidateName(m.Name); err != nil {
		return err
	}
	if _, err := s.Runtime(ctx, m.Codebase); err != nil {
		return err
	}
	doms := []Domain{{Host: m.Name + "." + s.BaseDomain, Site: m.Name, Primary: true}}
	for _, d := range m.Domains {
		if d.Primary {
			continue // the primary always follows the target name and base domain
		}
		h, err := kernel.NormalizeHost(d.Host)
		if err != nil {
			return err
		}
		if h != doms[0].Host {
			doms = append(doms, Domain{Host: h, Site: m.Name})
		}
	}
	hosts := make([]string, len(doms))
	for i, d := range doms {
		hosts[i] = d.Host
	}
	if err := s.checkHosts(ctx, m.Name, hosts); err != nil { // before anything is written
		return err
	}
	if err := s.Repo.AddSite(ctx, Site{Name: m.Name, Codebase: m.Codebase, Status: kernel.StatusInstalling}); err != nil && !errors.Is(err, errs.ErrExists) {
		return err
	}
	for _, d := range doms {
		var taken ErrDomainTaken
		// A domain the site already owns (a re-run) is fine.
		if err := s.Repo.AddDomain(ctx, d); err != nil && (!errors.As(err, &taken) || taken.Site != m.Name) {
			return err
		}
	}
	if err := s.DBs.CreateSiteDatabase(ctx, kernel.SiteDB(m.Name), kernel.CodebaseUser(m.Codebase)); err != nil {
		return err
	}
	return s.Storage.EnsureSite(m.Codebase, m.Name)
}
