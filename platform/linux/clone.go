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
// every file was reflinked. A failed clone removes what it wrote.
func (p *Linux) Clone(src, dst core.AbsPath) (core.CloneMode, error) {
	if st, err := os.Lstat(string(src)); err != nil || !st.IsDir() {
		return "", &fs.PathError{Op: "clone", Path: string(src), Err: fs.ErrInvalid}
	}
	if _, err := os.Lstat(string(dst)); !errors.Is(err, fs.ErrNotExist) {
		return "", &fs.PathError{Op: "clone", Path: string(dst), Err: fs.ErrExist}
	}
	mode := platform.CloneCow
	type dirMode struct {
		path string
		perm fs.FileMode
	}
	var dirs []dirMode // folders get their modes last, so a read-only one still fills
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
			dirs = append(dirs, dirMode{to, info.Mode().Perm()})
			return os.Mkdir(to, 0o700)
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
	for i := len(dirs) - 1; i >= 0 && err == nil; i-- {
		err = os.Chmod(dirs[i].path, dirs[i].perm)
	}
	if err != nil {
		os.Chmod(string(dst), 0o700)
		filepath.WalkDir(string(dst), func(path string, d fs.DirEntry, _ error) error {
			if d != nil && d.IsDir() {
				os.Chmod(path, 0o700)
			}
			return nil
		})
		os.RemoveAll(string(dst))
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
