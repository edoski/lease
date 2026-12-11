package journal

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/edoski/lease/core"
)

// The wire shape of a record. Every sealed interface is a union tagged by
// its variant's name; a nil interface is the empty tag. OwnerURI travels as
// its string.

type union struct {
	T string          `json:"t,omitempty"`
	V json.RawMessage `json:"v,omitempty"`
}

type wRec struct {
	L  *wLease      `json:"l,omitempty"`
	C  *wCall       `json:"c,omitempty"`
	TL core.LeaseID `json:"tl,omitempty"`
	TC core.CallID  `json:"tc,omitempty"`
}

// The wire structs' tags are the names lease-journal/1 was first written
// with; a core type inside a record travels under its Go field names, so
// renaming one changes the format (testdata/v1.journal holds it).

type wLease struct {
	ID      core.LeaseID      `json:"ID"`
	Name    string            `json:"Name"`
	Owner   string            `json:"Owner"`
	Ident   string            `json:"Ident"`
	Key     core.Key          `json:"Key"`
	Holds   []union           `json:"Holds"`
	Plan    wPlan             `json:"Plan"`
	Runs    []union           `json:"Runs"`
	Added   map[string]wAdded `json:"Added"`
	State   union             `json:"State"`
	Epoch   uint64            `json:"Epoch"`
	LastUse core.Instant      `json:"LastUse"`
}

type wPlan struct {
	Source    core.PlanSource   `json:"Source"`
	Root      core.AbsPath      `json:"Root"`
	Resolved  map[string]string `json:"Resolved"`
	PATH      string            `json:"PATH"`
	Steps     []union           `json:"Steps"`
	Env       []core.EnvVar     `json:"Env,omitempty"`
	Login     []core.EnvVar     `json:"Login,omitempty"`
	Exports   []core.Export     `json:"Exports"`
	SocketMax int               `json:"SocketMax"`
}

type wAdded struct {
	Step union `json:"Step"`
	Run  union `json:"Run"`
}

type wCall struct {
	ID       core.CallID     `json:"ID"`
	CLI      core.ProcHandle `json:"CLI"`
	Owner    string          `json:"Owner"`
	Admitted core.CallID     `json:"Admitted"`
	Exec     core.LeaseID    `json:"Exec"`
	Uses     []core.LeaseID  `json:"Uses"`
	Ports    []uint16        `json:"Ports"`
	Quiet    union           `json:"Quiet"` // the Admission; its name from when quiet was the only class
	Stuck    *core.Cause     `json:"Stuck,omitempty"`
	Opened   core.Instant    `json:"Opened,omitempty"`
	Work     string          `json:"Work,omitempty"`
	Slot     *core.Slot      `json:"Slot,omitempty"`
	StopCLI  bool            `json:"StopCLI,omitempty"`
	CPU      core.Milli      `json:"CPU,omitempty"`
	Mem      core.Bytes      `json:"Mem,omitempty"`
}

// A Proc, Job or Need with its interface field replaced by a union; the
// outer field shadows the embedded one in encoding/json.
type wProc struct {
	core.Proc
	Ready union `json:"Ready"`
}
type wJob struct {
	core.Job
	Ready union `json:"Ready"`
}
type wNeed struct {
	core.Need
	Of union `json:"Of"`
}

func tag(t string, v any) union {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("journal: %s does not encode: %v", t, err)) // only plain data reaches here
	}
	return union{T: t, V: b}
}

// encode is one record's payload: a JournalLease, a JournalCall or a Tombstone.
func encode(e core.Effect) []byte {
	var w wRec
	switch e := e.(type) {
	case core.JournalLease:
		w.L = leaseOut(&e.Lease)
	case core.JournalCall:
		w.C = callOut(&e.Call)
	case core.Tombstone:
		w.TL, w.TC = e.Lease, e.Call
	case core.AskOwners, core.StartStep, core.StopStep, core.DeleteStep, core.RemoveLease, core.Lower,
		core.CheckListeners, core.StartAdded, core.StopAdded, core.StartExec, core.StopCall, core.Reply:
		panic(fmt.Sprintf("journal: %T is not a record", e))
	}
	b, err := json.Marshal(w)
	if err != nil {
		panic(fmt.Sprintf("journal: record does not encode: %v", err))
	}
	return b
}

