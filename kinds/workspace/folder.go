package workspace

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/world"
)

// A workspace lease of key K lives in <Root>/K:
//
//	lease.json  its mark: the lease, the repo, the commit first checked out, and whether the checkout finished
//	keep        paths or globs relative to the checkout, one per line, that its removal must not lose
//	<base>/     the checkout
//
// A removal that would lose work moves the whole folder to
// <Root>/parked/<base>-K, with PARKED naming why. <Root>/.mirrors holds one
// bare mirror per repo, which every checkout of it clones from (hardlinked
// objects), and <Root>/.trash what a removal has not finished deleting.

// Mark is lease.json.
type Mark struct {
	ID    core.LeaseID `json:"id"`
	Step  string       `json:"step"`
	Repo  string       `json:"repo"`
	Ref   string       `json:"ref,omitempty"`
	Base  string       `json:"base"`
	Start string       `json:"start,omitempty"` // the commit first checked out, which the repo already holds
	Ready bool         `json:"ready"`
	Made  time.Time    `json:"made"`
}

const (
	markFile   = "lease.json"
	keepFile   = "keep"
	parkedFile = "PARKED"
	parkedDir  = "parked"
	trashDir   = ".trash"
)

func (k Kind) dir(key core.Key) string { return filepath.Join(k.Root, string(key)) }

func readMark(dir string) (Mark, error) {
	var m Mark
	b, err := os.ReadFile(filepath.Join(dir, markFile))
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("%s: %v", filepath.Join(dir, markFile), err)
	}
	return m, nil
}

func writeMark(dir string, m Mark) error {
	b, _ := json.MarshalIndent(m, "", "  ")
	tmp := filepath.Join(dir, markFile+".tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, markFile))
}

func (k Kind) up(key core.Key, m Mark) core.ObjectUp {
	dir := k.dir(key)
	return core.ObjectUp{H: core.DriverHandle{Driver: KindName, Version: Version, Ref: string(key)}, Running: true,
		Out: map[string]string{"path": filepath.Join(dir, m.Base), "keep": filepath.Join(dir, keepFile)}}
}

// StartObject makes the checkout, or finds the one an earlier start of the
// same lease finished and leaves it as it is: a resume never touches work.
// A checkout a crash cut short is made again. A failed start removes what
// it made; nothing in it was anyone's yet.
func (k Kind) StartObject(ctx context.Context, key core.Key, lm core.LeaseMark, raw []byte) (core.ObjectUp, *kind.Failed) {
	var s Spec
	if err := json.Unmarshal(raw, &s); err != nil {
		return core.ObjectUp{}, failed(core.KindJob, nil, "workspace spec: %v", err)
	}
	k.sweep()
	dir := k.dir(key)
	m, err := readMark(dir)
	switch {
	case err == nil && m.ID != lm.ID:
		return core.ObjectUp{}, failed(core.KindJob, nil, "%s holds the checkout of %s", dir, m.ID)
	case err == nil && m.Ready:
		return k.up(key, m), nil
	case err == nil, errors.Is(err, fs.ErrNotExist):
		if err := k.remove(dir); err != nil { // a start a crash cut short, or a folder of nothing
			return core.ObjectUp{}, failed(core.KindJob, nil, "clear %s: %v", dir, err)
		}
	default:
		return core.ObjectUp{}, failed(core.KindJob, nil, "%v", err)
	}
	m = Mark{ID: lm.ID, Step: lm.Step, Repo: s.Repo, Ref: s.Ref, Base: Base(s.Repo), Made: time.Now().UTC()}
	if err := k.make(dir, m, s.Keep); err != nil {
		return core.ObjectUp{}, failed(core.KindJob, nil, "%v", err)
	}
	g := k.git(s.PATH)
	start, f := g.checkout(ctx, k.Root, s, filepath.Join(dir, m.Base))
	if f == nil {
		m.Start, m.Ready = start, true
		if err := writeMark(dir, m); err != nil {
			f = failed(core.KindJob, nil, "%v", err)
		}
	}
	if f != nil {
		if err := k.remove(dir); err != nil {
			f.Cause.Line += "; and its removal: " + err.Error()
		}
		return core.ObjectUp{}, f
	}
	return k.up(key, m), nil
}

// make makes dir with its mark and keep file whole: built beside it, then
// renamed in, so a folder of a lease always carries its mark.
func (k Kind) make(dir string, m Mark, keep []string) error {
	tmp := filepath.Join(k.Root, ".new-"+filepath.Base(dir))
	if err := removeAll(tmp); err != nil {
		return err
	}
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	text := strings.Join(keep, "\n")
	if text != "" {
		text += "\n"
	}
	err := writeMark(tmp, m)
	if err == nil {
		err = os.WriteFile(filepath.Join(tmp, keepFile), []byte(text), 0o644)
	}
	if err == nil {
		err = os.Rename(tmp, dir)
	}
	if err != nil {
		removeAll(tmp)
	}
	return err
}

// StopObject keeps the checkout: a shed workspace is the same folder.
func (Kind) StopObject(context.Context, core.Key, core.LeaseMark) error { return nil }

// DestroyObject removes the lease's checkout, or parks it.
func (k Kind) DestroyObject(ctx context.Context, key core.Key, m core.LeaseMark) error {
	return k.reap(ctx, key, m.ID)
}

// DestroyLease is DestroyObject for the lease's one step.
func (k Kind) DestroyLease(ctx context.Context, key core.Key, id core.LeaseID) error {
	return k.reap(ctx, key, id)
}

// Leftovers names every marked checkout as its lease's live step, so a
// restarted daemon keeps it up instead of making it again.
func (k Kind) Leftovers(_ context.Context, in world.Leftovers) (world.Leftovers, error) {
	ents, err := os.ReadDir(k.Root)
	if errors.Is(err, fs.ErrNotExist) {
		return in, nil
	}
	if err != nil {
		return in, err
	}
	out := world.Leftovers{Leases: map[core.Key][]string{}, Calls: slices.Clone(in.Calls)}
	for key, steps := range in.Leases {
		out.Leases[key] = slices.Clone(steps)
	}
	for _, e := range ents {
		key, ok := core.ParseKey(e.Name())
		if !ok || !e.IsDir() {
			continue
		}
		m, err := readMark(k.dir(key))
		if err != nil || m.Step == "" || !strings.HasSuffix(string(m.ID), "-"+string(key)) {
			continue
		}
		if !slices.Contains(out.Leases[key], m.Step) {
			out.Leases[key] = append(out.Leases[key], m.Step)
		}
	}
	return out, nil
}

// reap removes the checkout of lease id, by its reread mark (I3), when
// nothing in it would be lost; else it parks it. Either way the lease goes.
func (k Kind) reap(ctx context.Context, key core.Key, id core.LeaseID) error {
	k.sweep()
	dir := k.dir(key)
	m, err := readMark(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // never made, or removed by an earlier try
	}
	if err != nil {
		return err
	}
	if m.ID != id {
		return nil // another lease's
	}
	why, err := k.unsafe(ctx, dir, m)
	if err != nil {
		why = append(why, err.Error())
	}
	if len(why) == 0 {
		return k.remove(dir)
	}
	to, err := k.park(dir, key, m, why)
	if err != nil {
		return err
	}
	k.Logf("workspace %s parked at %s: %s", id, to, strings.Join(why, "; "))
	return nil
}

// unsafe lists what removing the checkout would lose: kept paths, and what
// git holds that no remote has. A checkout never finished holds nothing.
func (k Kind) unsafe(ctx context.Context, dir string, m Mark) ([]string, error) {
	ws := filepath.Join(dir, m.Base)
	if !m.Ready {
		return nil, nil
	}
	if _, err := os.Stat(ws); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var why []string
	if kept := keptPaths(dir, ws); len(kept) > 0 {
		why = append(why, "kept: "+list(kept))
	}
	g := k.git("")
	lost, err := g.unsaved(ctx, ws, m.Start)
	return append(why, lost...), err
}

// keptPaths are the keep file's paths and globs that match something.
func keptPaths(dir, ws string) []string {
	f, err := os.Open(filepath.Join(dir, keepFile))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		p := strings.TrimSpace(sc.Text())
		if p == "" || strings.HasPrefix(p, "#") || !keepable(p) {
			continue
		}
		matches, _ := filepath.Glob(filepath.Join(ws, p))
		for _, x := range matches {
			rel, _ := filepath.Rel(ws, x)
			if !slices.Contains(out, rel) {
				out = append(out, rel)
			}
		}
	}
	return out
}

