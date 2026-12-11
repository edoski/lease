package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// Contract is the one lease.toml major this core reads (§5.2).
const Contract = 1

const (
	DefaultReadyWithin Seconds = 600
	MaxReadyWithin     Seconds = 3600
	MaxStopWithin      Seconds = 60
)

// RecipeFile is a parsed lease.toml.
type RecipeFile struct {
	Recipes map[string]Recipe
	Place   []PlaceEntry // by name: the commands that may run on a peer (docs/placement.md)
}

// PlaceEntry is one [place.<name>] of a lease.toml: a command that may run
// on a peer machine, and what it needs there. A command no entry matches
// runs here.
type PlaceEntry struct {
	Name    string
	Match   []string          // the command's words, globs, as the heavy guard reads them (cmdmatch.Match)
	Tools   map[string]string // tool → the version prefix it needs on the peer: "9", "24."
	Prepare string            // a shell line run there first, in the checkout: its dependencies
	With    []string          // inputs outside git it reads, relative to the checkout
	Fetch   []string          // artefacts brought back, relative to the checkout
}

type Recipe struct {
	Name       string
	Summary    string
	Args       bool              // args = "pass"
	Params     map[string]string // default, or "required"
	Dirs       []string
	Ports      []Port
	SocketTail int
	Needs      []NeedDecl
	Env        []Setting
	Export     []Setting
	Steps      []StepDecl
}

// Setting is a recipe's env or export entry as written, before its
// templates are parsed at freeze.
type Setting struct{ Key, Value string }

// NeedDecl is one `needs` entry: a recipe of this file, or a kind's table.
type NeedDecl struct {
	Alias  string
	Recipe string
	Kind   string
	Params map[string]any
}

type StepDecl struct {
	Proc        bool
	Name        string
	Run         []string
	Cwd         string
	Env         []Setting
	Ready       string
	ReadyWithin int
	Stop        []string
	StopWithin  int
	Inputs      []string
	Leaves      bool
	Converges   bool
	Output      OutputKind
	OutputFile  string // OutputFile's file, as written
	StopSignal  string
}

type tomlFile struct {
	Lease  *int                  `toml:"lease"`
	Recipe map[string]tomlRecipe `toml:"recipe"`
	Place  map[string]PlaceDecl  `toml:"place"`
}

// PlaceDecl is a [place.<name>] as written: in a lease.toml, or in machine
// config's [place.run.<name>] (docs/placement.md).
type PlaceDecl struct {
	Match   string            `toml:"match"`
	Tools   map[string]string `toml:"tools"`
	Prepare string            `toml:"prepare"`
	With    []string          `toml:"with"`
	Fetch   []string          `toml:"fetch"`
}

type tomlRecipe struct {
	Summary    string                    `toml:"summary"`
	Args       string                    `toml:"args"`
	Params     map[string]string         `toml:"params"`
	Dirs       []string                  `toml:"dirs"`
	Ports      any                       `toml:"ports"`
	SocketTail int                       `toml:"socket_tail"`
	Needs      map[string]map[string]any `toml:"needs"`
	Env        map[string]string         `toml:"env"`
	Export     map[string]string         `toml:"export"`
	Step       []tomlStep                `toml:"step"`
}

type tomlStep struct {
	Proc        string            `toml:"proc"`
	Job         string            `toml:"job"`
	Run         []string          `toml:"run"`
	Cwd         string            `toml:"cwd"`
	Env         map[string]string `toml:"env"`
	Ready       string            `toml:"ready"`
	ReadyWithin int               `toml:"ready_within"`
	Stop        []string          `toml:"stop"`
	StopWithin  int               `toml:"stop_within"`
	Inputs      []string          `toml:"inputs"`
	Leaves      *bool             `toml:"leaves"`
	Converges   *bool             `toml:"converges"`
	Output      any               `toml:"output"`
	StopSignal  string            `toml:"stop_signal"`
}

// contract refuses a lease.toml this core cannot read: another major, or a
// key it does not know.
func contract(format string, a ...any) *Refusal {
	rf := Refuse(ClassContract, format, a...)
	rf.Next = "upgrade lease"
	return rf
}

