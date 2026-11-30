//go:build linux

package linux

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// Clone copies the tree at src to dst, which must not exist, never following
// a link. Each file is reflinked where the filesystem can (FICLONE: btrfs,
// xfs) and copied otherwise (ext4, as on OVH); it reports cow only when
// every file was reflinked.
func (p *Linux) Clone(src, dst core.AbsPath) (core.CloneMode, error) {
	if _, err := os.Lstat(string(dst)); !errors.Is(err, fs.ErrNotExist) {
		return "", &fs.PathError{Op: "clone", Path: string(dst), Err: fs.ErrExist}
	}
	mode := platform.CloneCow
	err := filepath.WalkDir(string(src), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(string(src), path)
		to := filepath.Join(string(dst), rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			if err := os.Mkdir(to, 0o700); err != nil {
				return err
			}
			return os.Chmod(to, info.Mode().Perm())
		case d.Type()&fs.ModeSymlink != 0:
			l, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(l, to)
		case d.Type().IsRegular():
			cow, err := cloneFile(path, to, info.Mode().Perm())
			if !cow {
				mode = platform.CloneCopy
			}
			return err
		}
		return nil // sockets, fifos and devices are not data
	})
	if err != nil {
		return "", err
	}
	return mode, nil
}

func cloneFile(from, to string, perm fs.FileMode) (bool, error) {
	in, err := os.Open(from)
	if err != nil {
		return false, err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return false, err
	}
	defer out.Close()
	if unix.IoctlFileClone(int(out.Fd()), int(in.Fd())) == nil {
		return true, out.Close()
	}
	if _, err := io.Copy(out, in); err != nil { // copy_file_range under the hood
		return false, err
	}
	return false, out.Close()
}
