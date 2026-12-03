package pg

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
)

// Step names in a pg lease's plan.
const (
	StepTemplate = "template"
	StepPostgres = "postgres"
	ClusterDir   = "pg" // the cluster's folder inside the data dir
)

// socketTail is the longest name Postgres makes in its socket folder.
const socketTail = len(".s.PGSQL.65535.lock")

// spec is what the template step's build reads (core.Template.Spec).
type spec struct {
	Major      string       `json:"major"`
	Bin        core.AbsPath `json:"bin"`
	User       string       `json:"user"`
	Password   string       `json:"password,omitempty"`
	Databases  []string     `json:"databases"` // the first is the template database
	Extensions []string     `json:"extensions,omitempty"`
	Comment    string       `json:"comment,omitempty"`
	Run        *run         `json:"run,omitempty"`
}

// run is a recipe's template command: argv[0] resolved at get, ${url} in
// Env expanded at build to the template database's URL.
type run struct {
	Argv []string      `json:"argv"`
	Env  []core.EnvVar `json:"env,omitempty"`
	Cwd  core.AbsPath  `json:"cwd"`
	Glob []string      `json:"inputs,omitempty"`
	Hash core.Hash     `json:"hash,omitempty"`
}

// Lower turns a pg request into its plan (docs/design.md §5.1): Dir scratch,
// Dir data, Dir sock, Port pg, the template's clone into data, and the
// postmaster, stopped by INT, ready when pg_isready answers. A request it
// cannot plan is refused: bad params, or unsatisfiable when the machine's
// packages cannot give it, naming the nearest request that works.
func (k *Kind) Lower(_ context.Context, params map[string]any, m kind.Machine) (kind.Lowered, *core.Refusal) {
	p, err := parse(params)
	if err != nil {
		return kind.Lowered{}, core.Refuse(core.ClassRefused, "%v", err)
	}
	tc, rf := pick(p, k.toolchains())
	if rf != nil {
		return kind.Lowered{}, rf
	}
	if n := len(m.Root) + 1 + 5 + 1 + len("sock") + 1 + socketTail; n > m.SocketLimit { // I11
		return kind.Lowered{}, core.Refuse(core.ClassRefused, "socket path: %s/<key>/sock plus %d bytes is %d, over %d", m.Root, socketTail, n, m.SocketLimit)
	}
	sp := spec{
		Major: tc.Major, Bin: tc.Bin, User: p.user, Password: p.password,
		Databases: p.databases, Extensions: p.extensions, Comment: p.comment,
	}
	if t := p.template; t != nil && len(t.run) > 0 {
		if m.Checkout == "" {
			return kind.Lowered{}, core.Refuse(core.ClassRefused, "bad params: a pg template's run needs a checkout")
		}
		exe, err := m.Look(t.run[0])
		if err != nil {
			return kind.Lowered{}, core.Refuse(core.ClassToolchain, "template run %s: %v", t.run[0], err)
		}
		r := &run{Argv: append([]string{string(exe)}, t.run[1:]...), Env: t.env, Cwd: m.Checkout, Glob: t.inputs}
		if t.cwd != "" {
			r.Cwd = core.AbsPath(string(m.Checkout) + "/" + t.cwd)
		}
		if len(t.inputs) > 0 {
			if r.Hash, err = m.Inputs(t.inputs); err != nil {
				return kind.Lowered{}, core.Refuse(core.ClassRefused, "template inputs: %v", err)
			}
		}
		sp.Run = r
	}
	b, _ := json.Marshal(sp) // strings and lists of them: it cannot fail
	key, family := keys(tc, sp, p.template, m.Family)

	first := p.databases[0]
	bin := string(tc.Bin)
	plan := core.FrozenPlan{
		Root: m.Root, PATH: m.PATH, SocketMax: socketTail,
		Resolved: map[string]string{
			"major":           tc.Major,
			"pg":              tc.Version,
			"extensions":      strings.Join(p.extensions, ","),
			"max_connections": strconv.Itoa(p.maxConn),
		},
		Steps: []core.Step{
			core.Dir{Name: "scratch", Class: core.Scratch},
			core.Dir{Name: "data", Class: core.Data},
			core.Dir{Name: "sock", Class: core.Scratch},
			core.Port{Name: "pg"},
			core.Template{
				Name: StepTemplate, Key: key, Family: family, Into: core.MustWord("${dir.data}"), Kind: KindName, Spec: b,
				Vars:        []core.EnvVar{{Key: "port", Value: core.MustWord("${port.pg}")}, {Key: "sock", Value: core.MustWord("${dir.sock}")}},
				ReadyWithin: p.readyWithin,
			},
			core.Proc{
				Name: StepPostgres, Exe: core.AbsPath(bin + "/postgres"),
				Argv: []core.Word{
					core.Text(bin + "/postgres"), core.Text("-D"), core.MustWord("${dir.data}/" + ClusterDir), core.Text("-p"), core.MustWord("${port.pg}"), core.Text("-k"), core.MustWord("${dir.sock}"),
					core.Text("-c"), core.Text("listen_addresses=127.0.0.1"), core.Text("-c"), core.Text("max_connections=" + strconv.Itoa(p.maxConn)),
				},
				Ready: core.ProbeCmd{Argv: []core.Word{
					core.Text(bin + "/pg_isready"), core.Text("-q"), core.Text("-h"), core.MustWord("${dir.sock}"), core.Text("-p"), core.MustWord("${port.pg}"), core.Text("-U"), core.Text(p.user), core.Text("-d"), core.Text(first),
				}},
				ReadyWithin: core.DefaultReadyWithin,
				StopSignal:  "INT", // a fast shutdown removes its own SysV ids (P2)
				StopGrace:   core.Seconds(StopGrace / time.Second),
				Kind:        KindName, // its SysV ids are recorded at ready (AtReady)
			},
		},
	}
	for _, ext := range p.extensions {
		plan.Resolved["ext."+ext] = tc.Ext[ext]
	}
	for _, db := range p.databases {
		plan.Exports = append(plan.Exports, core.Export{Key: "url." + db, Value: dbURLWord(p.user, p.password, db)})
	}
	plan.Exports = append(plan.Exports, core.Export{Key: "port", Value: core.MustWord("${port.pg}")}, core.Export{Key: "sock", Value: core.MustWord("${dir.sock}")})
	return kind.Lowered{Plan: plan, Ident: p.ident(), Asked: kind.Asked(p.asked, exact...)}, nil
}