// ParseRecipes parses a lease.toml's bytes. Unknown keys and any major but
// Contract are refused, as a *Refusal of class contract.
func ParseRecipes(b []byte) (*RecipeFile, error) {
	var f tomlFile
	md, err := toml.Decode(string(b), &f)
	if err != nil {
		return nil, fmt.Errorf("lease.toml: %w", err)
	}
	if f.Lease == nil {
		return nil, contract("lease.toml has no `lease = %d`", Contract)
	}
	if *f.Lease != Contract {
		return nil, contract("lease.toml says lease = %d, this lease reads %d", *f.Lease, Contract)
	}
	for _, k := range md.Undecoded() {
		// ports, needs and output are free-form tables, checked below
		free := len(k) > 3 && k[0] == "recipe" && (k[2] == "ports" || k[2] == "needs" || k[2] == "step" && k[3] == "output")
		if !free {
			return nil, contract("lease.toml key %s is unknown", k)
		}
	}
	out := &RecipeFile{Recipes: map[string]Recipe{}}
	for name, tr := range f.Recipe {
		r, err := parseRecipe(name, tr)
		if err != nil {
			return nil, fmt.Errorf("recipe %s: %w", name, err)
		}
		out.Recipes[name] = r
	}
	place, err := ParsePlaces(f.Place)
	if err != nil {
		return nil, err
	}
	out.Place = place
	return out, nil
}

// ParsePlaces checks and reads place entries, by name.
func ParsePlaces(m map[string]PlaceDecl) ([]PlaceEntry, error) {
	var out []PlaceEntry
	for _, name := range slices.Sorted(maps.Keys(m)) {
		e, err := parsePlace(name, m[name])
		if err != nil {
			return nil, fmt.Errorf("place %s: %w", name, err)
		}
		out = append(out, e)
	}
	return out, nil
}

func parsePlace(name string, tp PlaceDecl) (PlaceEntry, error) {
	e := PlaceEntry{Name: name, Match: strings.Fields(tp.Match), Tools: tp.Tools, Prepare: tp.Prepare, With: tp.With, Fetch: tp.Fetch}
	if !validName(name) {
		return e, fmt.Errorf("bad name %q", name)
	}
	if len(e.Match) == 0 {
		return e, errors.New("match names no command")
	}
	for _, w := range e.Match {
		if _, err := path.Match(w, ""); err != nil {
			return e, fmt.Errorf("match %q: %v", tp.Match, err)
		}
	}
	for t := range e.Tools {
		if !validName(t) {
			return e, fmt.Errorf("bad tool name %q", t)
		}
	}
	for _, p := range append(slices.Clone(e.With), e.Fetch...) {
		if p == "" || path.IsAbs(p) || path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../") {
			return e, fmt.Errorf("%q is not a clean path inside the checkout", p)
		}
	}
	return e, nil
}

func parseRecipe(name string, tr tomlRecipe) (Recipe, error) {
	if !validName(name) {
		return Recipe{}, fmt.Errorf("bad recipe name %q", name)
	}
	r := Recipe{Name: name, Summary: tr.Summary, Params: tr.Params, Dirs: tr.Dirs, SocketTail: tr.SocketTail}
	switch tr.Args {
	case "":
	case "pass":
		r.Args = true
	default:
		return r, fmt.Errorf("args = %q; only \"pass\"", tr.Args)
	}
	ports, err := parsePorts(tr.Ports)
	if err != nil {
		return r, err
	}
	r.Ports = ports
	for _, alias := range slices.Sorted(maps.Keys(tr.Needs)) {
		t := tr.Needs[alias]
		d := NeedDecl{Alias: alias, Params: map[string]any{}}
		for k, v := range t {
			switch k {
			case "recipe":
				d.Recipe, _ = v.(string)
			case "use":
				d.Kind, _ = v.(string)
			default:
				d.Params[k] = v
			}
		}
		if (d.Recipe == "") == (d.Kind == "") {
			return r, fmt.Errorf("need %s: exactly one of recipe or use", alias)
		}
		r.Needs = append(r.Needs, d)
	}
	r.Env = envOf(tr.Env)
	for _, k := range slices.Sorted(maps.Keys(tr.Export)) {
		r.Export = append(r.Export, Setting{Key: k, Value: tr.Export[k]})
	}
	for _, ts := range tr.Step {
		d, err := parseStep(ts)
		if err != nil {
			return r, err
		}
		r.Steps = append(r.Steps, d)
	}
	return r, nil
}

