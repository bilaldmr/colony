// Package site manages sites and their domains, and runs drush against them.
package site

import (
	"context"
	"crypto/rand"
	"math/big"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

type Service struct {
	Repo       Repo
	DBs        Databases
	Runner     Runner
	Codebases  Codebases
	Routes     Routes
	Backups    Backuper
	Secrets    Secrets
	Lock       kernel.Locker
	Storage    Storage
	BaseDomain string
}

const alnum = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// randomPassword returns 20 random characters from [A-Za-z0-9]. crypto/rand
// panics instead of failing, so there is no error to return.
func randomPassword() string {
	b := make([]byte, 20)
	for i := range b {
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(alnum))))
		b[i] = alnum[n.Int64()]
	}
	return string(b)
}

// List returns every site in name order.
func (s *Service) List(ctx context.Context) ([]Site, error) {
	return s.Repo.ListSites(ctx, "")
}

// Info returns a site and its domains.
func (s *Service) Info(ctx context.Context, name string) (Site, []Domain, error) {
	st, err := s.Repo.GetSite(ctx, name)
	if err != nil {
		return Site{}, nil, errs.Wrap("site "+name, err)
	}
	doms, err := s.Repo.ListDomains(ctx, st.Name)
	return st, doms, err
}

// Count returns the number of sites in codebase.
func (s *Service) Count(ctx context.Context, codebase string) (int, error) {
	sites, err := s.Repo.ListSites(ctx, codebase)
	return len(sites), err
}

// Active returns the active sites of codebase, in name order.
func (s *Service) Active(ctx context.Context, codebase string) ([]string, error) {
	sites, err := s.Repo.ListSites(ctx, codebase)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, st := range sites {
		if st.Status == kernel.StatusActive {
			names = append(names, st.Name)
		}
	}
	return names, nil
}

// SetStatus sets a site's status. It takes no lock: the caller holds it.
func (s *Service) SetStatus(ctx context.Context, name, status string) error {
	return s.Repo.SetSiteStatus(ctx, name, status)
}

// CodebaseOf returns the codebase of site. A missing site is errs.ErrNotFound.
func (s *Service) CodebaseOf(ctx context.Context, site string) (string, error) {
	st, err := s.Repo.GetSite(ctx, site)
	if err != nil {
		return "", errs.Wrap("site "+site, err)
	}
	return st.Codebase, nil
}
