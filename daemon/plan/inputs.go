package plan

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"

	"github.com/edoski/lease/core"
)

// Inputs hashes the files a job's or template's inputs match, each file's
// hash cached by path, inode, size and mtime (§4.3), so a ready get rereads
// no unchanged file. Safe for concurrent use.
type Inputs struct {
	mu    sync.Mutex
	files map[string]fileHash
}

type fileHash struct {
	ino, size uint64
	mtime     int64
	sum       string
}

// NewInputs is an empty cache.
func NewInputs() *Inputs { return &Inputs{files: map[string]fileHash{}} }

// Hash is one hash over every file the globs match under checkout, in path
// order: each path and its content's hash.
func (c *Inputs) Hash(checkout string, globs []core.Glob) (core.Hash, error) {
	if len(globs) == 0 {
		return "", nil
	}
	if checkout == "" {
		return "", errors.New("inputs need a checkout")
	}
	var files []string
	seen := map[string]bool{}
	for _, g := range globs {
		ms, err := match(checkout, string(g))
		if err != nil {
			return "", err
		}
		for _, m := range ms {
			if !seen[m] {
				seen[m] = true
				files = append(files, m)
			}
		}
	}
	sort.Strings(files)
	h := sha256.New()
	for _, rel := range files {
		sum, err := c.file(filepath.Join(checkout, rel))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\x00%s\n", rel, sum)
	}
	return core.Hash(hex.EncodeToString(h.Sum(nil))), nil
}

func (c *Inputs) file(p string) (string, error) {
	fi, err := os.Stat(p)
	if err != nil {
		return "", err
	}
	st, _ := fi.Sys().(*syscall.Stat_t)
	key := fileHash{size: uint64(fi.Size()), mtime: fi.ModTime().UnixNano()}
	if st != nil {
		key.ino = st.Ino
	}
	c.mu.Lock()
	old, ok := c.files[p]
	c.mu.Unlock()
	if ok && old.ino == key.ino && old.size == key.size && old.mtime == key.mtime {
		return old.sum, nil
	}
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	key.sum = hex.EncodeToString(h.Sum(nil))
	c.mu.Lock()
	c.files[p] = key
	c.mu.Unlock()
	return key.sum, nil
}

// match lists the files under root a glob matches, as relative paths. "**"
// matches any number of folders. Only the glob's literal prefix is walked,
// and .git and node_modules only when the glob names them.
func match(root, glob string) ([]string, error) {
	glob = strings.TrimPrefix(path.Clean("/"+glob), "/")
	parts := strings.Split(glob, "/")
	fixed := 0
	for fixed < len(parts) && !strings.ContainsAny(parts[fixed], "*?[") {
		fixed++
	}
	base := filepath.Join(root, filepath.FromSlash(strings.Join(parts[:fixed], "/")))
	if fixed == len(parts) {
		if fi, err := os.Stat(base); err == nil && !fi.IsDir() {
			return []string{glob}, nil
		}
		return nil, nil
	}
	var out []string
	err := filepath.WalkDir(base, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			if p == base {
				return fs.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if e.IsDir() {
			if (e.Name() == ".git" || e.Name() == "node_modules") && !strings.Contains(glob, e.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if globMatch(parts, strings.Split(rel, "/")) {
			out = append(out, rel)
		}
		return nil
	})
	return out, err
}

func globMatch(pat, name []string) bool {
	if len(pat) == 0 {
		return len(name) == 0
	}
	if pat[0] == "**" {
		for i := 0; i <= len(name); i++ {
			if globMatch(pat[1:], name[i:]) {
				return true
			}
		}
		return false
	}
	if len(name) == 0 {
		return false
	}
	ok, _ := path.Match(pat[0], name[0])
	return ok && globMatch(pat[1:], name[1:])
}