// dbURLWord is a database's URL on the loopback address, its port the
// lease's pg port when the lease runs.
func dbURLWord(user, password, db string) core.Word {
	return core.Word{core.Lit(dbHost(user, password)), core.PortRef{Name: "pg"}, core.Lit("/" + db)}
}

// dbURL is a database's URL on the loopback address, which I8 checks.
func dbURL(user, password, port, db string) string {
	return dbHost(user, password) + port + "/" + db
}

// dbHost is a database URL up to its port.
func dbHost(user, password string) string {
	u := url.User(user)
	if password != "" {
		u = url.UserPassword(user, password)
	}
	return "postgres://" + u.String() + "@127.0.0.1:"
}

// keys: the content key is everything the template holds, and nothing of
// where it was asked from: the run as the recipe wrote it, its cwd inside
// the checkout, and the inputs' bytes, so every worktree of a repo shares
// one template. The family is the recipe and the toolchain's major, so a
// patch release or an edited recipe replaces its family's oldest template.
func keys(tc Toolchain, sp spec, t *template, recipe string) (core.Hash, string) {
	ext := map[string]string{}
	for _, e := range sp.Extensions {
		ext[e] = tc.Ext[e]
	}
	type run struct {
		Argv   []string      `json:"argv"`
		Env    []core.EnvVar `json:"env,omitempty"`
		Cwd    string        `json:"cwd,omitempty"`
		Inputs []string      `json:"inputs,omitempty"`
		Hash   core.Hash     `json:"hash,omitempty"`
	}
	var r *run
	if sp.Run != nil {
		r = &run{Argv: t.run, Env: t.env, Cwd: t.cwd, Inputs: t.inputs, Hash: sp.Run.Hash}
	}
	k, _ := json.Marshal(struct {
		V          int               `json:"v"`
		Version    string            `json:"version"`
		Ext        map[string]string `json:"ext"`
		User       string            `json:"user"`
		Password   string            `json:"password"`
		Databases  []string          `json:"databases"`
		Extensions []string          `json:"extensions"`
		Comment    string            `json:"comment"`
		Run        *run              `json:"run"`
	}{1, tc.Version, ext, sp.User, sp.Password, sp.Databases, sp.Extensions, sp.Comment, r})
	f, _ := json.Marshal([]string{"pg/1", tc.Major, string(tc.Bin), recipe})
	ks, fs := sha256.Sum256(k), sha256.Sum256(f)
	return core.Hash(hex.EncodeToString(ks[:16])), hex.EncodeToString(fs[:8])
}