func parsePorts(v any) ([]Port, error) {
	var ports []Port
	switch v := v.(type) {
	case nil:
	case []any:
		for _, x := range v {
			n, ok := x.(string)
			if !ok {
				return nil, fmt.Errorf("ports: %v is not a name", x)
			}
			ports = append(ports, Port{Name: n})
		}
	case map[string]any:
		for _, n := range slices.Sorted(maps.Keys(v)) {
			p := Port{Name: n}
			t, ok := v[n].(map[string]any)
			f, fixed := t["fixed"].(int64)
			if !ok || !fixed || len(t) != 1 || f < 1 || f > 65535 {
				return nil, fmt.Errorf("port %s: want { fixed = <1-65535> }", n)
			}
			p.Fixed = uint16(f)
			ports = append(ports, p)
		}
	default:
		return nil, fmt.Errorf("ports: a list of names or a table")
	}
	for _, p := range ports {
		if !validName(p.Name) {
			return nil, fmt.Errorf("bad port name %q", p.Name)
		}
	}
	return ports, nil
}

func parseStep(ts tomlStep) (StepDecl, error) {
	d := StepDecl{
		Run: ts.Run, Cwd: ts.Cwd, Env: envOf(ts.Env), Ready: ts.Ready, ReadyWithin: ts.ReadyWithin,
		Stop: ts.Stop, StopWithin: ts.StopWithin, Inputs: ts.Inputs, StopSignal: ts.StopSignal, Converges: true,
	}
	switch {
	case ts.Proc != "" && ts.Job == "":
		d.Proc, d.Name = true, ts.Proc
	case ts.Job != "" && ts.Proc == "":
		d.Name = ts.Job
	default:
		return d, fmt.Errorf("a step is exactly one of proc or job")
	}
	if !validName(d.Name) {
		return d, fmt.Errorf("bad step name %q", d.Name)
	}
	if len(d.Run) == 0 {
		return d, fmt.Errorf("step %s has no run", d.Name)
	}
	if ts.Leaves != nil {
		if d.Proc {
			return d, fmt.Errorf("step %s: leaves is for jobs", d.Name)
		}
		d.Leaves = *ts.Leaves
	}
	if ts.Converges != nil {
		if !d.Leaves {
			return d, fmt.Errorf("step %s: converges is for launchers", d.Name)
		}
		d.Converges = *ts.Converges
	}
	if d.Proc && (len(d.Inputs) > 0 || ts.Output != nil) {
		return d, fmt.Errorf("step %s: inputs and output are for jobs", d.Name)
	}
	if !d.Proc && d.StopSignal != "" {
		return d, fmt.Errorf("step %s: stop_signal is for procs", d.Name)
	}
	switch o := ts.Output.(type) {
	case nil:
	case string:
		if o != "json" {
			return d, fmt.Errorf("step %s: output = %q", d.Name, o)
		}
		d.Output = OutputJSON
	case map[string]any:
		f, ok := o["file"].(string)
		if !ok || len(o) != 1 {
			return d, fmt.Errorf("step %s: output = { file = … }", d.Name)
		}
		d.Output, d.OutputFile = OutputFile, f
	default:
		return d, fmt.Errorf("step %s: output is \"json\" or { file }", d.Name)
	}
	return d, nil
}

func envOf(m map[string]string) []Setting {
	var out []Setting
	for _, k := range slices.Sorted(maps.Keys(m)) {
		out = append(out, Setting{Key: k, Value: m[k]})
	}
	return out
}

// validName: a folder, port or step name that cannot leave the lease folder (I14).
func validName(n string) bool {
	if n == "" || n == "." || n == ".." || len(n) > 64 {
		return false
	}
	for _, c := range n {
		ok := c == '-' || c == '_' || c == '.' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if !ok {
			return false
		}
	}
	return true
}

// ---------- freezing ----------

