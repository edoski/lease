package core

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// TmpDir is a step's TMPDIR, its mark: <root>/<key>/tmp/<step>/.
func TmpDir(root AbsPath, k Key, step string) AbsPath {
	return AbsPath(fmt.Sprintf("%s/%s/tmp/%s/", root, k, step))
}

// CallTmpDir is a call's TMPDIR: <root>/c/<call>/.
func CallTmpDir(root AbsPath, c CallID) AbsPath {
	return AbsPath(fmt.Sprintf("%s/c/%s/", root, c))
}

// MarkLabel is the label a driver writes on an object at birth.
func MarkLabel(m LeaseMark) string { return "lease.mark=" + string(m.ID) + "/" + m.Step }

// stepEnv is what lease adds to a step's environment, built from nothing:
// the frozen PATH, then the step's env, then TMPDIR, the mark, last (I2).
// The caller's login variables, frozen at get, follow PATH. A runtime reads
// the first TMPDIR, so the recipe's never comes first.
func stepEnv(s *State, l *Lease, st Step) []EnvVar {
	env := append([]EnvVar{{Key: "PATH", Value: Text(l.Plan.PATH)}}, l.Plan.Login...)
	var vars []EnvVar
	switch st := st.(type) {
	case Proc:
		vars = st.Env
	case Job:
		vars = st.Env
	default:
	}
	for _, v := range vars {
		if v.Key == "TMPDIR" { // guard:I2
			continue
		}
		if i := slices.IndexFunc(env, func(e EnvVar) bool { return e.Key == v.Key }); i >= 0 {
			env[i] = v
			continue
		}
		env = append(env, v)
	}
	return append(env, EnvVar{Key: "TMPDIR", Value: Text(string(TmpDir(l.Plan.Root, l.Key, st.StepName())))})
}

// cwdOf is where a step runs: its cwd inside the lease's checkout, or the
// lease's folder for a lease with no checkout.
func cwdOf(l *Lease, st Step) AbsPath {
	co := l.Plan.Source.Checkout
	if co == "" {
		return AbsPath(string(l.Plan.Root) + "/" + string(l.Key))
	}
	var rel RelPath
	switch st := st.(type) {
	case Proc:
		rel = st.Cwd
	case Job:
		rel = st.Cwd
	default:
	}
	if rel == "" {
		return co
	}
	return AbsPath(string(co) + "/" + string(rel))
}

// readyPort is the port a step's tcp or http probe dials: a number, or a
// port of the lease by name, claimed by now; 0 when it names none.
func readyPort(l *Lease, st Step) uint16 {
	var pr Probe = ProbeNone{}
	switch st := st.(type) {
	case Proc:
		pr = st.Ready
	case Job:
		pr = st.Ready
	default:
	}
	var name string
	switch pr := pr.(type) {
	case ProbeTCP:
		name = pr.Port
	case ProbeHTTP:
		name = pr.Port
	case ProbeNone, ProbeCmd:
		return 0
	}
	if n, err := strconv.Atoi(name); err == nil {
		if n > 0 && n < 65536 {
			return uint16(n)
		}
		return 0
	}
	for i, st := range l.Plan.Steps {
		if p, ok := st.(Port); ok && p.Name == name {
			if c, ok := l.Runs[i].(PortClaimed); ok {
				return c.Port
			}
		}
	}
	if a, ok := l.Added[name]; ok {
		if c, ok := a.Run.(PortClaimed); ok {
			return c.Port
		}
	}
	return 0
}

// expandStep expands a step's runtime templates: port, dir, out, need and
// lease.id. Get-time templates were expanded at freeze.
func expandStep(s *State, l *Lease, st Step) (Step, error) {
	x := expander{s: s, l: l}
	switch st := st.(type) {
	case Proc:
		st.Argv = x.words(st.Argv)
		st.Env = x.env(st.Env)
		st.Stop.Argv = x.words(st.Stop.Argv)
		st.Ready = x.probe(st.Ready)
		return st, x.err
	case Job:
		st.Argv = x.words(st.Argv)
		st.Env = x.env(st.Env)
		st.Stop.Argv = x.words(st.Stop.Argv)
		st.Output.File = x.word(st.Output.File)
		st.Ready = x.probe(st.Ready)
		return st, x.err
	case Template:
		st.Into = x.word(st.Into)
		st.Vars = x.env(st.Vars)
		return st, x.err
	case Object:
		st.Spec = x.json(st.Spec)
		return st, x.err
	case Dir, Port, Need:
		return st, nil
	}
	return st, nil
}

// json expands every string of a JSON document that is exactly one template,
// such as "${port.web}", escaped as JSON. Any other string, a shell's
// "${PORT}" inside a command included, is the user's and stays as written.
func (x *expander) json(b []byte) []byte {
	if len(b) == 0 {
		return b
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		if x.err == nil {
			x.err = fmt.Errorf("object spec: %w", err)
		}
		return b
	}
	out, _ := json.Marshal(x.value(v)) // decoded JSON always encodes
	return out
}

func (x *expander) value(v any) any {
	switch v := v.(type) {
	case string:
		if strings.HasPrefix(v, "${") && strings.IndexByte(v, '}') == len(v)-1 {
			seg, err := parseRef(v[2 : len(v)-1])
			if err != nil {
				x.fail(err)
				return v
			}
			return x.ref(seg)
		}
	case []any:
		for i := range v {
			v[i] = x.value(v[i])
		}
	case map[string]any:
		for k := range v {
			v[k] = x.value(v[k])
		}
	}
	return v
}

