package localfs

import (
	"errors"
	"io/fs"
	"os"
	"strconv"

	"github.com/bilaldmr/colony/internal/kernel"
)

// NewArchive starts backups/<site>/<stamp>.tar.gz<ext>, written to a part
// file next to it (0600) and linked into place by Commit.
func (s Storage) NewArchive(site, stamp, ext string) (kernel.ArchiveWriter, error) {
	dir := s.path("backups", site)
	if err := ensureDir(dir, 0o700); err != nil {
		return nil, err
	}
	part := s.path("backups", site, ".part-"+kernel.RandomHex(8))
	f, err := createFile(part, os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	return &archive{File: f, part: part, base: s.path("backups", site, stamp), ext: ".tar.gz" + ext}, nil
}

type archive struct {
	*os.File
	part, base, ext string
	done            bool
}

var errDone = errors.New("archive already committed or discarded")

// Commit closes the part file and links it to the archive name. Link never
// replaces an existing archive: a second one with the same stamp gets -1, -2...
// The part file is removed whatever happens.
func (a *archive) Commit() (string, error) {
	if a.done {
		return "", errDone
	}
	if err := a.Close(); err != nil {
		return "", errors.Join(err, a.Discard())
	}
	for i := 0; ; i++ {
		final := a.base + a.ext
		if i > 0 {
			final = a.base + "-" + strconv.Itoa(i) + a.ext
		}
		err := link(a.part, final)
		if err == nil {
			return final, a.Discard()
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", errors.Join(err, a.Discard())
		}
	}
}

// Discard closes (if still open) and removes the part file.
func (a *archive) Discard() error {
	if a.done {
		return nil
	}
	a.done = true
	_ = a.Close() // thrown away: a close error changes nothing
	return os.Remove(a.part)
}