// FreezeInput is what the CLI read at get: the request, its PATH and the
// absolute path of every program, resolved on that PATH.
type FreezeInput struct {
	Name     string
	Params   map[string]string
	Args     []string
	PATH     string
	Resolve  map[string]AbsPath // argv[0] word → absolute path
	Checkout AbsPath
	Home     AbsPath
	Layout   Layout
	Source   PlanSource
	Login    []EnvVar // HOME, USER, LOGNAME, SHELL, LANG, LC_ALL, TZ as the caller had them
}

// Programs lists every argv[0] a recipe runs, for the CLI to resolve.
func (f *RecipeFile) Programs(name string) []string {
	r := f.Recipes[name]
	var out []string
	add := func(argv []string) {
		if len(argv) > 0 && !slices.Contains(out, argv[0]) {
			out = append(out, argv[0])
		}
	}
	for _, s := range r.Steps {
		add(s.Run)
		add(s.Stop)
	}
	return out
}

// Freeze turns a recipe and a request into the lease's immutable plan, and
// the lease's identity. Every bound, name and template is checked here. A
// recipe the file lacks is a *Refusal of class no-recipe.
func (f *RecipeFile) Freeze(in FreezeInput) (FrozenPlan, string, error) {
	r, ok := f.Recipes[in.Name]
	if !ok {
		return FrozenPlan{}, "", Refuse(ClassNoRecipe, "%s", in.Name)
	}
	fz := freezer{r: r, in: in, params: map[string]string{}}
	return fz.freeze()
}

type freezer struct {
	r      Recipe
	in     FreezeInput
	params map[string]string
	ports  []string
	dirs   []string
	needs  []string
}

