package site

import (
	"context"
	"errors"
	"io"
	"strconv"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

type CreateOpts struct {
	Codebase, Profile string
	ExistingConfig    bool
}

type Created struct{ Name, URL, AdminPassword string }

// checkHosts returns ErrDomainTaken if one of hosts belongs to a site other than name.
func (s *Service) checkHosts(ctx context.Context, name string, hosts []string) error {
	doms, err := s.Repo.ListDomains(ctx, "")
	if err != nil {
		return err
	}
	owner := map[string]string{}
	for _, d := range doms {
		owner[d.Host] = d.Site
	}
	for _, h := range hosts {
		if o, ok := owner[h]; ok && o != name {
			return ErrDomainTaken{Host: h, Site: o}
		}
	}
	return nil
}

// Create creates (or finishes creating) a site. A site in status installing
// or failed is retried; an active one is errs.ErrExists. Streamed install output
// goes to out. The admin password is never written to out.
func (s *Service) Create(ctx context.Context, name string, o CreateOpts, out io.Writer) (Created, error) {
	if err := kernel.ValidateName(name); err != nil {
		return Created{}, err
	}
	if o.Codebase == "" {
		o.Codebase = "default"
	}
	unlock, err := s.Lock.Lock(ctx)
	if err != nil {
		return Created{}, err
	}
	defer unlock()

	rt, err := s.Runtime(ctx, o.Codebase)
	if err != nil {
		return Created{}, err
	}
	primary := name + "." + s.BaseDomain
	if err := s.checkHosts(ctx, name, []string{primary}); err != nil { // before anything is written
		return Created{}, err
	}
	if err := s.claim(ctx, name, o.Codebase); err != nil {
		return Created{}, err
	}

	if err := s.provision(ctx, name, o.Codebase, primary); err != nil {
		return Created{}, err
	}

	pw := randomPassword()
	args := rt.Install(name, primary, pw, o.Profile, o.ExistingConfig)
	exit, err := s.Runner.Run(ctx, o.Codebase, rt.Command("https://"+primary, args), out)
	if err == nil && exit != 0 {
		err = errors.New(rt.Tool + " " + args[0] + " exited with status " + strconv.Itoa(exit))
	}
	if err != nil {
		_ = s.Repo.SetSiteStatus(context.WithoutCancel(ctx), name, kernel.StatusFailed)
		return Created{}, err
	}
	if err := s.Repo.SetSiteStatus(ctx, name, kernel.StatusActive); err != nil {
		return Created{}, err
	}
	return Created{Name: name, URL: "https://" + primary, AdminPassword: pw}, nil
}

// Delete removes a site's database, files, domains and registry row.
func (s *Service) Delete(ctx context.Context, name string, backup bool) (backupPath string, err error) {
	if err := kernel.ValidateName(name); err != nil {
		return "", err
	}
	unlock, err := s.Lock.Lock(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()
	st, err := s.Repo.GetSite(ctx, name)
	if err != nil {
		return "", errs.Wrap("site "+name, err)
	}
	if backup {
		// Back up before anything is touched, so a failure loses nothing.
		if backupPath, err = s.Backups.Backup(ctx, name); err != nil {
			return "", errs.Wrap("backup before delete (--no-backup skips it)", err)
		}
	}
	if err := s.Repo.SetSiteStatus(ctx, name, kernel.StatusDeleting); err != nil {
		return "", err
	}
	if err := s.DBs.DropSiteDatabase(ctx, kernel.SiteDB(name), kernel.CodebaseUser(st.Codebase)); err != nil {
		return backupPath, err
	}
	if err := s.Storage.RemoveSite(st.Codebase, name); err != nil {
		return backupPath, err
	}
	// Secrets are not in backups: a restored site gets them set again.
	if err := s.Secrets.RemoveSite(ctx, st.Codebase, name); err != nil {
		return backupPath, err
	}
	if err := s.Repo.DeleteSite(ctx, name); err != nil {
		return backupPath, err
	}
	return backupPath, s.Routes.Sync(ctx)
}

// claim registers name as installing in codebase, or takes over an
// installing or failed site of the same codebase (a retried create).
func (s *Service) claim(ctx context.Context, name, codebase string) error {
	switch st, err := s.Repo.GetSite(ctx, name); {
	case err == nil:
		if st.Status == kernel.StatusActive {
			return errs.Wrap("site "+name, errs.ErrExists)
		}
		if st.Status != kernel.StatusInstalling && st.Status != kernel.StatusFailed {
			return errors.New("site " + name + " is " + st.Status)
		}
		if st.Codebase != codebase {
			return errors.New("site " + name + " was created in codebase " + st.Codebase + ", not " + codebase)
		}
		return s.Repo.SetSiteStatus(ctx, name, kernel.StatusInstalling)
	case errors.Is(err, errs.ErrNotFound):
		return s.Repo.AddSite(ctx, Site{Name: name, Codebase: codebase, Status: kernel.StatusInstalling})
	default:
		return err
	}
}

// provision gives site name its primary domain, database and file
// directories, and routes it.
func (s *Service) provision(ctx context.Context, name, codebase, primary string) error {
	doms, err := s.Repo.ListDomains(ctx, name)
	if err != nil {
		return err
	}
	have := false
	for _, d := range doms {
		have = have || d.Host == primary
	}
	if !have {
		if err := s.Repo.AddDomain(ctx, Domain{Host: primary, Site: name, Primary: true}); err != nil {
			return err
		}
	}
	if err := s.DBs.CreateSiteDatabase(ctx, kernel.SiteDB(name), kernel.CodebaseUser(codebase)); err != nil {
		return err
	}
	if err := s.Storage.EnsureSite(codebase, name); err != nil {
		return err
	}
	return s.Routes.Sync(ctx)
}