// pick is the toolchain of the asked major with every asked extension, or
// the refusal that names what the machine's packages give.
func pick(p params, tcs map[string]Toolchain) (Toolchain, *core.Refusal) {
	has := func(tc Toolchain) bool {
		for _, e := range p.extensions {
			if _, ok := tc.Ext[e]; !ok {
				return false
			}
		}
		return true
	}
	if tc, ok := tcs[p.major]; ok && has(tc) {
		return tc, nil
	}
	var fit []string
	for m, tc := range tcs {
		if has(tc) {
			fit = append(fit, m)
		}
	}
	sort.Slice(fit, func(i, j int) bool { return num(fit[i]) < num(fit[j]) })
	with := ""
	if len(p.extensions) > 0 {
		with = " with " + strings.Join(p.extensions, ",")
	}
	asked := "pg major=" + p.major
	if len(p.extensions) > 0 {
		asked += " extensions=" + strings.Join(p.extensions, ",")
	}
	if len(fit) == 0 {
		return Toolchain{}, &core.Refusal{Class: core.ClassUnsatisfiable, Cause: asked + ": this machine's packages give no major" + with, Next: "lease setup pg " + p.major}
	}
	near := fit[0]
	for _, m := range fit {
		if math.Abs(float64(num(m)-num(p.major))) < math.Abs(float64(num(near)-num(p.major))) {
			near = m
		}
	}
	next := "lease get pg major=" + near
	if len(p.extensions) > 0 {
		next += " extensions=" + strings.Join(p.extensions, ",")
	}
	return Toolchain{}, &core.Refusal{Class: core.ClassUnsatisfiable, Cause: asked + ": this machine's packages give " + and(fit) + with, Next: next}
}

func num(s string) int { n, _ := strconv.Atoi(s); return n }

// and joins "17", "17 and 18", "16, 17 and 18".
func and(xs []string) string {
	if len(xs) == 1 {
		return xs[0]
	}
	return strings.Join(xs[:len(xs)-1], ", ") + " and " + xs[len(xs)-1]
}

// ---------- params ----------

// params is a parsed pg request. Lists are sorted where order means nothing;
// databases keep theirs, with the template database first.
type params struct {
	major       string
	extensions  []string
	user        string
	password    string
	databases   []string
	maxConn     int
	readyWithin core.Seconds // the template step's bound: its build, run included, or its clone
	comment     string
	template    *template
	asked       map[string]any // the exact fields as asked, for I9
}

type template struct {
	db     string
	run    []string
	inputs []string
	env    []core.EnvVar
	cwd    string
}

