package backup

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

// Restore restores archive (a backup of site) as site, or as a new site
// named as. A target that is not in the registry is re-created from the
// manifest; a new name gets only its primary domain. The database, files
// and private files are replaced, routes synced and caches rebuilt.
// identity is the age identity file that opens a sealed archive.
func (s *Service) Restore(ctx context.Context, name, archive, as, identity string) (err error) {
	if err := kernel.ValidateName(name); err != nil {
		return err
	}
	target := name
	if as != "" {
		if err := kernel.ValidateName(as); err != nil {
			return err
		}
		target = as
	}
	unlock, err := s.Lock.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	sc, err := s.Storage.Scratch()
	if err != nil {
		return err
	}
	defer func() { _ = sc.Remove() }() // cleanup; the result is already decided
	trees, discard, err := s.newTrees()
	if err != nil {
		return err
	}
	defer discard()
	if err := s.extract(archive, identity, sc, trees); err != nil {
		return errs.Wrap("archive "+archive, err)
	}
	m, err := s.readManifest(archive, sc, name)
	if err != nil {
		return err
	}

	return s.install(ctx, target, as, m, sc, trees)
}

// install puts the database dump in sc and the staged trees in place as
// site target (new: from m, with only its primary domain if as is set;
// live: backed up first), syncs routes and rebuilds caches. The caller
// holds the lock.
func (s *Service) install(ctx context.Context, target, as string, m kernel.SiteManifest, sc kernel.Scratch, trees map[string]kernel.TreeWriter) (err error) {
	pre, err := s.prepareTarget(ctx, target, as, m) // backup of the live target, taken before it is replaced
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = s.Sites.SetStatus(context.WithoutCancel(ctx), target, kernel.StatusFailed)
			if pre != "" {
				err = errs.Wrap("failed; the site as it was is in "+pre, err)
			}
		}
	}()

	if err := s.Dumps.Load(ctx, kernel.SiteDB(target), kernel.CodebaseUser(m.Codebase), sc.ID()); err != nil {
		return err
	}
	for _, k := range kinds {
		if err := trees[k].Replace(m.Codebase, target); err != nil {
			return err
		}
	}
	if err := s.Routes.Sync(ctx); err != nil {
		return err
	}
	if err := s.Sites.ClearCache(ctx, target); err != nil {
		return err
	}
	return s.Sites.SetStatus(ctx, target, kernel.StatusActive)
}

// newTrees stages the files and private trees of a restore; discard throws
// away whatever was not swapped in.
func (s *Service) newTrees() (map[string]kernel.TreeWriter, func(), error) {
	trees := map[string]kernel.TreeWriter{}
	discard := func() {
		for _, t := range trees {
			_ = t.Discard()
		}
	}
	for _, k := range kinds {
		t, err := s.Storage.NewTree(k)
		if err != nil {
			discard()
			return nil, nil, err
		}
		trees[k] = t
	}
	return trees, discard, nil
}

// extract opens archive and unpacks it into sc and trees.
func (s *Service) extract(archive, identity string, sc kernel.Scratch, trees map[string]kernel.TreeWriter) error {
	f, err := s.Storage.OpenArchive(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	return extract(f, identity, s.Crypt, sc, trees)
}

// readManifest reads the manifest of the archive extracted in sc and checks
// that it is a backup of site name, of this colony's engine, with a complete dump.
func (s *Service) readManifest(archive string, sc fs.FS, name string) (m kernel.SiteManifest, err error) {
	b, err := fs.ReadFile(sc, "site.json")
	if err != nil {
		return m, errs.Wrap("archive "+archive, err)
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, errs.Wrap("archive "+archive+": site.json", err)
	}
	if m.Name != name {
		return m, errors.New("archive " + archive + " is a backup of site " + m.Name + ", not " + name)
	}
	if m.DB == "" {
		m.DB = kernel.DBMariaDB // archives from before the engine choice
	}
	if m.DB != s.DB {
		return m, errors.New("archive " + archive + " holds a " + m.DB + " dump, this colony runs " + s.DB)
	}
	// Refuse a truncated dump before any state changes.
	if err := s.Dumps.Validate(sc, "db.sql"); err != nil {
		return m, errs.Wrap("archive "+archive+": db.sql", err)
	}
	return m, nil
}

// prepareTarget puts target in the registry, marked installing, from the live
// site (after backing it up; the archive path is returned) or from m.
func (s *Service) prepareTarget(ctx context.Context, target, as string, m kernel.SiteManifest) (pre string, err error) {
	cur, err := s.Sites.Manifest(ctx, target)
	switch {
	case err == nil && cur.Codebase != m.Codebase:
		return "", errors.New("site " + target + " is in codebase " + cur.Codebase + ", the backup is from " + m.Codebase)
	case err == nil && cur.Status == kernel.StatusDeleting:
		return "", errors.New("site " + target + " is " + cur.Status)
	case err == nil && cur.Status == kernel.StatusActive:
		// The live site is about to be replaced: keep a copy first.
		if pre, err = s.Backup(ctx, target); err != nil {
			return "", errs.Wrap("backup of the current site "+target, err)
		}
		// Recreate is idempotent and keeps the status: it re-grants the database to the codebase user.
		if err = s.Sites.Recreate(ctx, cur); err == nil {
			err = s.Sites.SetStatus(ctx, target, kernel.StatusInstalling) // not served while restoring
		}
	case err == nil || errors.Is(err, errs.ErrNotFound): // missing, or an interrupted create/restore
		rec := kernel.SiteManifest{Name: target, Codebase: m.Codebase}
		if as == "" {
			rec.Domains = m.Domains
		}
		err = s.Sites.Recreate(ctx, rec)
	}
	return pre, err
}