func (fz *freezer) freeze() (FrozenPlan, string, error) {
	r, in := fz.r, fz.in
	for k := range in.Params {
		if _, ok := r.Params[k]; !ok {
			return FrozenPlan{}, "", fmt.Errorf("bad params: %s takes no %s", r.Name, k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(r.Params)) {
		v, given := in.Params[k]
		if !given {
			if r.Params[k] == "required" {
				return FrozenPlan{}, "", fmt.Errorf("bad params: %s needs %s=", r.Name, k)
			}
			v = r.Params[k]
		}
		fz.params[k] = v
	}
	if len(in.Args) > 0 && !r.Args {
		return FrozenPlan{}, "", fmt.Errorf("bad params: %s passes no flags", r.Name)
	}
	ident := r.Name
	for _, k := range slices.Sorted(maps.Keys(fz.params)) {
		ident += " " + k + "=" + fz.params[k]
	}
	for _, a := range in.Args {
		ident += " " + a
	}

	src := in.Source
	src.Recipe = r.Name
	plan := FrozenPlan{
		Source: src, Root: in.Layout.Root, PATH: in.PATH, Login: in.Login, SocketMax: r.SocketTail,
		Resolved: map[string]string{},
	}
	dirs := append([]Dir{{Name: "scratch", Class: Scratch}}, nil...)
	for _, d := range r.Dirs {
		if !validName(d) { // guard:I14
			return FrozenPlan{}, "", fmt.Errorf("bad dir %q: a name inside the lease folder", d)
		}
		dirs = append(dirs, Dir{Name: d, Class: Data})
	}
	for _, d := range dirs {
		// <root>/<key>/<dir>/ plus the longest socket name a runtime makes there
		n := len(in.Layout.Root) + 1 + 5 + 1 + len(d.Name) + 1 + r.SocketTail
		if n > in.Layout.SocketLimit { // guard:I11
			return FrozenPlan{}, "", fmt.Errorf("socket path: %s/<key>/%s plus %d bytes is %d, over %d", in.Layout.Root, d.Name, r.SocketTail, n, in.Layout.SocketLimit)
		}
		fz.dirs = append(fz.dirs, d.Name)
		plan.Steps = append(plan.Steps, d)
	}
	for _, p := range r.Ports {
		fz.ports = append(fz.ports, p.Name)
		plan.Steps = append(plan.Steps, p)
	}
	for _, n := range r.Needs {
		fz.needs = append(fz.needs, n.Alias)
		step, err := fz.need(n)
		if err != nil {
			return FrozenPlan{}, "", err
		}
		plan.Steps = append(plan.Steps, step)
	}
	for _, v := range r.Env {
		w, err := fz.word(v.Value)
		if err != nil {
			return FrozenPlan{}, "", fmt.Errorf("env %s: %w", v.Key, err)
		}
		plan.Env = append(plan.Env, EnvVar{Key: v.Key, Value: w})
	}
	names := map[string]bool{}
	for _, d := range r.Steps {
		if names[d.Name] {
			return FrozenPlan{}, "", fmt.Errorf("step %s twice", d.Name)
		}
		names[d.Name] = true
		step, err := fz.step(d, plan.Resolved)
		if err != nil {
			return FrozenPlan{}, "", fmt.Errorf("step %s: %w", d.Name, err)
		}
		plan.Steps = append(plan.Steps, step)
	}
	for _, e := range r.Export {
		v, err := fz.word(e.Value)
		if err != nil {
			return FrozenPlan{}, "", fmt.Errorf("export %s: %w", e.Key, err)
		}
		plan.Exports = append(plan.Exports, Export{Key: e.Key, Value: v})
	}
	return plan, ident, nil
}

func (fz *freezer) need(n NeedDecl) (Need, error) {
	if n.Recipe != "" {
		ps := map[string]string{}
		for k, v := range n.Params {
			s, ok := v.(string)
			if !ok {
				return Need{}, fmt.Errorf("need %s: param %s is not a string", n.Alias, k)
			}
			w, err := fz.word(s)
			if err != nil {
				return Need{}, err
			}
			ps[k] = w.String()
		}
		return Need{Name: n.Alias, Of: NeedRecipe{Recipe: n.Recipe, Params: ps}}, nil
	}
	b, err := json.Marshal(n.Params)
	if err != nil {
		return Need{}, fmt.Errorf("need %s: %w", n.Alias, err)
	}
	return Need{Name: n.Alias, Of: NeedKind{Kind: n.Kind, Params: b}}, nil
}

func (fz *freezer) step(d StepDecl, resolved map[string]string) (Step, error) {
	argv, err := fz.argv(d.Run)
	if err != nil {
		return nil, err
	}
	exe, err := fz.exe(argv[0].String(), resolved)
	if err != nil {
		return nil, err
	}
	env := []EnvVar{}
	for _, v := range append(slices.Clone(fz.r.Env), d.Env...) {
		w, err := fz.word(v.Value)
		if err != nil {
			return nil, fmt.Errorf("env %s: %w", v.Key, err)
		}
		if i := slices.IndexFunc(env, func(e EnvVar) bool { return e.Key == v.Key }); i >= 0 {
			env[i].Value = w
			continue
		}
		env = append(env, EnvVar{Key: v.Key, Value: w})
	}
	within := Seconds(max(d.ReadyWithin, 0))
	if within == 0 { // guard:I16
		within = DefaultReadyWithin
	}
	if within > MaxReadyWithin { // guard:I16
		return nil, fmt.Errorf("ready_within %d is over %d", within, MaxReadyWithin)
	}
	probe, err := fz.probe(d.Ready)
	if err != nil {
		return nil, err
	}
	hook, err := fz.hook(d, resolved)
	if err != nil {
		return nil, err
	}
	if d.Proc {
		sig, err := ParseSignal(d.StopSignal)
		if err != nil {
			return nil, err
		}
		return Proc{Name: d.Name, Exe: exe, Argv: argv, Cwd: RelPath(d.Cwd), Env: env, Ready: probe, ReadyWithin: within, Stop: hook, StopSignal: sig}, nil
	}
	out := OutputSpec{Kind: d.Output}
	if out.Kind == OutputFile {
		if out.File, err = fz.word(d.OutputFile); err != nil {
			return nil, err
		}
	}
	var inputs []Glob
	for _, g := range d.Inputs {
		inputs = append(inputs, Glob(g))
	}
	return Job{Name: d.Name, Exe: exe, Argv: argv, Cwd: RelPath(d.Cwd), Env: env, Inputs: inputs, Leaves: d.Leaves,
		Converges: d.Converges, Output: out, Ready: probe, ReadyWithin: within, Stop: hook}, nil
}

// exe is argv[0]'s absolute path, resolved by the CLI at get (I10).
func (fz *freezer) exe(argv0 string, resolved map[string]string) (AbsPath, error) {
	p, ok := fz.in.Resolve[argv0]
	if !ok || !strings.HasPrefix(string(p), "/") { // guard:I10
		return "", fmt.Errorf("toolchain: %s is not on the caller's PATH", argv0)
	}
	resolved["tool."+argv0] = string(p)
	return p, nil
}

func (fz *freezer) hook(d StepDecl, resolved map[string]string) (Hook, error) {
	if len(d.Stop) == 0 {
		return Hook{}, nil
	}
	argv, err := fz.argv(d.Stop)
	if err != nil {
		return Hook{}, err
	}
	exe, err := fz.exe(argv[0].String(), resolved)
	if err != nil {
		return Hook{}, err
	}
	argv[0] = Text(string(exe))
	within := Seconds(max(d.StopWithin, 0))
	if within == 0 {
		within = MaxStopWithin
	}
	if within > MaxStopWithin {
		return Hook{}, fmt.Errorf("stop_within %d is over %d", within, MaxStopWithin)
	}
	return Hook{Argv: argv, Within: within}, nil
}

// probe is the step's ready word, its tcp or http port one of the recipe's.
func (fz *freezer) probe(s string) (Probe, error) {
	pr, err := ParseProbe(s)
	if err != nil {
		return nil, err
	}
	port := ""
	switch pr := pr.(type) {
	case ProbeTCP:
		port = pr.Port
	case ProbeHTTP:
		port = pr.Port
	case ProbeCmd:
		for i, w := range pr.Argv {
			if pr.Argv[i], err = fz.word(w.String()); err != nil {
				return nil, err
			}
		}
		return pr, nil
	case ProbeNone:
		return pr, nil
	}
	if !slices.Contains(fz.ports, port) {
		return nil, fmt.Errorf("ready %q names no port", s)
	}
	return pr, nil
}

// argv expands get-time templates; a word that is exactly ${args} becomes
// the passed flags, zero or more words.
func (fz *freezer) argv(run []string) ([]Word, error) {
	var out []Word
	for _, w := range run {
		if w == "${args}" {
			out = append(out, Texts(fz.in.Args...)...)
			continue
		}
		x, err := fz.word(w)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("run expands to nothing")
	}
	return out, nil
}

// word parses s, once: get-time templates become their text, and each
// run-time one a reference to something this recipe declares.
func (fz *freezer) word(s string) (Word, error) {
	var w Word
	err := scanTemplates(s, func(t string) { w = w.add(Lit(t)) }, func(ref string) error {
		head, rest, _ := strings.Cut(ref, ".")
		switch {
		case ref == "checkout":
			w = w.add(Lit(fz.in.Checkout))
			return nil
		case ref == "home":
			w = w.add(Lit(fz.in.Home))
			return nil
		case ref == "args":
			w = w.add(Lit(strings.Join(fz.in.Args, " ")))
			return nil
		case head == "param":
			v, ok := fz.params[rest]
			if !ok {
				return fmt.Errorf("${%s} names no param", ref)
			}
			w = w.add(Lit(v))
			return nil
		}
		seg, err := parseRef(ref)
		if err != nil || !fz.declares(seg) {
			return fmt.Errorf("${%s} names nothing this recipe declares", ref)
		}
		w = w.add(seg)
		return nil
	})
	if err != nil {
		if errors.Is(err, errUnclosed) {
			return nil, fmt.Errorf("unclosed template in %q", s)
		}
		return nil, err
	}
	return w, nil
}

// declares: the recipe declares what ref names.
func (fz *freezer) declares(ref Seg) bool {
	switch r := ref.(type) {
	case PortRef:
		return slices.Contains(fz.ports, r.Name)
	case DirRef:
		return slices.Contains(fz.dirs, r.Name)
	case NeedRef:
		return slices.Contains(fz.needs, r.Alias)
	case OutRef, LeaseIDRef:
		return true
	case Lit:
	}
	return false
}