// ident is the lease's identity: every param, canonical.
func (p params) ident() string {
	s := "pg major=" + p.major
	if len(p.extensions) > 0 {
		s += " extensions=" + strings.Join(p.extensions, ",")
	}
	s += " user=" + p.user
	if p.password != "" {
		s += " password=" + p.password
	}
	s += " databases=" + strings.Join(p.databases, ",") + " max_connections=" + strconv.Itoa(p.maxConn)
	if p.readyWithin != core.DefaultReadyWithin {
		s += " ready_within=" + strconv.Itoa(int(p.readyWithin))
	}
	if p.comment != "" {
		s += " comment=" + strconv.Quote(p.comment)
	}
	if t := p.template; t != nil {
		b, _ := json.Marshal(struct {
			DB     string        `json:"db"`
			Run    []string      `json:"run,omitempty"`
			Inputs []string      `json:"inputs,omitempty"`
			Env    []core.EnvVar `json:"env,omitempty"`
			Cwd    string        `json:"cwd,omitempty"`
		}{t.db, t.run, t.inputs, t.env, t.cwd})
		s += " template=" + string(b)
	}
	return s
}

// ident is the only SQL name a request may use: unquoted, lower case.
var ident = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// exact are the params the plan must resolve to as asked (I9).
var exact = []string{"major", "extensions", "max_connections"}

var known = []string{"major", "extensions", "user", "password", "databases", "max_connections", "ready_within", "comment", "template"}

// parse reads a pg request: a recipe's table as JSON values, or the CLI's
// k=v words as strings, where a list is comma-separated.
func parse(in map[string]any) (params, error) {
	for k := range in {
		if !slices.Contains(known, k) {
			return params{}, fmt.Errorf("bad params: pg takes no %s", k)
		}
	}
	p := params{user: "postgres", maxConn: 100, readyWithin: core.DefaultReadyWithin, asked: map[string]any{}}
	major, ok, err := intParam(in, "major")
	if err != nil {
		return p, err
	}
	if !ok {
		return p, fmt.Errorf("bad params: pg needs major=")
	}
	p.major = strconv.Itoa(major)
	p.asked["major"] = p.major
	if p.extensions, err = listParam(in, "extensions"); err != nil {
		return p, err
	}
	sort.Strings(p.extensions)
	p.extensions = slices.Compact(p.extensions)
	for _, e := range p.extensions {
		if !ident.MatchString(e) {
			return p, fmt.Errorf("bad params: extension %q", e)
		}
	}
	if len(p.extensions) > 0 {
		p.asked["extensions"] = strings.Join(p.extensions, ",")
	}
	if v, ok := in["user"]; ok {
		if p.user, ok = v.(string); !ok || !ident.MatchString(p.user) {
			return p, fmt.Errorf("bad params: user %v: lower-case letters, digits and _", v)
		}
	}
	if v, ok := in["password"]; ok {
		if p.password, ok = v.(string); !ok || strings.ContainsAny(p.password, "\r\n") {
			return p, fmt.Errorf("bad params: password is not one line")
		}
	}
	if v, ok := in["comment"]; ok {
		if p.comment, ok = v.(string); !ok {
			return p, fmt.Errorf("bad params: comment is not a string")
		}
	}
	if n, ok, err := intParam(in, "max_connections"); err != nil {
		return p, err
	} else if ok {
		if n < 1 || n > 10000 {
			return p, fmt.Errorf("bad params: max_connections %d is outside 1 to 10000", n)
		}
		p.maxConn = n
		p.asked["max_connections"] = strconv.Itoa(n)
	}
	if n, ok, err := intParam(in, "ready_within"); err != nil {
		return p, err
	} else if ok {
		if n < 1 || n > int(core.MaxReadyWithin) { // I16, before Seconds (uint32) could wrap it
			return p, fmt.Errorf("bad params: ready_within %d is outside 1 to %d", n, core.MaxReadyWithin)
		}
		p.readyWithin = core.Seconds(n)
	}
	if p.databases, err = listParam(in, "databases"); err != nil {
		return p, err
	}
	if len(p.databases) == 0 {
		p.databases = []string{p.user}
	}
	for i, db := range p.databases {
		if !ident.MatchString(db) || slices.Contains(p.databases[:i], db) || slices.Contains(reserved, db) {
			return p, fmt.Errorf("bad params: database %q: lower-case letters, digits and _, each once, not template0 or template1", db)
		}
	}
	if v, ok := in["template"]; ok {
		t, err := parseTemplate(v)
		if err != nil {
			return p, err
		}
		i := slices.Index(p.databases, t.db)
		switch {
		case t.db == "":
			t.db = p.databases[0]
		case i < 0:
			return p, fmt.Errorf("bad params: template db %s is not in databases", t.db)
		default:
			p.databases = append([]string{t.db}, slices.Delete(slices.Clone(p.databases), i, i+1)...)
		}
		p.template = t
	}
	if i := slices.Index(p.databases, "postgres"); i > 0 { // initdb makes it; only the first may be it
		return p, fmt.Errorf("bad params: database postgres must come first, or not at all")
	}
	return p, nil
}

