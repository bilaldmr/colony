package backup

import (
	"context"
	"errors"
	"time"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

// now is a seam for the archive name.
var now = time.Now

// Backup writes an archive named after the UTC time, sealed to the backup
// recipients, holding site.json, db.sql, files/ (without the derived
// directories) and private/, and returns its reference (a path with
// adapters/localfs). It takes no lock, but refuses a site that is installing
// or deleting.
func (s *Service) Backup(ctx context.Context, name string) (string, error) {
	if err := kernel.ValidateName(name); err != nil {
		return "", err
	}
	m, err := s.Sites.Manifest(ctx, name)
	if err != nil {
		return "", err
	}
	if m.Status == kernel.StatusInstalling || m.Status == kernel.StatusDeleting {
		return "", errors.New("site " + name + " is " + m.Status)
	}
	sc, err := s.Storage.Scratch()
	if err != nil {
		return "", err
	}
	defer func() { _ = sc.Remove() }() // cleanup; the result is already decided
	if err := s.Dumps.Dump(ctx, kernel.SiteDB(name), sc.ID()); err != nil {
		return "", err
	}
	if err := s.Dumps.Validate(sc, "db.sql"); err != nil { // delete relies on this archive
		return "", errs.Wrap("database dump", err)
	}
	m.DB = s.DB
	a, err := s.Storage.NewArchive(name, now().UTC().Format("20060102T150405Z"), s.Crypt.Ext())
	if err != nil {
		return "", err
	}
	defer func() { _ = a.Discard() }() // a no-op once committed
	if err := writeArchive(a, s.Crypt, m, sc,
		s.Storage.Tree(kernel.TreeFiles, m.Codebase, name), s.Storage.Tree(kernel.TreePrivate, m.Codebase, name)); err != nil {
		return "", err
	}
	return a.Commit()
}
