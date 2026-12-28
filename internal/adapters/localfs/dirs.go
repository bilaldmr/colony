package localfs

import (
	"io/fs"
	"os"
)

// stat is a seam for a failure that cannot be provoked on a real filesystem.
var stat = os.Stat

// ensureDir creates path (and parents) and gives it exactly mode. The mode is
// set explicitly because MkdirAll is narrowed by the umask, but only when it
// differs: chmod on a directory another operator owns fails with EPERM even
// when nothing would change.
func ensureDir(path string, mode fs.FileMode) error {
	if err := os.MkdirAll(path, mode.Perm()); err != nil {
		return err
	}
	fi, err := stat(path)
	if err != nil {
		return err
	}
	want := mode & (fs.ModePerm | fs.ModeSetgid)
	if fi.Mode()&(fs.ModePerm|fs.ModeSetgid) == want {
		return nil
	}
	return chmodDir(path, want)
}
