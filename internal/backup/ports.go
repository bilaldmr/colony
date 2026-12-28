package backup

import (
	"context"
	"io"
	"io/fs"

	"github.com/bilaldmr/colony/internal/kernel"
)

// Sites reads and re-creates sites. Satisfied by site.Service.
type Sites interface {
	Manifest(ctx context.Context, name string) (kernel.SiteManifest, error) // errs.ErrNotFound if missing
	Recreate(ctx context.Context, m kernel.SiteManifest) error              // codebase must exist; idempotent
	SetStatus(ctx context.Context, name, status string) error
	ClearCache(ctx context.Context, site string) error
	Runtime(ctx context.Context, codebase string) (kernel.Runtime, error) // of an existing codebase
}

// Routes publishes the routes of the registry. Satisfied by routing.Service.
type Routes interface {
	Sync(ctx context.Context) error
}

// Dumper dumps and loads site databases. The dump is db.sql in the scratch
// area named dir (kernel.Scratch.ID). Satisfied by adapters/dbdump.
type Dumper interface {
	Dump(ctx context.Context, db, dir string) error               // writes <dir>/db.sql
	Load(ctx context.Context, db, codebaseUser, dir string) error // replaces db with <dir>/db.sql
	Validate(fsys fs.FS, name string) error                       // error unless name is a complete dump
}

// Storage holds the sites' trees and the archives. Satisfied by adapters/localfs.
type Storage interface {
	Scratch() (kernel.Scratch, error)
	Tree(kind, codebase, site string) fs.FS // a missing tree: fs.ErrNotExist for "."
	NewTree(kind string) (kernel.TreeWriter, error)
	NewArchive(site, stamp, ext string) (kernel.ArchiveWriter, error)
	OpenArchive(ref string) (io.ReadCloser, error)
}

// Crypt seals archives to the backup recipients (public keys) and opens
// sealed ones with an identity the operator brings. Satisfied by adapters/agecrypt.
type Crypt interface {
	Ext() string                                              // appended to sealed archive names
	Seal(w io.Writer) (io.WriteCloser, error)                 // close to finish the archive
	Open(r io.Reader, identityFile string) (io.Reader, error) // passes plain archives through
}
