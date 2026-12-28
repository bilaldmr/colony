package kernel

import (
	"io"
	"io/fs"
)

// Kinds of site trees: public files and private files.
const (
	TreeFiles   = "files"
	TreePrivate = "private"
	// DirTemp is a site's temporary directory, beside its trees. It is not a
	// tree: neither backed up nor restored.
	DirTemp = "tmp"
)

// Scratch is a work area for one backup or restore. DB jobs see it under the
// name ID (adapters/dbdump); Remove deletes it and everything in it.
type Scratch interface {
	fs.FS
	ID() string
	Create(name string) (io.WriteCloser, error)
	Remove() error
}

// TreeWriter stages a site tree (a restore). Paths are slash-separated and
// relative. Replace swaps it in for a site's tree; Discard throws it away.
// After either, only Discard may be called again (it is then a no-op).
type TreeWriter interface {
	Mkdir(rel string) error // and its parents
	Create(rel string) (io.WriteCloser, error)
	Replace(codebase, site string) error
	Discard() error
}

// ArchiveWriter is a backup archive being written. Commit publishes it and
// returns its reference (what OpenArchive takes); Discard throws it away.
// After either, only Discard may be called again (it is then a no-op).
type ArchiveWriter interface {
	io.Writer
	Commit() (ref string, err error)
	Discard() error
}
