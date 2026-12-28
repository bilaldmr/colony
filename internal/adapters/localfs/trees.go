package localfs

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"

	"github.com/bilaldmr/colony/internal/kernel"
)

// NewTree stages a tree of kind in <kind>/.restore-<hex>: on the filesystem
// of its final place, so Replace is a rename, and outside every codebase's
// mount, so no service sees it half written.
func (s Storage) NewTree(kind string) (kernel.TreeWriter, error) {
	if kind != kernel.TreeFiles && kind != kernel.TreePrivate {
		return nil, errors.New("unknown tree kind " + strconv.Quote(kind))
	}
	dir := s.path(kind, ".restore-"+kernel.RandomHex(8))
	err := os.Mkdir(dir, 0o775)
	if err == nil {
		err = chmodDir(dir, dirMode) // the umask may have narrowed it
	}
	if err != nil {
		_ = os.Remove(dir)
		return nil, err
	}
	return &tree{s: s, kind: kind, dir: dir}, nil
}

type tree struct {
	s         Storage
	kind, dir string
	done      bool
}

func (t *tree) local(rel string) (string, error) {
	if t.done {
		return "", errors.New("tree already replaced or discarded")
	}
	if !fs.ValidPath(rel) || rel == "." {
		return "", errors.New("invalid tree path " + strconv.Quote(rel))
	}
	return filepath.Join(t.dir, filepath.FromSlash(rel)), nil
}

func (t *tree) Mkdir(rel string) error {
	p, err := t.local(rel)
	if err != nil {
		return err
	}
	// Each level gets the mode, not only the last: MkdirAll would leave the
	// parents narrowed by the umask.
	parts := []string{}
	for d := p; d != t.dir; d = filepath.Dir(d) {
		parts = append(parts, d)
	}
	for i := len(parts) - 1; i >= 0; i-- {
		if err := ensureDir(parts[i], dirMode); err != nil {
			return err
		}
	}
	return nil
}

func (t *tree) Create(rel string) (io.WriteCloser, error) {
	p, err := t.local(rel)
	if err != nil {
		return nil, err
	}
	if dir := filepath.Dir(rel); dir != "." {
		if err := t.Mkdir(filepath.ToSlash(dir)); err != nil {
			return nil, err
		}
	}
	return createFile(p, os.O_TRUNC, fileMode)
}

// Replace removes the site's tree and renames the staged one into its place.
func (t *tree) Replace(codebase, site string) error {
	if t.done {
		return errors.New("tree already replaced or discarded")
	}
	dst := t.s.path(t.kind, codebase, site)
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	if err := os.Rename(t.dir, dst); err != nil {
		return err
	}
	t.done = true
	return nil
}

func (t *tree) Discard() error {
	if t.done {
		return nil
	}
	t.done = true
	return os.RemoveAll(t.dir)
}
