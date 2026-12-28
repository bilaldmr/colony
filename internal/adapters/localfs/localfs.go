// Package localfs keeps the sites' file trees and the backup archives on the
// host, under the data directory:
//
//	files/<codebase>/<site>     public files (the codebase's services mount files/<codebase>)
//	private/<codebase>/<site>   private files
//	tmp/<codebase>/<site>       temporary files (Drupal's file_temp_path), not backed up
//	backups/<site>/<UTC time>.tar.gz<ext>
//	backups/.tmp-<hex>          scratch, mounted into DB jobs as /backups/.tmp-<hex>
//
// Directories of trees are setgid 2775 (the group of files/ and private/ is
// inherited), files 0664; backups are root only.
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

const (
	dirMode  = os.ModeSetgid | 0o775
	fileMode = 0o664
)

// Seams for failures that cannot be provoked on a real filesystem.
var (
	chmodFile = func(f *os.File, mode os.FileMode) error { return f.Chmod(mode) }
	chmodDir  = os.Chmod
	link      = os.Link
)

// siteDirs are the directories each codebase and site has.
var siteDirs = []string{kernel.TreeFiles, kernel.TreePrivate, kernel.DirTemp}

// Storage is the data directory. Its zero value is not usable: use New.
type Storage struct {
	dir string
}

func New(dataDir string) Storage { return Storage{dir: dataDir} }

func (s Storage) path(parts ...string) string {
	return filepath.Join(append([]string{s.dir}, parts...)...)
}

// EnsureCodebase creates the codebase's directories (siteDirs), which
// its services mount (idempotent).
func (s Storage) EnsureCodebase(codebase string) error {
	for _, k := range siteDirs {
		if err := ensureDir(s.path(k, codebase), dirMode); err != nil {
			return err
		}
	}
	return nil
}

// RemoveCodebase removes the codebase's directories if they are empty:
// leftover files are kept.
func (s Storage) RemoveCodebase(codebase string) error {
	for _, k := range siteDirs {
		_ = os.Remove(s.path(k, codebase))
	}
	return nil
}

// EnsureSite creates a site's trees and temporary directory (idempotent).
func (s Storage) EnsureSite(codebase, site string) error {
	for _, k := range siteDirs {
		if err := ensureDir(s.path(k, codebase, site), dirMode); err != nil {
			return err
		}
	}
	return nil
}

// RemoveSite deletes a site's trees and temporary directory.
func (s Storage) RemoveSite(codebase, site string) error {
	for _, k := range siteDirs {
		if err := os.RemoveAll(s.path(k, codebase, site)); err != nil {
			return err
		}
	}
	return nil
}

// Tree is a site's tree of kind (kernel.TreeFiles or TreePrivate) for
// reading. A missing tree reports fs.ErrNotExist for ".".
func (s Storage) Tree(kind, codebase, site string) fs.FS {
	return os.DirFS(s.path(kind, codebase, site))
}

// OpenArchive opens a backup archive by its path.
func (s Storage) OpenArchive(ref string) (io.ReadCloser, error) {
	return os.Open(ref)
}

// createFile opens dst for writing with exactly mode, whatever the umask.
func createFile(dst string, flag int, mode os.FileMode) (*os.File, error) {
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|flag, mode)
	if err != nil {
		return nil, err
	}
	if err := chmodFile(f, mode); err != nil { // the umask may have narrowed it
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// Scratch creates backups/.tmp-<hex> (0770).
func (s Storage) Scratch() (kernel.Scratch, error) {
	id := ".tmp-" + kernel.RandomHex(8)
	dir := s.path("backups", id)
	if err := os.Mkdir(dir, 0o770); err != nil {
		return nil, err
	}
	return scratch{FS: os.DirFS(dir), dir: dir, id: id}, nil
}

type scratch struct {
	fs.FS
	dir, id string
}

func (c scratch) ID() string { return c.id }

func (c scratch) Create(name string) (io.WriteCloser, error) {
	if !fs.ValidPath(name) {
		return nil, errors.New("invalid scratch name " + strconv.Quote(name))
	}
	return createFile(filepath.Join(c.dir, filepath.FromSlash(name)), os.O_TRUNC, fileMode) // DB jobs read it
}

func (c scratch) Remove() error { return os.RemoveAll(c.dir) }
