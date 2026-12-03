// Package plan makes a lease's frozen plan, off the daemon's loop: it
// freezes a caller's recipe, lowers a kind through the registry, resolves
// programs on the caller's PATH, and hashes a job's inputs (§5.1, §5.2).
// It reads no state; the daemon passes what a plan needs.
package plan

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/wire"
)

// Planner makes plans. Safe for concurrent use: the daemon calls it off its
// loop.
type Planner struct {
	root    core.AbsPath
	kinds   *kind.Registry
	layout  core.Layout
	inputs  *Inputs
	recipes recipeCache
	repos   sync.Map // a checkout -> its repository's id (repoID)
}

// New is a planner of the leases under root, lowering the kinds of reg.
func New(root core.AbsPath, reg *kind.Registry, layout core.Layout, inputs *Inputs) *Planner {
	return &Planner{root: root, kinds: reg, layout: layout, inputs: inputs, recipes: recipeCache{files: map[core.Hash]*core.RecipeFile{}}}
}

// Planned is a get's frozen plan.
type Planned struct {
	Name, Ident string
	Plan        core.FrozenPlan
	Asked       map[string]string
	Inputs      map[string]core.Hash
}

// For freezes the caller's recipe, or lowers a kind, bounded by max
// (§5.1, §5.2).
func (d *Planner) For(r *wire.Request, name string, params map[string]string, max time.Duration) (Planned, *core.Refusal) {
	ctx := r.Ctx
	if ctx == nil {
		ctx = &wire.Context{}
	}
	if len(ctx.Bytes) > 0 {
		f, blob, rf := d.recipeFile(ctx.Bytes)
		if rf != nil {
			return Planned{}, rf
		}
		if _, ok := f.Recipes[r.Target]; ok {
			return d.freeze(f, blob, ctx, r.Target, name, params, r.Args)
		}
	}
	if _, ok := d.kinds.Kind(r.Target); ok {
		if len(r.Args) > 0 {
			return Planned{}, core.Refuse(core.ClassRefused, "bad params: %s passes no flags", r.Target)
		}
		if name == "" {
			name = r.Target
		}
		pl, rf := d.lowerKind(r.Target, stringParams(params), core.AbsPath(ctx.Checkout), "", ctx.PATH, max)
		pl.Name = name
		pl.Plan.Login = loginOf(ctx.Login)
		return pl, rf
	}
	if ctx.File == "" {
		where := ctx.Cwd
		if ctx.Checkout != "" {
			where = ctx.Checkout
		}
		return Planned{}, &core.Refusal{Class: core.ClassNoRecipe, Cause: where + " has no lease.toml at this commit",
			Next: "lease get <" + strings.Join(d.kinds.Names(), "|") + "> k=v…, or the repo's own tooling"}
	}
	return Planned{}, &core.Refusal{Class: core.ClassNoRecipe, Cause: ctx.File + " has no recipe " + r.Target, Next: "lease ls, or a recipe of that file"}
}

func stringParams(p map[string]string) map[string]any {
	out := map[string]any{}
	for k, v := range p {
		out[k] = v
	}
	return out
}

// recipeCache is the lease.toml files parsed so far, by their content.
type recipeCache struct {
	mu    sync.Mutex
	files map[core.Hash]*core.RecipeFile
}

// recipeFile parses a lease.toml, cached by its content.
func (d *Planner) recipeFile(b []byte) (*core.RecipeFile, core.Hash, *core.Refusal) {
	sum := sha256.Sum256(b)
	blob := core.Hash(hex.EncodeToString(sum[:]))
	c := &d.recipes
	c.mu.Lock()
	defer c.mu.Unlock()
	if f, ok := c.files[blob]; ok {
		return f, blob, nil
	}
	f, err := core.ParseRecipes(b)
	if err != nil {
		return nil, "", refusalOf(err, "lease.toml: ")
	}
	c.files[blob] = f
	return f, blob, nil
}

