package daemon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kinds/pg"
	"github.com/edoski/lease/wire"
)

// planned is a get's frozen plan, made off the loop.
type planned struct {
	name, ident string
	plan        core.FrozenPlan
	asked       map[string]string
	inputs      map[string]core.Hash
}

var kinds = []string{"pg", "container"}

// planFor freezes the caller's recipe, or lowers a kind (§5.1, §5.2).
func (d *Daemon) planFor(r *wire.Request, name string, params map[string]string) (planned, *core.Refusal) {
	ctx := r.Ctx
	if ctx == nil {
		ctx = &wire.Context{}
	}
	if len(ctx.Bytes) > 0 {
		f, blob, rf := d.recipeFile(ctx.Bytes)
		if rf != nil {
			return planned{}, rf
		}
		if _, ok := f.Recipes[r.Target]; ok {
			return d.freeze(f, blob, ctx, r.Target, name, params, r.Args)
		}
	}
	if slices.Contains(kinds, r.Target) {
		if len(r.Args) > 0 {
			return planned{}, core.Refuse(core.ClassRefused, "bad params: %s passes no flags", r.Target)
		}
		if name == "" {
			name = r.Target
		}
		pl, rf := d.lowerKind(r.Target, stringParams(params), core.AbsPath(ctx.Checkout), "", ctx.PATH, maxOf(r.Max))
		pl.name = name
		pl.plan.Login = loginOf(ctx.Login)
		return pl, rf
	}
	if ctx.File == "" {
		where := ctx.Cwd
		if ctx.Checkout != "" {
			where = ctx.Checkout
		}
		return planned{}, &core.Refusal{Class: core.ClassNoRecipe, Cause: where + " has no lease.toml at this commit", Next: "lease get pg major=17, or the repo's own tooling"}
	}
	return planned{}, &core.Refusal{Class: core.ClassNoRecipe, Cause: ctx.File + " has no recipe " + r.Target, Next: "lease ls, or a recipe of that file"}
}

func maxOf(m float64) time.Duration {
	if m <= 0 {
		return DefaultMax
	}
	return time.Duration(m * float64(time.Second))
}

func stringParams(p map[string]string) map[string]any {
	out := map[string]any{}
	for k, v := range p {
		out[k] = v
	}
	return out
}

var recipeMu sync.Mutex

// recipeFile parses a lease.toml, cached by its content.
func (d *Daemon) recipeFile(b []byte) (*core.RecipeFile, core.Hash, *core.Refusal) {
	sum := sha256.Sum256(b)
	blob := core.Hash(hex.EncodeToString(sum[:]))
	recipeMu.Lock()
	defer recipeMu.Unlock()
	if f, ok := d.recipes[blob]; ok {
		return f, blob, nil
	}
	f, err := core.ParseRecipes(b)
	if err != nil {
		return nil, "", refusalOf(err, "lease.toml: ")
	}
	d.recipes[blob] = f
	return f, blob, nil
}

// freeze turns a recipe and a request into the lease's plan (§5.2).
func (d *Daemon) freeze(f *core.RecipeFile, blob core.Hash, ctx *wire.Context, recipe, name string, params map[string]string, args []string) (planned, *core.Refusal) {
	res := map[string]core.AbsPath{}
	for _, prog := range f.Programs(recipe) {
		p, err := look(prog, ctx.PATH, ctx.Cwd)
		if err != nil {
			return planned{}, &core.Refusal{Class: core.ClassToolchain, Cause: prog + " is not on your PATH", Next: "install it, or fix PATH"}
		}
		res[prog] = p
	}
	plan, ident, err := f.Freeze(core.FreezeInput{
		Name: recipe, Params: params, Args: args, PATH: ctx.PATH, Resolve: res,
		Checkout: core.AbsPath(ctx.Checkout), Home: core.AbsPath(ctx.Home), Layout: d.p.Layout(), Login: loginOf(ctx.Login),
		Source: core.PlanSource{Path: core.AbsPath(ctx.File), Blob: blob, Checkout: core.AbsPath(ctx.Checkout), Head: ctx.Head},
	})
	if err != nil {
		return planned{}, refusalOf(err, "")
	}
	if name == "" {
		name = recipe
	}
	pl := planned{name: name, ident: ident, plan: plan}
	if pl.inputs, err = d.jobInputs(plan); err != nil {
		return planned{}, core.Refuse(core.ClassRefused, "%v", err)
	}
	return pl, nil
}