// reserved are databases every cluster has, which a request can't make.
var reserved = []string{"template0", "template1"}

func parseTemplate(v any) (*template, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("bad params: template is not a table")
	}
	t := &template{}
	for k, x := range m {
		var err error
		switch k {
		case "db":
			if t.db, ok = x.(string); !ok || !ident.MatchString(t.db) {
				return nil, fmt.Errorf("bad params: template db %v", x)
			}
		case "run":
			t.run, err = stringList(x, "template run")
		case "inputs":
			t.inputs, err = stringList(x, "template inputs")
		case "cwd":
			if t.cwd, ok = x.(string); !ok || strings.HasPrefix(t.cwd, "/") || slices.Contains(strings.Split(t.cwd, "/"), "..") {
				return nil, fmt.Errorf("bad params: template cwd %v: a path inside the checkout", x)
			}
		case "env":
			env, ok := x.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("bad params: template env is not a table")
			}
			for _, name := range slices.Sorted(maps.Keys(env)) {
				s, ok := env[name].(string)
				if !ok {
					return nil, fmt.Errorf("bad params: template env %s is not a string", name)
				}
				if name == "TMPDIR" {
					return nil, fmt.Errorf("bad params: template env TMPDIR is lease's mark")
				}
				t.env = append(t.env, core.EnvVar{Key: name, Value: core.Text(s)})
			}
		default:
			return nil, fmt.Errorf("bad params: template takes no %s", k)
		}
		if err != nil {
			return nil, err
		}
	}
	if len(t.run) == 0 && (len(t.inputs) > 0 || len(t.env) > 0 || t.cwd != "") {
		return nil, fmt.Errorf("bad params: template inputs, env and cwd need a run")
	}
	return t, nil
}

func intParam(in map[string]any, k string) (int, bool, error) {
	v, ok := in[k]
	if !ok {
		return 0, false, nil
	}
	switch v := v.(type) {
	case string:
		n, err := strconv.Atoi(v)
		if err == nil {
			return n, true, nil
		}
	case float64: // JSON
		if v == math.Trunc(v) && math.Abs(v) < 1<<31 {
			return int(v), true, nil
		}
	case int64: // TOML
		if v > -1<<31 && v < 1<<31 {
			return int(v), true, nil
		}
	case int:
		return v, true, nil
	}
	return 0, false, fmt.Errorf("bad params: %s=%v is not a whole number", k, v)
}

// listParam reads a list, or a comma-separated string from the CLI.
func listParam(in map[string]any, k string) ([]string, error) {
	v, ok := in[k]
	if !ok {
		return nil, nil
	}
	if s, ok := v.(string); ok {
		var out []string
		for _, x := range strings.Split(s, ",") {
			if x = strings.TrimSpace(x); x != "" {
				out = append(out, x)
			}
		}
		return out, nil
	}
	return stringList(v, k)
}

func stringList(v any, what string) ([]string, error) {
	xs, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("bad params: %s is not a list", what)
	}
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		s, ok := x.(string)
		if !ok {
			return nil, fmt.Errorf("bad params: %s holds %v, not a string", what, x)
		}
		out = append(out, s)
	}
	return out, nil
}
