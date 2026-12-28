package backup

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/bilaldmr/colony/internal/kernel"
)

// extract unpacks an archive: site.json and db.sql into sc, files/ and
// private/ into trees. Only regular files and directories with relative
// paths free of ".." are accepted.
func extract(r io.Reader, identity string, c Crypt, sc kernel.Scratch, trees map[string]kernel.TreeWriter) error {
	pr, err := c.Open(r, identity)
	if err != nil {
		return err
	}
	gz, err := gzip.NewReader(pr)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		kind, rel, err := entryPath(h.Name, trees)
		if err != nil {
			return err
		}
		switch {
		case h.Typeflag == tar.TypeDir && kind != "" && rel != "":
			err = trees[kind].Mkdir(rel)
		case h.Typeflag == tar.TypeDir && kind != "": // the root of a tree
		case h.Typeflag == tar.TypeReg && kind == "":
			err = copyTo(func() (io.WriteCloser, error) { return sc.Create(rel) }, tr)
		case h.Typeflag == tar.TypeReg && rel != "":
			err = copyTo(func() (io.WriteCloser, error) { return trees[kind].Create(rel) }, tr)
		default:
			err = errors.New("entry " + strconv.Quote(h.Name) + ": only regular files and directories are allowed")
		}
		if err != nil {
			return err
		}
	}
}

func copyTo(create func() (io.WriteCloser, error), r io.Reader) error {
	w, err := create()
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, r); err != nil {
		w.Close()
		return err
	}
	return w.Close()
}

// entryPath maps a tar entry name to a tree kind and the path in it, or kind
// "" for site.json and db.sql. It refuses absolute paths, "..", and anything
// outside site.json, db.sql, files/ and private/.
func entryPath(name string, trees map[string]kernel.TreeWriter) (kind, rel string, err error) {
	n := strings.TrimSuffix(name, "/")
	parts := strings.Split(n, "/")
	bad := n == "" || path.IsAbs(n)
	for _, p := range parts {
		bad = bad || p == "" || p == "." || p == ".."
	}
	if bad {
		return "", "", errors.New("unsafe entry " + strconv.Quote(name))
	}
	if n == "site.json" || n == "db.sql" {
		return "", n, nil
	}
	if _, ok := trees[parts[0]]; ok {
		return parts[0], strings.Join(parts[1:], "/"), nil
	}
	return "", "", errors.New("unexpected entry " + strconv.Quote(name))
}

// writeArchive writes the sealed archive of m to w: site.json, db.sql from
// dump, then the files and private trees.
func writeArchive(w io.Writer, c Crypt, m kernel.SiteManifest, dump, files, private fs.FS) error {
	sealed, err := c.Seal(w)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(sealed)
	tw := tar.NewWriter(gz)
	manifest, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	hdr := &tar.Header{Typeflag: tar.TypeReg, Name: "site.json", Mode: 0o664, Size: int64(len(manifest)), ModTime: time.Now()}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	if _, err := tw.Write(manifest); err != nil {
		return err
	}
	if err := addFile(tw, "db.sql", dump, "db.sql"); err != nil {
		return err
	}
	if err := addTree(tw, kernel.TreeFiles, files, skipOf(kernel.TreeFiles)); err != nil {
		return err
	}
	if err := addTree(tw, kernel.TreePrivate, private, skipOf(kernel.TreePrivate)); err != nil {
		return err
	}
	// Close all three, whatever fails: the archive is thrown away on error.
	return errors.Join(tw.Close(), gz.Close(), sealed.Close())
}

func addFile(tw *tar.Writer, name string, fsys fs.FS, src string) error {
	f, err := fsys.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	hdr := &tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o664, Size: fi.Size(), ModTime: fi.ModTime()}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err = io.CopyN(tw, f, fi.Size()) // a file growing meanwhile is cut at its size
	return err
}

// addTree archives fsys under prefix: directories and regular files only
// (symlinks and the like are skipped), minus the top-level directories in skip.
// A missing tree is archived as nothing.
func addTree(tw *tar.Writer, prefix string, fsys fs.FS, skip map[string]bool) error {
	return fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == "." && errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		name := prefix
		if p != "." {
			name += "/" + p
		}
		switch {
		case d.IsDir():
			if skip[p] {
				return fs.SkipDir
			}
			return tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: name + "/", Mode: 0o2775, ModTime: time.Now()})
		case d.Type().IsRegular():
			return addFile(tw, name, fsys, p)
		}
		return nil
	})
}