// refusalOf is err as the refusal it is, or a refusal of class refused whose
// cause is err's text after prefix.
func refusalOf(err error, prefix string) *core.Refusal {
	var rf *core.Refusal
	if errors.As(err, &rf) {
		return rf
	}
	return core.Refuse(core.ClassRefused, "%s%v", prefix, err)
}

// jobInputs is each job's inputs hash now, from the stat cache.
func (d *Daemon) jobInputs(plan core.FrozenPlan) (map[string]core.Hash, error) {
	var out map[string]core.Hash
	for _, st := range plan.Steps {
		if j, ok := st.(core.Job); ok && len(j.Inputs) > 0 {
			h, err := d.inputs.hash(string(plan.Source.Checkout), j.Inputs)
			if err != nil {
				return nil, err
			}
			if out == nil {
				out = map[string]core.Hash{}
			}
			out[j.Name] = h
		}
	}
	return out, nil
}

// inputsOf is a use's inputs hashes: the lease's own checkout, read now.
func (d *Daemon) inputsOf(l *core.Lease) map[string]core.Hash {
	in, _ := d.jobInputs(l.Plan)
	return in
}

// lowerKind lowers a pg or container request.
func (d *Daemon) lowerKind(kind string, params map[string]any, checkout core.AbsPath, family, pathEnv string, max time.Duration) (planned, *core.Refusal) {
	switch kind {
	case "pg":
		lw, rf := pg.Lower(params, pg.Machine{
			Root: d.root, SocketLimit: d.p.Layout().SocketLimit, PATH: pathEnv, Checkout: checkout, Family: family,
			Toolchains: d.toolchains(),
			Look:       func(name string) (core.AbsPath, error) { return look(name, pathEnv, string(checkout)) },
			Inputs: func(globs []string) (core.Hash, error) {
				gs := make([]core.Glob, len(globs))
				for i, g := range globs {
					gs[i] = core.Glob(g)
				}
				return d.inputs.hash(string(checkout), gs)
			},
		})
		if rf != nil {
			return planned{}, rf
		}
		return planned{ident: lw.Ident, plan: lw.Plan, asked: lw.Asked}, nil
	case "container":
		if d.ctr == nil {
			return planned{}, &core.Refusal{Class: core.ClassUnsatisfiable, Cause: "no container engine on this machine", Next: "lease setup container"}
		}
		raw, _ := json.Marshal(params) // decoded from JSON or k=v words: it cannot fail
		ctx, cancel := context.WithTimeout(context.Background(), max)
		defer cancel()
		lw, rf := d.ctr.Lower(ctx, raw, checkout)
		if rf != nil {
			return planned{}, rf
		}
		return planned{ident: lw.Ident, plan: lw.Plan, asked: lw.Asked}, nil
	}
	return planned{}, core.Refuse(core.ClassNoRecipe, "no kind %s", kind)
}

// toolchains probes [pg.bin] once per daemon (docs/postgres.md).
func (d *Daemon) toolchains() map[string]pg.Toolchain {
	d.pgMu.Lock()
	defer d.pgMu.Unlock()
	if d.pgBins != nil {
		return d.pgBins
	}
	bins := d.cfg.PG.Bin
	if len(bins) == 0 {
		bins = defaultPGBins()
	}
	d.pgBins = map[string]pg.Toolchain{}
	for m, b := range bins {
		if tc, err := pg.Probe(m, core.AbsPath(b)); err == nil {
			d.pgBins[m] = tc
		} else {
			d.logf("[pg.bin] %s: %v", m, err)
		}
	}
	return d.pgBins
}

