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
	"github.com/edoski/lease/kinds/container"
	"github.com/edoski/lease/kinds/pg"
	"github.com/edoski/lease/wire"
)

// planned is a get's frozen plan, made off the loop.
type planned struct {
	name, ident string
	plan        core.FrozenPlan
	asked       map[string]string
	inputs      map[string]core.Hash
	code        int // the exit code of a refusal; 0 is 2
}

var kinds = []string{"pg", "container"}

// planFor freezes the caller's recipe, or lowers a kind (§5.1, §5.2).
func (d *Daemon) planFor(r *wire.Request, name string, params map[string]string) (planned, error) {
	ctx := r.Ctx
	if ctx == nil {
		ctx = &wire.Context{}
	}
	if len(ctx.Bytes) > 0 {
		f, blob, err := d.recipeFile(ctx.Bytes)
		if err != nil {
			return planned{}, err
		}
		if _, ok := f.Recipes[r.Target]; ok {
			return d.freeze(f, blob, ctx, r.Target, name, params, r.Args)
		}
	}
	if slices.Contains(kinds, r.Target) {
		if len(r.Args) > 0 {
			return planned{}, fmt.Errorf("refused: bad params: %s passes no flags", r.Target)
		}
		if name == "" {
			name = r.Target
		}
		pl, err := d.lowerKind(r.Target, stringParams(params), core.AbsPath(ctx.Checkout), "", ctx.PATH, maxOf(r.Max))
		pl.name = name
		pl.plan.Login = loginOf(ctx.Login)
		return pl, err
	}
	if ctx.File == "" {
		where := ctx.Cwd
		if ctx.Checkout != "" {
			where = ctx.Checkout
		}
		return planned{}, fmt.Errorf("no-recipe: %s has no lease.toml at this commit; next: lease get pg major=17, or the repo's own tooling", where)
	}
	return planned{}, fmt.Errorf("no-recipe: %s has no recipe %s; next: lease ls, or a recipe of that file", ctx.File, r.Target)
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
func (d *Daemon) recipeFile(b []byte) (*core.RecipeFile, core.Hash, error) {
	sum := sha256.Sum256(b)
	blob := core.Hash(hex.EncodeToString(sum[:]))
	recipeMu.Lock()
	defer recipeMu.Unlock()
	if f, ok := d.recipes[blob]; ok {
		return f, blob, nil
	}
	f, err := core.ParseRecipes(b)
	if err != nil {
		if errors.Is(err, core.ErrContract) {
			return nil, "", fmt.Errorf("contract: %v; next: upgrade lease", err)
		}
		return nil, "", fmt.Errorf("refused: lease.toml: %v", err)
	}
	d.recipes[blob] = f
	return f, blob, nil
}

// freeze turns a recipe and a request into the lease's plan (§5.2).
func (d *Daemon) freeze(f *core.RecipeFile, blob core.Hash, ctx *wire.Context, recipe, name string, params map[string]string, args []string) (planned, error) {
	res := map[string]core.AbsPath{}
	for _, prog := range f.Programs(recipe) {
		p, err := look(prog, ctx.PATH, ctx.Cwd)
		if err != nil {
			return planned{}, fmt.Errorf("toolchain: %s is not on your PATH; next: install it, or fix PATH", prog)
		}
		res[prog] = p
	}
	plan, ident, err := f.Freeze(core.FreezeInput{
		Name: recipe, Params: params, Args: args, PATH: ctx.PATH, Resolve: res,
		Checkout: core.AbsPath(ctx.Checkout), Home: core.AbsPath(ctx.Home), Layout: d.p.Layout(), Login: loginOf(ctx.Login),
		Source: core.PlanSource{Path: core.AbsPath(ctx.File), Blob: blob, Checkout: core.AbsPath(ctx.Checkout), Head: ctx.Head},
	})
	if err != nil {
		line := err.Error()
		if !strings.Contains(line, ":") || strings.HasPrefix(line, "step ") || strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "env ") {
			line = "refused: " + line
		}
		return planned{}, errors.New(line)
	}
	if name == "" {
		name = recipe
	}
	pl := planned{name: name, ident: ident, plan: plan}
	pl.inputs, err = d.jobInputs(plan)
	return pl, err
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
func (d *Daemon) inputsOf(l *core.Lease, _ *wire.Context) map[string]core.Hash {
	in, _ := d.jobInputs(l.Plan)
	return in
}

// lowerKind lowers a pg or container request.
func (d *Daemon) lowerKind(kind string, params map[string]any, checkout core.AbsPath, family, pathEnv string, max time.Duration) (planned, error) {
	switch kind {
	case "pg":
		lw, err := pg.Lower(params, pg.Machine{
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
		if err != nil {
			var u *pg.Unsatisfiable
			if errors.As(err, &u) {
				return planned{code: wire.ExitMismatch}, err
			}
			return planned{}, prefixed(err)
		}
		return planned{ident: lw.Ident, plan: lw.Plan, asked: lw.Asked}, nil
	case "container":
		if d.ctr == nil {
			return planned{code: wire.ExitMismatch}, errors.New("unsatisfiable: no container engine on this machine; next: lease setup container")
		}
		raw, err := json.Marshal(params)
		if err != nil {
			return planned{}, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), max)
		defer cancel()
		lw, err := d.ctr.Lower(ctx, raw, checkout)
		if err != nil {
			c := container.CauseOf(err, "need")
			code := wire.ExitRefused
			if c.Kind == "mismatch" || strings.HasPrefix(c.Line, "unsatisfiable") {
				code = wire.ExitMismatch
			}
			return planned{code: code}, errors.New(c.Line)
		}
		return planned{ident: lw.Ident, plan: lw.Plan, asked: lw.Asked}, nil
	}
	return planned{}, fmt.Errorf("no-recipe: no kind %s", kind)
}

func prefixed(err error) error {
	s := err.Error()
	for _, p := range []string{"refused:", "unsatisfiable:", "socket path:", "toolchain:", "bad params:"} {
		if strings.HasPrefix(s, p) {
			if p == "bad params:" || p == "socket path:" {
				return errors.New("refused: " + s)
			}
			return err
		}
	}
	return errors.New("refused: " + s)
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
	plan := make(chan core.FrozenPlan, 1)
	d.post(func() {
		if l := d.exe.State().Leases[e.ID]; l != nil {
			plan <- l.Plan
			return
		}
		plan <- core.FrozenPlan{}
	})
	src := <-plan
	failed := func(kind string, err error) core.Input {
		out.Err = &core.Cause{Kind: kind, Line: err.Error()}
		return out
	}
	recipe := ""
	if l := strings.LastIndexByte(string(e.ID), '-'); l > 0 {
		recipe = string(e.ID)[:l]
	}
	switch t := e.Need.Of.(type) {
	case core.NeedRecipe:
		b, err := os.ReadFile(string(src.Source.Path))
		if err != nil {
			return failed("checkout-gone", fmt.Errorf("%s is gone since the lease started", src.Source.Path))
		}
		f, blob, err := d.recipeFile(b)
		if err != nil || blob != src.Source.Blob {
			return failed("need", fmt.Errorf("%s changed since the lease started; next: lease rm %s, then get it again", src.Source.Path, e.ID))
		}
		home, _ := os.UserHomeDir()
		ctx := &wire.Context{Cwd: string(src.Source.Checkout), Checkout: string(src.Source.Checkout), Head: src.Source.Head,
			File: string(src.Source.Path), PATH: src.PATH, Home: home, Login: loginMap(src.Login)}
		pl, err := d.freeze(f, blob, ctx, t.Recipe, e.Name, t.Params, nil)
		if err != nil {
			return failed("need", err)
		}
		out.Plan, out.Ident = pl.plan, pl.ident
		return out
	case core.NeedKind:
		var params map[string]any
		if err := json.Unmarshal(t.Params, &params); err != nil {
			return failed("need", err)
		}
		family := ""
		if src.Source.Checkout != "" {
			family = repoID(string(src.Source.Checkout)) + "#" + recipe + "." + e.Need.Name
		}
		pl, err := d.lowerKind(t.Kind, params, src.Source.Checkout, family, src.PATH, 10*time.Minute)
		if err != nil {
			kind := "need"
			if pl.code == wire.ExitMismatch {
				kind = "mismatch"
			}
			return failed(kind, err)
		}
		out.Plan, out.Ident, out.Asked = pl.plan, pl.ident, pl.asked
		out.Plan.Login = src.Login
		return out
	}
	return failed("need", errors.New("unknown need"))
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