// expandExports is what get prints and run merges.
func expandExports(s *State, l *Lease) ([]EnvVar, error) {
	x := expander{s: s, l: l}
	out := []EnvVar{{Key: "LEASE", Value: Text(string(l.ID))}}
	for _, e := range l.Plan.Exports {
		out = append(out, EnvVar{Key: e.Key, Value: x.word(e.Value)})
	}
	return out, x.err
}

type expander struct {
	s     *State
	l     *Lease
	err   error
	depth int
}

func (x *expander) words(ws []Word) []Word {
	out := make([]Word, len(ws))
	for i, w := range ws {
		out[i] = x.word(w)
	}
	return out
}

// probe expands a cmd probe's argv; a tcp or http probe names its port step.
func (x *expander) probe(p Probe) Probe {
	if c, ok := p.(ProbeCmd); ok {
		return ProbeCmd{Argv: x.words(c.Argv)}
	}
	return p
}

func (x *expander) env(vs []EnvVar) []EnvVar {
	out := make([]EnvVar, len(vs))
	for i, v := range vs {
		out[i] = EnvVar{Key: v.Key, Value: x.word(v.Value)}
	}
	return out
}

// word is w with each reference resolved: literal text alone.
func (x *expander) word(w Word) Word {
	var b strings.Builder
	for _, s := range w {
		b.WriteString(x.ref(s))
	}
	return Text(b.String())
}

func (x *expander) fail(err error) {
	if x.err == nil {
		x.err = err
	}
}

// ref is what s resolves to now; "" and the expander's error when the
// lease has not made it yet, or the plan names what it lacks.
func (x *expander) ref(s Seg) string {
	v, err := x.lookup(s)
	if err != nil {
		x.fail(err)
	}
	return v
}

func (x *expander) lookup(s Seg) (string, error) {
	l := x.l
	switch s := s.(type) {
	case Lit:
		return string(s), nil
	case LeaseIDRef:
		return string(l.ID), nil
	case PortRef:
		for i, st := range l.Plan.Steps {
			if p, ok := st.(Port); ok && p.Name == s.Name {
				if c, ok := l.Runs[i].(PortClaimed); ok {
					return strconv.Itoa(int(c.Port)), nil
				}
				return "", fmt.Errorf("port %s is not claimed", s.Name)
			}
		}
		if a, ok := l.Added[s.Name]; ok {
			if c, ok := a.Run.(PortClaimed); ok {
				return strconv.Itoa(int(c.Port)), nil
			}
		}
		return "", fmt.Errorf("no port %s", s.Name)
	case DirRef:
		for i, st := range l.Plan.Steps {
			if d, ok := st.(Dir); ok && d.Name == s.Name {
				if m, ok := l.Runs[i].(DirMade); ok {
					return string(m.Path), nil
				}
				return "", fmt.Errorf("dir %s is not made", s.Name)
			}
		}
		return "", fmt.Errorf("no dir %s", s.Name)
	case OutRef:
		for _, run := range l.Runs {
			var out map[string]string
			switch run := run.(type) {
			case JobDone:
				out = run.Out
			case ObjectUp:
				out = run.Out
			default:
			}
			if v, ok := out[s.Key]; ok {
				return v, nil
			}
		}
		return "", fmt.Errorf("no job output %s", s.Key)
	case NeedRef:
		for i, st := range l.Plan.Steps {
			if n, ok := st.(Need); ok && n.Name == s.Alias {
				h, ok := l.Runs[i].(NeedHeld)
				c := x.s.Leases[h.ID]
				if !ok || c == nil || x.depth > 8 {
					return "", fmt.Errorf("need %s is not held", s.Alias)
				}
				sub := expander{s: x.s, l: c, depth: x.depth + 1}
				for _, e := range c.Plan.Exports {
					if e.Key == s.Key {
						v := sub.word(e.Value)
						return v.String(), sub.err
					}
				}
				return "", fmt.Errorf("need %s exports no %s", s.Alias, s.Key)
			}
		}
		return "", fmt.Errorf("no need %s", s.Alias)
	}
	return "", nil
}

// checkedPorts: every probed port and every exported loopback URL's port (I8).
func checkedPorts(s *State, l *Lease) []uint16 {
	var ports []uint16
	add := func(p uint16) {
		if p != 0 && !slices.Contains(ports, p) {
			ports = append(ports, p)
		}
	}
	claimed := func(name string) uint16 {
		for i, st := range l.Plan.Steps {
			if p, ok := st.(Port); ok && p.Name == name {
				if c, ok := l.Runs[i].(PortClaimed); ok {
					return c.Port
				}
			}
		}
		return 0
	}
	for _, st := range l.Plan.Steps {
		var pr Probe = ProbeNone{}
		switch st := st.(type) {
		case Proc:
			pr = st.Ready
		case Job:
			pr = st.Ready
		default:
		}
		switch pr := pr.(type) {
		case ProbeTCP:
			add(claimed(pr.Port))
		case ProbeHTTP:
			add(claimed(pr.Port))
		case ProbeNone, ProbeCmd:
		}
	}
	exports, _ := expandExports(s, l)
	for _, e := range exports {
		add(loopbackPort(e.Value.String()))
	}
	slices.Sort(ports)
	return ports
}

// loopbackPort finds 127.0.0.1:<port> or localhost:<port> in a value.
func loopbackPort(v string) uint16 {
	for _, host := range []string{"127.0.0.1:", "localhost:"} {
		i := strings.Index(v, host)
		if i < 0 {
			continue
		}
		digits := v[i+len(host):]
		n := 0
		for n < len(digits) && digits[n] >= '0' && digits[n] <= '9' {
			n++
		}
		if p, err := strconv.Atoi(digits[:n]); err == nil && p > 0 && p < 65536 {
			return uint16(p)
		}
	}
	return 0
}