// lower is the Lower effect: a need step's or a client's need, made into a
// plan (§5.1).
func (d *Daemon) lower(e core.Lower) core.Input {
	out := core.Lowered{ID: e.ID, Index: e.Index, Added: e.Added, Req: e.Req, Key: newKey(d.root)}
	failed := func(rf *core.Refusal) core.Input {
		out.Err = rf
		return out
	}
	recipe := ""
	if l := strings.LastIndexByte(string(e.ID), '-'); l > 0 {
		recipe = string(e.ID)[:l]
	}
	switch t := e.Need.Of.(type) {
	case core.NeedRecipe:
		b, err := os.ReadFile(string(e.Source.Path))
		if err != nil {
			return failed(core.Refuse(core.ClassStartFailed, "%s is gone since the lease started", e.Source.Path))
		}
		f, blob, rf := d.recipeFile(b)
		if rf != nil || blob != e.Source.Blob {
			return failed(&core.Refusal{Class: core.ClassStartFailed, Cause: fmt.Sprintf("%s changed since the lease started", e.Source.Path), Next: fmt.Sprintf("lease rm %s, then get it again", e.ID)})
		}
		home, _ := os.UserHomeDir()
		ctx := &wire.Context{Cwd: string(e.Source.Checkout), Checkout: string(e.Source.Checkout), Head: e.Source.Head,
			File: string(e.Source.Path), PATH: e.PATH, Home: home, Login: loginMap(e.Login)}
		pl, rf := d.freeze(f, blob, ctx, t.Recipe, e.Name, t.Params, nil)
		if rf != nil {
			return failed(rf)
		}
		out.Plan, out.Ident = pl.plan, pl.ident
		return out
	case core.NeedKind:
		var params map[string]any
		if err := json.Unmarshal(t.Params, &params); err != nil {
			return failed(core.Refuse(core.ClassRefused, "params: %v", err))
		}
		family := ""
		if e.Source.Checkout != "" {
			family = repoID(string(e.Source.Checkout)) + "#" + recipe + "." + e.Need.Name
		}
		pl, rf := d.lowerKind(t.Kind, params, e.Source.Checkout, family, e.PATH, 10*time.Minute)
		if rf != nil {
			return failed(rf)
		}
		out.Plan, out.Ident, out.Asked = pl.plan, pl.ident, pl.asked
		out.Plan.Login = e.Login
		return out
	}
	return failed(core.Refuse(core.ClassStartFailed, "unknown need"))
}

// loginOf is the caller's login variables in the order steps get them.
func loginOf(m map[string]string) []core.EnvVar {
	var out []core.EnvVar
	for _, k := range wire.LoginVars {
		if v, ok := m[k]; ok {
			out = append(out, core.EnvVar{Key: k, Value: core.Word(v)})
		}
	}
	return out
}

func loginMap(vs []core.EnvVar) map[string]string {
	out := map[string]string{}
	for _, v := range vs {
		out[v.Key] = string(v.Value)
	}
	return out
}

var repoIDs sync.Map

// repoID names a checkout's repository the same in every worktree: its
// root commit (docs/postgres.md, Family).
func repoID(checkout string) string {
	if v, ok := repoIDs.Load(checkout); ok {
		return v.(string)
	}
	out, err := exec1("git", "-C", checkout, "rev-list", "--max-parents=0", "HEAD")
	id := strings.TrimSpace(strings.Split(out, "\n")[0])
	if err != nil || id == "" {
		id = "unknown"
	}
	repoIDs.Store(checkout, id)
	return id
}

// newKey is a fresh 5-character base32 key no folder under root uses.
func newKey(root core.AbsPath) core.Key {
	const b32 = "abcdefghijklmnopqrstuvwxyz234567"
	for {
		b := make([]byte, 5)
		rand.Read(b)
		for i := range b {
			b[i] = b32[int(b[i])%32]
		}
		if _, err := os.Lstat(filepath.Join(string(root), string(b))); errors.Is(err, os.ErrNotExist) {
			return core.Key(b)
		}
	}
}

// look resolves a program on the caller's PATH (I10).
func look(prog, pathEnv, cwd string) (core.AbsPath, error) {
	if strings.Contains(prog, "/") {
		p := prog
		if !filepath.IsAbs(p) {
			p = filepath.Join(cwd, p)
		}
		if isExec(p) {
			return core.AbsPath(p), nil
		}
		return "", fmt.Errorf("%s is not executable", p)
	}
	for _, dir := range filepath.SplitList(pathEnv) {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		if p := filepath.Join(dir, prog); isExec(p) {
			return core.AbsPath(p), nil
		}
	}
	return "", fmt.Errorf("%s not on PATH", prog)
}

func lookPath(prog string) (core.AbsPath, error) { return look(prog, os.Getenv("PATH"), "/") }

func isExec(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0
}

// ---------- the inputs stat cache ----------

// inputCache hashes the files a job's or template's inputs match, each
// file's hash cached by path, inode, size and mtime (§4.3), so a ready get
// rereads no unchanged file.
type inputCache struct {
	mu    sync.Mutex
	files map[string]fileHash
}

type fileHash struct {
	ino, size uint64
	mtime     int64
	sum       string
}

func newInputCache() *inputCache { return &inputCache{files: map[string]fileHash{}} }

// hash is one hash over every file the globs match under checkout, in path
// order: each path and its content's hash.
func (c *inputCache) hash(checkout string, globs []core.Glob) (core.Hash, error) {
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

func (c *inputCache) file(p string) (string, error) {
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