// freeze turns a recipe and a request into the lease's plan (§5.2).
func (d *Planner) freeze(f *core.RecipeFile, blob core.Hash, ctx *wire.Context, recipe, name string, params map[string]string, args []string) (Planned, *core.Refusal) {
	res := map[string]core.AbsPath{}
	for _, prog := range f.Programs(recipe) {
		p, err := look(prog, ctx.PATH, ctx.Cwd)
		if err != nil {
			return Planned{}, &core.Refusal{Class: core.ClassToolchain, Cause: prog + " is not on your PATH", Next: "install it, or fix PATH"}
		}
		res[prog] = p
	}
	plan, ident, err := f.Freeze(core.FreezeInput{
		Name: recipe, Params: params, Args: args, PATH: ctx.PATH, Resolve: res,
		Checkout: core.AbsPath(ctx.Checkout), Home: core.AbsPath(ctx.Home), Layout: d.layout, Login: loginOf(ctx.Login),
		Source: core.PlanSource{Path: core.AbsPath(ctx.File), Blob: blob, Checkout: core.AbsPath(ctx.Checkout), Head: ctx.Head},
	})
	if err != nil {
		return Planned{}, refusalOf(err, "")
	}
	if name == "" {
		name = recipe
	}
	pl := Planned{Name: name, Ident: ident, Plan: plan}
	if pl.Inputs, err = d.jobInputs(plan); err != nil {
		return Planned{}, core.Refuse(core.ClassRefused, "%v", err)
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
func (d *Planner) jobInputs(plan core.FrozenPlan) (map[string]core.Hash, error) {
	var out map[string]core.Hash
	for _, st := range plan.Steps {
		if j, ok := st.(core.Job); ok && len(j.Inputs) > 0 {
			h, err := d.inputs.Hash(string(plan.Source.Checkout), j.Inputs)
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

// InputsOf is a use's inputs hashes: the lease's own checkout, read now.
func (d *Planner) InputsOf(l *core.Lease) map[string]core.Hash {
	in, _ := d.jobInputs(l.Plan)
	return in
}

// lowerKind lowers a request of a compiled-in kind (§5.1).
func (d *Planner) lowerKind(name string, params map[string]any, checkout core.AbsPath, family, pathEnv string, max time.Duration) (Planned, *core.Refusal) {
	k, ok := d.kinds.Kind(name)
	if !ok {
		return Planned{}, core.Refuse(core.ClassNoRecipe, "no kind %s", name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), max)
	defer cancel()
	lw, rf := k.Lower(ctx, params, kind.Machine{
		Root: d.root, SocketLimit: d.layout.SocketLimit, PATH: pathEnv, Checkout: checkout, Family: family,
		Look: func(prog string) (core.AbsPath, error) { return look(prog, pathEnv, string(checkout)) },
		Inputs: func(globs []string) (core.Hash, error) {
			gs := make([]core.Glob, len(globs))
			for i, g := range globs {
				gs[i] = core.Glob(g)
			}
			return d.inputs.Hash(string(checkout), gs)
		},
	})
	if rf != nil {
		return Planned{}, rf
	}
	return Planned{Ident: lw.Ident, Plan: lw.Plan, Asked: lw.Asked}, nil
}

// Lower runs the Lower effect: a need step's or a client's need, made into
// a plan (§5.1).
func (d *Planner) Lower(e core.Lower) core.Input {
	out := core.Lowered{ID: e.ID, Index: e.Index, Added: e.Added, Req: e.Req, Key: NewKey(d.root)}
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
		out.Plan, out.Ident = pl.Plan, pl.Ident
		return out
	case core.NeedKind:
		var params map[string]any
		if err := json.Unmarshal(t.Params, &params); err != nil {
			return failed(core.Refuse(core.ClassRefused, "params: %v", err))
		}
		family := ""
		if e.Source.Checkout != "" {
			family = d.repoID(string(e.Source.Checkout)) + "#" + recipe + "." + e.Need.Name
		}
		pl, rf := d.lowerKind(t.Kind, params, e.Source.Checkout, family, e.PATH, 10*time.Minute)
		if rf != nil {
			return failed(rf)
		}
		out.Plan, out.Ident, out.Asked = pl.Plan, pl.Ident, pl.Asked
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

// repoID names a checkout's repository the same in every worktree: its
// root commit (kind.Machine.Family).
func (d *Planner) repoID(checkout string) string {
	if v, ok := d.repos.Load(checkout); ok {
		return v.(string)
	}
	out, err := exec.Command("git", "-C", checkout, "rev-list", "--max-parents=0", "HEAD").Output()
	id := strings.TrimSpace(strings.Split(string(out), "\n")[0])
	if err != nil || id == "" {
		id = "unknown"
	}
	d.repos.Store(checkout, id)
	return id
}

// NewKey is a fresh 5-character base32 key no folder under root uses.
func NewKey(root core.AbsPath) core.Key {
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

func isExec(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0
}
