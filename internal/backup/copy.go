package backup

import (
	"context"
	"errors"
	"io"
	"io/fs"

	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

// Copy copies site src's database, files and private files to site dst
// without an archive: a staging copy of a live site, refreshed as often as
// needed, or a tested copy put back. dst lands in codebase cb; "" means
// dst's own if it exists, else src's. A new dst gets only its primary
// domain; a live one keeps its domains and is backed up first. Both
// codebases must run the same runtime.
func (s *Service) Copy(ctx context.Context, src, dst, cb string) error {
	for _, n := range []string{src, dst} {
		if err := kernel.ValidateName(n); err != nil {
			return err
		}
	}
	if src == dst {
		return errors.New("cannot copy site " + src + " onto itself")
	}
	unlock, err := s.Lock.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	m, err := s.Sites.Manifest(ctx, src)
	if err != nil {
		return errs.Wrap("site "+src, err)
	}
	if m.Status != kernel.StatusActive {
		return errors.New("site " + src + " is " + m.Status)
	}
	if cb == "" {
		cb = m.Codebase
		cur, err := s.Sites.Manifest(ctx, dst)
		switch {
		case err == nil:
			cb = cur.Codebase
		case !errors.Is(err, errs.ErrNotFound):
			return err
		}
	}
	if cb != m.Codebase {
		if err := s.sameRuntime(ctx, m.Codebase, cb); err != nil {
			return err
		}
	}

	sc, err := s.Storage.Scratch()
	if err != nil {
		return err
	}
	defer func() { _ = sc.Remove() }() // cleanup; the result is already decided
	if err := s.Dumps.Dump(ctx, kernel.SiteDB(src), sc.ID()); err != nil {
		return err
	}
	if err := s.Dumps.Validate(sc, "db.sql"); err != nil {
		return errs.Wrap("database dump", err)
	}
	trees, discard, err := s.newTrees()
	if err != nil {
		return err
	}
	defer discard()
	for _, k := range kinds {
		if err := copyTree(s.Storage.Tree(k, m.Codebase, src), trees[k], skipOf(k)); err != nil {
			return errs.Wrap("site "+src+" "+k, err)
		}
	}
	m.Codebase = cb
	return s.install(ctx, dst, dst, m, sc, trees)
}

// sameRuntime refuses a copy between codebases of different runtimes.
func (s *Service) sameRuntime(ctx context.Context, a, b string) error {
	ra, err := s.Sites.Runtime(ctx, a)
	if err != nil {
		return err
	}
	rb, err := s.Sites.Runtime(ctx, b)
	if err != nil {
		return err
	}
	if ra.Name != rb.Name {
		return errors.New("codebase " + a + " runs " + ra.Name + ", " + b + " runs " + rb.Name)
	}
	return nil
}

// skipOf is the top-level directories of tree kind left out of a copy or
// an archive: what Drupal rebuilds.
func skipOf(kind string) map[string]bool {
	if kind == kernel.TreeFiles {
		return derived
	}
	return nil
}

// copyTree copies directories and regular files of fsys into w, minus the
// top-level directories in skip. A missing tree copies as nothing.
func copyTree(fsys fs.FS, w kernel.TreeWriter, skip map[string]bool) error {
	return fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil && p == "." && errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return err
		case p == ".":
			return nil
		case d.IsDir() && skip[p]:
			return fs.SkipDir
		case d.IsDir():
			return w.Mkdir(p)
		case !d.Type().IsRegular():
			return nil
		}
		f, err := fsys.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		return copyTo(func() (io.WriteCloser, error) { return w.Create(p) }, f)
	})
}