func ownerOut(o core.OwnerURI) string {
	if o.IsZero() {
		return ""
	}
	return o.String()
}

func ownerIn(s string) (core.OwnerURI, error) {
	if s == "" {
		return core.OwnerURI{}, nil
	}
	return core.ParseOwner(s)
}

func leaseOut(l *core.Lease) *wLease {
	w := &wLease{
		ID: l.ID, Name: l.Name, Owner: ownerOut(l.Owner), Ident: l.Ident, Key: l.Key,
		Plan:  planOut(l.Plan),
		State: stateOut(l.State), Epoch: l.Epoch, LastUse: l.LastUse,
	}
	for h := range l.Holds {
		w.Holds = append(w.Holds, holderOut(h))
	}
	slices.SortFunc(w.Holds, func(a, b union) int { // a fixed order: records are byte-for-byte deterministic
		if c := cmpStr(a.T, b.T); c != 0 {
			return c
		}
		return cmpStr(string(a.V), string(b.V))
	})
	if l.Runs != nil {
		w.Runs = make([]union, len(l.Runs))
		for i, r := range l.Runs {
			w.Runs[i] = runOut(r)
		}
	}
	if l.Added != nil {
		w.Added = make(map[string]wAdded, len(l.Added))
		for n, a := range l.Added {
			w.Added[n] = wAdded{Step: stepOut(a.Step), Run: runOut(a.Run)}
		}
	}
	return w
}