// list is up to three items and a count of the rest.
func list(xs []string) string {
	if len(xs) <= 3 {
		return strings.Join(xs, ", ")
	}
	return strings.Join(xs[:3], ", ") + fmt.Sprintf(" and %d more", len(xs)-3)
}

// park moves the lease's folder whole to <Root>/parked, with PARKED.
func (k Kind) park(dir string, key core.Key, m Mark, why []string) (string, error) {
	note := fmt.Sprintf("lease %s\nrepo %s\nparked %s\n", m.ID, m.Repo, time.Now().UTC().Format(time.RFC3339))
	for _, w := range why {
		note += "why " + w + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, parkedFile), []byte(note), 0o644); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(k.Root, parkedDir), 0o755); err != nil {
		return "", err
	}
	to := filepath.Join(k.Root, parkedDir, m.Base+"-"+string(key))
	return to, os.Rename(dir, to)
}

// remove deletes dir: renamed into .trash first, so a removal a crash cuts
// short never leaves half a checkout where a lease's would be.
func (k Kind) remove(dir string) error {
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	trash := filepath.Join(k.Root, trashDir)
	if err := os.MkdirAll(trash, 0o755); err != nil {
		return err
	}
	to := filepath.Join(trash, fmt.Sprintf("%s-%d", filepath.Base(dir), time.Now().UnixNano()))
	if err := os.Rename(dir, to); err != nil {
		return err
	}
	return removeAll(to)
}

// sweep finishes removals a crash cut short.
func (k Kind) sweep() {
	ents, _ := os.ReadDir(filepath.Join(k.Root, trashDir))
	for _, e := range ents {
		removeAll(filepath.Join(k.Root, trashDir, e.Name()))
	}
}

// removeAll is os.RemoveAll, which also removes folders made read-only
// (Go's module cache makes its own so).
func removeAll(p string) error {
	if err := os.RemoveAll(p); err == nil {
		return nil
	}
	filepath.WalkDir(p, func(q string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			os.Chmod(q, 0o755)
		}
		return nil
	})
	return os.RemoveAll(p)
}

// Parked is one parked checkout, as lease doctor names it.
type Parked struct {
	Path string   // the parked folder
	ID   string   // the lease it was
	Why  []string // what removing it would have lost
}

// ParkedIn lists root's parked checkouts.
func ParkedIn(root string) ([]Parked, error) {
	ents, err := os.ReadDir(filepath.Join(root, parkedDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Parked
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		p := Parked{Path: filepath.Join(root, parkedDir, e.Name())}
		b, _ := os.ReadFile(filepath.Join(p.Path, parkedFile))
		for _, line := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(line, "why "); ok {
				p.Why = append(p.Why, v)
			} else if v, ok := strings.CutPrefix(line, "lease "); ok {
				p.ID = v
			}
		}
		out = append(out, p)
	}
	return out, nil
}