func cmpStr(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func planOut(p core.FrozenPlan) wPlan {
	w := wPlan{Source: p.Source, Root: p.Root, Resolved: p.Resolved, PATH: p.PATH, Env: p.Env, Login: p.Login, Exports: p.Exports, SocketMax: p.SocketMax}
	if p.Steps != nil {
		w.Steps = make([]union, len(p.Steps))
		for i, s := range p.Steps {
			w.Steps[i] = stepOut(s)
		}
	}
	return w
}

func callOut(c *core.Call) *wCall {
	return &wCall{
		ID: c.ID, CLI: c.CLI, Owner: ownerOut(c.Owner), Admitted: c.Admitted, Exec: c.Exec,
		Uses: c.Uses, Ports: c.Ports, Quiet: admissionOut(c.Admission), Stuck: c.Stuck, Opened: c.Opened, Work: c.Work,
		Slot: c.Slot, StopCLI: c.StopCLI, CPU: c.CPU, Mem: c.Mem,
	}
}

func holderOut(h core.Holder) union {
	switch h := h.(type) {
	case core.HeldByOwner:
		return tag("owner", ownerOut(h.URI))
	case core.HeldByLease:
		return tag("lease", h.ID)
	case core.HeldByCall:
		return tag("call", h.ID)
	}
	return union{}
}

func stateOut(s core.LeaseState) union {
	switch s := s.(type) {
	case core.Starting:
		return tag("starting", s)
	case core.Checking:
		return tag("checking", s)
	case core.Ready:
		return tag("ready", s)
	case core.Degraded:
		return tag("degraded", s)
	case core.Failed:
		return tag("failed", s)
	case core.Shedding:
		return tag("shedding", s)
	case core.SheddingAdded:
		return tag("shedding-added", s)
	case core.Shed:
		return tag("shed", s)
	case core.Deleting:
		return tag("deleting", s)
	case core.Removing:
		return tag("removing", s)
	}
	return union{}
}

func stepOut(s core.Step) union {
	switch s := s.(type) {
	case core.Dir:
		return tag("dir", s)
	case core.Port:
		return tag("port", s)
	case core.Proc:
		return tag("proc", wProc{Proc: s, Ready: probeOut(s.Ready)})
	case core.Job:
		return tag("job", wJob{Job: s, Ready: probeOut(s.Ready)})
	case core.Object:
		return tag("object", s)
	case core.Need:
		return tag("need", wNeed{Need: s, Of: targetOut(s.Of)})
	case core.Template:
		return tag("template", s)
	}
	return union{}
}

func probeOut(p core.Probe) union {
	switch p := p.(type) {
	case core.ProbeNone:
		return tag("none", p)
	case core.ProbeTCP:
		return tag("tcp", p)
	case core.ProbeHTTP:
		return tag("http", p)
	case core.ProbeCmd:
		return tag("cmd", p)
	}
	return union{}
}

func targetOut(t core.NeedTarget) union {
	switch t := t.(type) {
	case core.NeedRecipe:
		return tag("recipe", t)
	case core.NeedKind:
		return tag("kind", t)
	}
	return union{}
}

func runOut(r core.StepRun) union {
	switch r := r.(type) {
	case core.NotYet:
		return tag("notyet", r)
	case core.DirMade:
		return tag("dir", r)
	case core.PortClaimed:
		return tag("port", r)
	case core.ProcUp:
		return tag("up", r)
	case core.ProcDown:
		return tag("down", r)
	case core.JobDone:
		return tag("done", r)
	case core.ObjectUp:
		return tag("object", r)
	case core.NeedHeld:
		return tag("need", r)
	case core.Cloned:
		return tag("cloned", r)
	case core.Lost:
		return tag("lost", r)
	}
	return union{}
}

func admissionOut(a core.Admission) union {
	switch a := a.(type) {
	case core.Light:
		return tag("none", a)
	case core.QuietWaiting:
		return tag("waiting", a)
	case core.QuietHeld:
		return tag("held", a)
	}
	return union{}
}

// ---------- decoding ----------

// decode parses one record's payload back into its effect.
func decode(b []byte) (core.Effect, error) {
	var w wRec
	if err := strict(b, &w); err != nil {
		return nil, err
	}
	switch {
	case w.L != nil:
		l, err := leaseIn(w.L)
		return core.JournalLease{Lease: l}, err
	case w.C != nil:
		c, err := callIn(w.C)
		return core.JournalCall{Call: c}, err
	case w.TL != "" || w.TC != "":
		return core.Tombstone{Lease: w.TL, Call: w.TC}, nil
	}
	return nil, fmt.Errorf("an empty record")
}

// strict is json.Unmarshal that refuses a field the target lacks: a record
// naming a field this release does not know was written by a newer one, or
// under a renamed core field, and zero-filling it would lose what it held.
func strict(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.More() {
		return errors.New("data after the record")
	}
	return nil
}

// as decodes a union's value into a variant of type T.
func as[T any](u union) (T, error) {
	var v T
	err := strict(u.V, &v)
	return v, err
}

func leaseIn(w *wLease) (core.Lease, error) {
	owner, err := ownerIn(w.Owner)
	if err != nil {
		return core.Lease{}, err
	}
	l := core.Lease{
		ID: w.ID, Name: w.Name, Owner: owner, Ident: w.Ident, Key: w.Key,
		Holds: make(map[core.Holder]struct{}, len(w.Holds)), Added: make(map[string]core.Added, len(w.Added)),
		Epoch: w.Epoch, LastUse: w.LastUse,
	}
	for _, u := range w.Holds {
		h, err := holderIn(u)
		if err != nil {
			return l, err
		}
		l.Holds[h] = struct{}{}
	}
	if l.Plan, err = planIn(w.Plan); err != nil {
		return l, err
	}
	if w.Runs != nil {
		l.Runs = make([]core.StepRun, len(w.Runs))
		for i, u := range w.Runs {
			if l.Runs[i], err = runIn(u); err != nil {
				return l, err
			}
		}
	}
	for n, a := range w.Added {
		var x core.Added
		if x.Step, err = stepIn(a.Step); err != nil {
			return l, err
		}
		if x.Run, err = runIn(a.Run); err != nil {
			return l, err
		}
		l.Added[n] = x
	}
	l.State, err = stateIn(w.State)
	return l, err
}

func planIn(w wPlan) (core.FrozenPlan, error) {
	p := core.FrozenPlan{Source: w.Source, Root: w.Root, Resolved: w.Resolved, PATH: w.PATH, Env: w.Env, Login: w.Login, Exports: w.Exports, SocketMax: w.SocketMax}
	if w.Steps != nil {
		p.Steps = make([]core.Step, len(w.Steps))
		for i, u := range w.Steps {
			s, err := stepIn(u)
			if err != nil {
				return p, err
			}
			p.Steps[i] = s
		}
	}
	return p, nil
}

// pgBeforeKinds converts a pg plan frozen before steps carried their kind
// and stop grace (before edoski/lease#14): the daemon then knew pg's
// postmaster by its name and its INT, and gave it 60 s and an at-ready
// record. Without this, a pg lease live across the upgrade would stop with
// the default 10 s and, once KILLed, leak its SysV ids. The values are pg's
// at that release, written here because journal imports no kind. Every
// such plan is v1's, so fromV1 runs it, and it goes with decodeV1.
func pgBeforeKinds(p *core.FrozenPlan) {
	pg := false
	for _, st := range p.Steps {
		if t, ok := st.(core.Template); ok && t.Kind == "pg" {
			pg = true
		}
	}
	if !pg {
		return
	}
	for i, st := range p.Steps {
		if pr, ok := st.(core.Proc); ok && pr.Name == "postgres" && pr.StopSignal == core.SigINT && pr.Kind == "" && pr.StopGrace == 0 {
			pr.StopGrace, pr.Kind = 60, "pg"
			p.Steps[i] = pr
		}
	}
}

func callIn(w *wCall) (core.Call, error) {
	owner, err := ownerIn(w.Owner)
	if err != nil {
		return core.Call{}, err
	}
	c := core.Call{ID: w.ID, CLI: w.CLI, Owner: owner, Admitted: w.Admitted, Exec: w.Exec, Uses: w.Uses, Ports: w.Ports, Stuck: w.Stuck, Opened: w.Opened, Work: w.Work, Slot: w.Slot, StopCLI: w.StopCLI, CPU: w.CPU, Mem: w.Mem}
	c.Admission, err = admissionIn(w.Quiet)
	return c, err
}

func holderIn(u union) (core.Holder, error) {
	s, err := as[string](u)
	if err != nil {
		return nil, err
	}
	switch u.T {
	case "owner":
		o, err := core.ParseOwner(s)
		return core.HeldByOwner{URI: o}, err
	case "lease":
		return core.HeldByLease{ID: core.LeaseID(s)}, nil
	case "call":
		return core.HeldByCall{ID: core.CallID(s)}, nil
	}
	return nil, unknown("holder", u)
}

func unknown(what string, u union) error { return fmt.Errorf("unknown %s %q", what, u.T) }

func stateIn(u union) (core.LeaseState, error) {
	switch u.T {
	case "":
		return nil, nil
	case "starting":
		return as[core.Starting](u)
	case "checking":
		return as[core.Checking](u)
	case "ready":
		return as[core.Ready](u)
	case "degraded":
		return as[core.Degraded](u)
	case "failed":
		return as[core.Failed](u)
	case "shedding":
		return as[core.Shedding](u)
	case "shedding-added":
		return as[core.SheddingAdded](u)
	case "shed":
		return as[core.Shed](u)
	case "deleting":
		return as[core.Deleting](u)
	case "removing":
		return as[core.Removing](u)
	}
	return nil, unknown("state", u)
}

func stepIn(u union) (core.Step, error) {
	switch u.T {
	case "":
		return nil, nil
	case "dir":
		return as[core.Dir](u)
	case "port":
		return as[core.Port](u)
	case "proc":
		w, err := as[wProc](u)
		if err != nil {
			return nil, err
		}
		w.Proc.Ready, err = probeIn(w.Ready)
		return w.Proc, err
	case "job":
		w, err := as[wJob](u)
		if err != nil {
			return nil, err
		}
		w.Job.Ready, err = probeIn(w.Ready)
		return w.Job, err
	case "object":
		return as[core.Object](u)
	case "need":
		w, err := as[wNeed](u)
		if err != nil {
			return nil, err
		}
		w.Need.Of, err = targetIn(w.Of)
		return w.Need, err
	case "template":
		return as[core.Template](u)
	}
	return nil, unknown("step", u)
}

func probeIn(u union) (core.Probe, error) {
	switch u.T {
	case "":
		return nil, nil
	case "none":
		return as[core.ProbeNone](u)
	case "tcp":
		return as[core.ProbeTCP](u)
	case "http":
		return as[core.ProbeHTTP](u)
	case "cmd":
		return as[core.ProbeCmd](u)
	}
	return nil, unknown("probe", u)
}

func targetIn(u union) (core.NeedTarget, error) {
	switch u.T {
	case "":
		return nil, nil
	case "recipe":
		return as[core.NeedRecipe](u)
	case "kind":
		return as[core.NeedKind](u)
	}
	return nil, unknown("need target", u)
}

func runIn(u union) (core.StepRun, error) {
	switch u.T {
	case "":
		return nil, nil
	case "notyet":
		return as[core.NotYet](u)
	case "dir":
		return as[core.DirMade](u)
	case "port":
		return as[core.PortClaimed](u)
	case "up":
		return as[core.ProcUp](u)
	case "down":
		return as[core.ProcDown](u)
	case "done":
		return as[core.JobDone](u)
	case "object":
		return as[core.ObjectUp](u)
	case "need":
		return as[core.NeedHeld](u)
	case "cloned":
		return as[core.Cloned](u)
	case "lost":
		return as[core.Lost](u)
	}
	return nil, unknown("step run", u)
}

func admissionIn(u union) (core.Admission, error) {
	switch u.T {
	case "":
		return nil, nil
	case "none":
		return as[core.Light](u)
	case "waiting":
		return as[core.QuietWaiting](u)
	case "held":
		return as[core.QuietHeld](u)
	}
	return nil, unknown("admission", u)
}

// EncodeLease is one lease's record on its own, after the journal's
// header: the content of plan.json.
func EncodeLease(l *core.Lease) []byte {
	return append([]byte(header), encode(core.JournalLease{Lease: *l})...)
}

// Current: b, a plan.json, is in this release's major.
func Current(b []byte) bool { return bytes.HasPrefix(b, []byte(header)) }

// DecodeLease reads what EncodeLease wrote, through the reader of its
// header's major. A plan.json with no header is lease-journal/1's, which
// wrote the record alone.
func DecodeLease(b []byte) (core.Lease, error) {
	read, payload := readers["1"], b
	if m, rest, ok := bytes.Cut(b, []byte("\n")); ok && bytes.HasPrefix(m, []byte(magic)) {
		if read, ok = readers[string(m[len(magic):])]; !ok {
			return core.Lease{}, ErrFormat
		}
		payload = rest
	}
	if read == nil {
		return core.Lease{}, ErrFormat
	}
	e, err := read(payload)
	if err != nil {
		return core.Lease{}, err
	}
	jl, ok := e.(core.JournalLease)
	if !ok {
		return core.Lease{}, fmt.Errorf("not a lease record")
	}
	return jl.Lease, nil
}

// ---------- lease-journal/1 ----------

// decodeV1 reads a lease-journal/1 record. Its shape is v2's but for the
// sentinels v2 gave variants of their own, which fromV1 converts. Open
// rewrites a v1 log in v2 at start, and the executor's Recover each
// lease's v1 plan.json; drop this in the release after the one that ships
// v2 (docs/design.md §3, Storage).
func decodeV1(b []byte) (core.Effect, error) {
	e, err := decode(b)
	if jl, ok := e.(core.JournalLease); ok && err == nil {
		fromV1(&jl.Lease)
		return jl, nil
	}
	return e, err
}

// fromV1 converts v1's sentinels: Starting{len(Steps)} was the listener
// check, Shedding{len(Steps)} the added procs' stops and Deleting{-1} the
// folder's removal; a run with no key or handle (Cloned{}, a running
// ObjectUp{}, JobDone{}, ProcDown{}) was a start a crash cut, or a kill
// that failed: it may run, and no handle names it. And v1 wrote every word
// as a string, its run-time templates as ${…}: the plan's are parsed here;
// and a pg plan from before steps carried their kind gets pg's.
func fromV1(l *core.Lease) {
	wordsFromV1(&l.Plan)
	pgBeforeKinds(&l.Plan)
	n := len(l.Plan.Steps)
	switch st := l.State.(type) {
	case core.Starting:
		if st.Next == n {
			l.State = core.Checking{}
		}
	case core.Shedding:
		if st.Next == n {
			l.State = core.SheddingAdded{Resume: st.Resume}
		}
	case core.Deleting:
		if st.Next == -1 {
			l.State = core.Removing{Stuck: st.Stuck}
		}
	default:
	}
	for i, r := range l.Runs {
		l.Runs[i] = runFromV1(r)
	}
	for name, a := range l.Added {
		a.Run = runFromV1(a.Run)
		l.Added[name] = a
	}
}

// wordsFromV1 parses the words of a v1 plan that held run-time templates:
// its steps', its env and its exports. The caller's login and a client's
// procs were written as given, and stay text. A word that does not parse
// failed at every start in v1; it stays text rather than refuse the log.
func wordsFromV1(p *core.FrozenPlan) {
	word := func(w core.Word) core.Word {
		if x, err := core.ParseWord(w.String()); err == nil {
			return x
		}
		return w
	}
	words := func(ws []core.Word) {
		for i := range ws {
			ws[i] = word(ws[i])
		}
	}
	env := func(vs []core.EnvVar) {
		for i := range vs {
			vs[i].Value = word(vs[i].Value)
		}
	}
	probe := func(pr core.Probe) {
		if c, ok := pr.(core.ProbeCmd); ok {
			words(c.Argv)
		}
	}
	for i, st := range p.Steps {
		switch s := st.(type) {
		case core.Proc:
			words(s.Argv)
			env(s.Env)
			words(s.Stop.Argv)
			probe(s.Ready)
		case core.Job:
			words(s.Argv)
			env(s.Env)
			words(s.Stop.Argv)
			probe(s.Ready)
			s.Output.File = word(s.Output.File)
			p.Steps[i] = s
		case core.Template:
			s.Into = word(s.Into)
			env(s.Vars)
			p.Steps[i] = s
		case core.Dir, core.Port, core.Object, core.Need:
		}
	}
	env(p.Env)
	for i := range p.Exports {
		p.Exports[i].Value = word(p.Exports[i].Value)
	}
}

func runFromV1(r core.StepRun) core.StepRun {
	lost := false
	switch r := r.(type) {
	case core.Cloned:
		lost = r.Key == ""
	case core.ObjectUp:
		lost = r.Running && r.H == (core.DriverHandle{})
	case core.JobDone:
		// a done job with no inputs, outputs or live result reads as Lost too: harmless, both stop and rerun it
		lost = r.InputsHash == "" && len(r.Out) == 0 && !r.Live
	case core.ProcDown:
		lost = r.Last == (core.ProcHandle{}) && r.Exit == (core.ExitInfo{}) && len(r.SysV) == 0
	default:
	}
	if lost {
		return core.Lost{}
	}
	return r
}
