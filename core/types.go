// Package core is lease's pure reducer: leases, owners, holds, calls and
// steps, with no I/O, no clock and no randomness. The daemon feeds it inputs
// and executes the effects it returns (docs/design.md §2, §3).
package core

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ---------- identities ----------

// Key is 5 base32 characters, unique on the machine; it names the lease's
// folder and its Linux slice.
type Key string

// LeaseID is "<name>-<key>"; only newLeaseID makes one.
type LeaseID string

// CallID is "<pid>@<startUs>" of a `lease run` or `lease exec` CLI.
type CallID string

// ReqID names one CLI request on one connection; replies carry it.
type ReqID uint64

func newLeaseID(name string, k Key) LeaseID { return LeaseID(name + "-" + string(k)) }

//go-sumtype:decl Mark

// Mark is a path for processes and a label for objects, written at birth.
type Mark interface{ mark() }

// LeaseMark marks what a lease's step runs: TMPDIR=<root>/<key>/tmp/<step>/.
type LeaseMark struct {
	ID   LeaseID
	Step string
}

// CallMark marks what a call's command runs: TMPDIR=<root>/c/<call>/.
type CallMark struct{ ID CallID }

func (LeaseMark) mark() {}
func (CallMark) mark()  {}

// OwnerURI is "<scheme>:<opaque>"; the core parses only the scheme.
type OwnerURI struct{ scheme, opaque string }

// ParseOwner rejects empty parts, whitespace and anything over 512 bytes.
func ParseOwner(s string) (OwnerURI, error) {
	if len(s) > 512 {
		return OwnerURI{}, errors.New("owner longer than 512 bytes")
	}
	if strings.ContainsAny(s, " \t\r\n\v\f") {
		return OwnerURI{}, errors.New("owner contains whitespace")
	}
	scheme, opaque, ok := strings.Cut(s, ":")
	if !ok || scheme == "" || opaque == "" {
		return OwnerURI{}, errors.New("owner is not <scheme>:<opaque>")
	}
	return OwnerURI{scheme, opaque}, nil
}

func (o OwnerURI) Scheme() string { return o.scheme }
func (o OwnerURI) String() string { return o.scheme + ":" + o.opaque }
func (o OwnerURI) IsZero() bool   { return o.scheme == "" }

// CallOwner is the owner of a lease that lives for one command.
func CallOwner(c CallID) OwnerURI { return OwnerURI{"call", string(c)} }

// ---------- phases and grades ----------

type Phase uint8

const (
	Ended Phase = iota
	Active
)

// Answer is one owner source's reply about one owner.
type Answer struct {
	Phase Phase
	Known bool   // false: unknown, which never becomes Ended
	Fresh bool   // read from the platform's durable record for this request
	Batch uint64 // the owner batch that carried it (§5.3)
	Why   string // one line, shown by `lease why`
}

// Effective maps unknown to Active.
func (a Answer) Effective() Phase {
	if !a.Known { // guard:I4
		return Active
	}
	return a.Phase
}

// Grade is ordered so that want = max.
type Grade uint8

const (
	GradeDelete Grade = iota
	GradeShed
	GradeRun
)

// ---------- references ----------

//go-sumtype:decl Holder

type Holder interface{ holder() }

// HeldByOwner: another owner ran `lease get <id>`.
type HeldByOwner struct{ URI OwnerURI }

// HeldByLease: a lease that needs this one.
type HeldByLease struct{ ID LeaseID }

// HeldByCall: a `lease run` or `lease exec` whose CLI is alive.
type HeldByCall struct{ ID CallID }

func (HeldByOwner) holder() {}
func (HeldByLease) holder() {}
func (HeldByCall) holder()  {}

// ---------- the lease ----------

type Instant int64 // microseconds, supplied by the daemon's clock
type Seconds uint32

// Add is t plus d.
func (t Instant) Add(d Seconds) Instant { return t + Instant(d)*1_000_000 }

type Lease struct {
	ID      LeaseID
	Name    string   // unique per owner among leases not committed to delete (I7)
	Owner   OwnerURI // exactly one
	Ident   string   // recipe or kind, parameters and passed flags: the lease's identity
	Holds   map[Holder]struct{}
	Plan    FrozenPlan       // immutable after creation
	Runs    []StepRun        // Runs[i] is the live state of Plan.Steps[i]
	Added   map[string]Added // what a sandbox added through lease-client/1, by name
	State   LeaseState
	Epoch   uint64 // bumped on any change to Owner or Holds and on every use (I4)
	LastUse Instant
	Key     Key
}

// Added is a Proc or Port a sandbox added through lease-client/1, journaled
// like a step.
type Added struct {
	Step Step
	Run  StepRun
}

//go-sumtype:decl LeaseState

type LeaseState interface{ leaseState() }

// Starting: Runs[:Next] are up; step Next's start, or its need's
// lowering, is in flight.
type Starting struct{ Next int }

// Checking: every step is up; the listener check (I8) is in flight.
type Checking struct{}

type Ready struct {
	At   Instant
	Load LoadStamp
}

// Degraded: a step or added proc died, or a probe or listener check failed.
type Degraded struct {
	Step  string
	Cause Cause
}

// Failed: a start failed. While any step still runs, the cleanup's stop of
// the highest one is in flight; a use or a shed waits for it to finish.
type Failed struct {
	Step  string
	Cause Cause
	Tail  []string
}

// Shedding: step Next's stop is in flight (or, entered from Starting{Next},
// its start is). Resume: a user arrived; finish step Next, then start.
type Shedding struct {
	Next   int
	Resume bool
}

// SheddingAdded: the added procs' stops are in flight; they stop before
// any step. Resume as Shedding's.
type SheddingAdded struct{ Resume bool }

// Shed: EndedSeen is 0, or the batch whose Ended read was journaled.
type Shed struct{ EndedSeen uint64 }

// Deleting: committed; no use can stop it now. Step Next's delete is in
// flight. Stuck: it failed; nothing after it runs until the next daemon
// start or `lease rm` retries it.
type Deleting struct {
	Next  int
	Stuck *Cause `json:",omitempty"`
}

// Removing: committed, every step deleted; the lease folder's removal is
// in flight. Stuck as Deleting's.
type Removing struct {
	Stuck *Cause `json:",omitempty"`
}

func (Starting) leaseState()      {}
func (Checking) leaseState()      {}
func (Ready) leaseState()         {}
func (Degraded) leaseState()      {}
func (Failed) leaseState()        {}
func (Shedding) leaseState()      {}
func (SheddingAdded) leaseState() {}
func (Shed) leaseState()          {}
func (Deleting) leaseState()      {}
func (Removing) leaseState()      {}

// Cause is why a step failed, or why its stop left something running.
type Cause struct {
	Kind CauseKind
	Line string
	Next string `json:",omitempty"` // the command that fixes it, when the cause knows one; else its class's
}

// CauseKind names a cause; its string is journaled.
type CauseKind string

const (
	KindExit          CauseKind = "exit"          // it exited
	KindOOM           CauseKind = "oom"           // the kernel killed it for memory
	KindProbe         CauseKind = "probe"         // its readiness probe is wrong
	KindNotReady      CauseKind = "not-ready"     // not ready within its bound
	KindJob           CauseKind = "job"           // a job or a lease step failed
	KindNeed          CauseKind = "need"          // a need's lease failed or would not lower
	KindToolchain     CauseKind = "toolchain"     // a program is gone since the lease started
	KindForeign       CauseKind = "foreign"       // something outside the lease serves its port
	KindMismatch      CauseKind = "mismatch"      // what started is not what was asked
	KindUnsatisfiable CauseKind = "unsatisfiable" // the machine cannot give what a need asks
	KindStopFailed    CauseKind = "stop-failed"   // a signal the platform refused, processes that survived KILL
)

// Class is the class of the refusal a failure with this cause answers.
func (c Cause) Class() Class {
	switch c.Kind {
	case KindForeign:
		return ClassForeign
	case KindMismatch:
		return ClassMismatch
	case KindUnsatisfiable:
		return ClassUnsatisfiable
	case KindStopFailed:
		return ClassStopFailed
	case KindExit, KindOOM, KindProbe, KindNotReady, KindJob, KindNeed, KindToolchain:
	}
	return ClassStartFailed
}

type LoadStamp struct {
	Load1Milli int // 1-minute load average times 1000
	Cores      int
}

// String is the load as LOAD= and `lease ls --all` print it: "9.8/12".
func (l LoadStamp) String() string { return l.Avg() + "/" + strconv.Itoa(l.Cores) }

// Avg is the 1-minute load average alone, as run's exit line starts it: "9.8".
func (l LoadStamp) Avg() string { return strconv.FormatFloat(float64(l.Load1Milli)/1000, 'f', 1, 64) }

// ---------- the frozen plan ----------

type AbsPath string
type RelPath string
type Glob string
type Hash string
type Signal string

// The signals a step may stop with, and KILL, which ends every stop's grace.
const (
	SigTERM Signal = "TERM"
	SigINT  Signal = "INT"
	SigQUIT Signal = "QUIT"
	SigHUP  Signal = "HUP"
	SigKILL Signal = "KILL"
)

// ParseSignal reads a step's stop_signal, from a recipe or a client's spawn:
// one of TERM, INT, QUIT and HUP, and "" for TERM. Anything else is refused
// before a step exists, so no step is left that its stop cannot signal.
func ParseSignal(s string) (Signal, error) {
	switch sig := Signal(s); sig {
	case "":
		return SigTERM, nil
	case SigTERM, SigINT, SigQUIT, SigHUP:
		return sig, nil
	}
	return "", fmt.Errorf("stop_signal %q is not one of TERM, INT, QUIT, HUP", s)
}

type CloneMode string

type EnvVar struct {
	Key   string
	Value Word
}

type Export struct {
	Key   string
	Value Word
}

type PlanSource struct {
	Path     AbsPath // lease.toml
	Blob     Hash    // sha256 of its bytes
	Checkout AbsPath
	Head     string
	Recipe   string `json:",omitempty"` // the recipe of that file the plan froze
}

type FrozenPlan struct {
	Source    PlanSource
	Root      AbsPath           // the lease root at get; the lease folder is <Root>/<key>
	Resolved  map[string]string // what the kind resolved, each exact field asked among them (I9)
	PATH      string            // the caller's PATH at get, given to every step (I10)
	Login     []EnvVar          // the caller's HOME, USER, LOGNAME, SHELL, LANG, LC_ALL and TZ at get, given to every step
	Steps     []Step            // topologically ordered
	Env       []EnvVar          // the recipe's env, given to every step and to exec's command
	Exports   []Export          // printed by get, merged by run
	SocketMax int               // longest socket tail any step declares (I11)
}

//go-sumtype:decl Step

type Step interface {
	step()
	StepName() string
}

type DirClass uint8

const (
	Scratch DirClass = iota // removed at shed
	Data                    // removed at delete
)

type Dir struct {
	Name  string
	Class DirClass
}

// Port: Fixed 0 takes one from the band; else an exclusive claim.
type Port struct {
	Name  string
	Fixed uint16
}

type Proc struct {
	Name        string
	Exe         AbsPath // argv[0], resolved at get
	Argv        []Word  // full argv; a word that is exactly ${args} was expanded at freeze
	Cwd         RelPath
	Env         []EnvVar
	Ready       Probe
	ReadyWithin Seconds // start to ready, else Failed{not-ready}; default 600, at most 3600 (I16)
	Stop        Hook
	StopSignal  Signal  // TERM by default
	StopGrace   Seconds `json:",omitempty"` // how long StopSignal waits before KILL; 0 is the default, 10 s
	Kind        string  `json:",omitempty"` // the kind that lowered it, for its at-ready record; "" for a recipe's or a client's
}

type Job struct {
	Name        string
	Exe         AbsPath
	Argv        []Word
	Cwd         RelPath
	Env         []EnvVar
	Inputs      []Glob // rerun at use when their hash changed and nobody else uses the lease
	Leaves      bool   // a launcher: what it starts stays in its unit
	Converges   bool   // launchers only: false runs Stop before a rerun (P3)
	Output      OutputSpec
	Ready       Probe
	ReadyWithin Seconds
	Stop        Hook
}

// Hook runs before shed and restart only, bounded (at most 60 s); never at delete.
type Hook struct {
	Argv   []Word // Argv[0] resolved to an absolute path at freeze
	Within Seconds
}

// Object is made and destroyed only by a compiled-in driver. A string of
// Spec's JSON that is exactly one runtime template ("${port.web}") is
// expanded before a start; every other string stays as written.
type Object struct {
	Name, Driver string // Driver names the kind that runs it
	Spec         []byte
	ReadyWithin  Seconds // the create, pull or build and readiness; 0 is 60 s
}

type Need struct {
	Name string
	Of   NeedTarget
}

// Template clones the stored template Key into the folder Into, building it
// first in the step's unit when the store has none (§5.1). The kind's store
// reads Spec and Vars; the core expands Into and Vars like a proc's env. A
// clone references nothing, so shed and delete leave it to its folder.
type Template struct {
	Name        string
	Key         Hash   // content key: what the template holds
	Family      string // the store keeps the newest three per family
	Into        Word   // a Data folder of the lease
	Kind        string // the kind that runs it
	Spec        []byte
	Vars        []EnvVar // runtime values the build needs, such as its port
	ReadyWithin Seconds  // the clone, or the build when the store has none
}

func (Dir) step()      {}
func (Port) step()     {}
func (Proc) step()     {}
func (Job) step()      {}
func (Object) step()   {}
func (Need) step()     {}
func (Template) step() {}

func (s Dir) StepName() string      { return s.Name }
func (s Port) StepName() string     { return s.Name }
func (s Proc) StepName() string     { return s.Name }
func (s Job) StepName() string      { return s.Name }
func (s Object) StepName() string   { return s.Name }
func (s Need) StepName() string     { return s.Name }
func (s Template) StepName() string { return s.Name }

//go-sumtype:decl NeedTarget

type NeedTarget interface{ needTarget() }

// NeedRecipe: another recipe of the same lease.toml.
type NeedRecipe struct {
	Recipe string
	Params map[string]string
}

// NeedKind: a compiled-in kind; Params is canonical JSON of its table.
type NeedKind struct {
	Kind   string
	Params []byte
}

func (NeedRecipe) needTarget() {}
func (NeedKind) needTarget()   {}

type OutputKind uint8

const (
	OutputNone OutputKind = iota
	OutputJSON
	OutputFile
)

type OutputSpec struct {
	Kind OutputKind
	File Word
}

//go-sumtype:decl Probe

type Probe interface{ probe() }

type ProbeNone struct{}
type ProbeTCP struct{ Port string }
type ProbeHTTP struct{ Port, Path string }
type ProbeCmd struct{ Argv []Word }

func (ProbeNone) probe() {}
func (ProbeTCP) probe()  {}
func (ProbeHTTP) probe() {}
func (ProbeCmd) probe()  {}

// ---------- live state of each step ----------

//go-sumtype:decl StepRun

type StepRun interface{ stepRun() }

type NotYet struct{}
type DirMade struct {
	Path     AbsPath
	Dev, Ino uint64
}

// PortClaimed lives in the reducer only; nothing is bound while the step is down.
type PortClaimed struct{ Port uint16 }
type ProcUp struct {
	H     ProcHandle
	Since Instant
	SysV  []SysVID
}
type ProcDown struct {
	Last ProcHandle
	Exit ExitInfo
	SysV []SysVID // ids still to reclaim after a KILL
}
type JobDone struct {
	InputsHash Hash
	Out        map[string]string
	Live       bool // its result is current; for a launcher, its leaves are up
}
type ObjectUp struct {
	H       DriverHandle
	Running bool
	Out     map[string]string // what the driver resolved at start (addr.<port>, id), read by ${out.…}
	Warn    string            // printed with every reply while it applies (a container address fallback)
}
type NeedHeld struct{ ID LeaseID }

// Cloned: the template Key was cloned in, by Mode ("cow" or "copy"; empty
// when a start kept the clone an earlier one made).
type Cloned struct {
	Key  Hash
	Mode CloneMode
}

// Lost: something of the step may run, and no handle names it: its start
// was in flight when the daemon died, or the kill of what its failed start
// left failed. It is not up; a shed, a delete or the next start stops it
// first, and that start is a restart.
type Lost struct{}

func (NotYet) stepRun()      {}
func (DirMade) stepRun()     {}
func (PortClaimed) stepRun() {}
func (ProcUp) stepRun()      {}
func (ProcDown) stepRun()    {}
func (JobDone) stepRun()     {}
func (ObjectUp) stepRun()    {}
func (NeedHeld) stepRun()    {}
func (Cloned) stepRun()      {}
func (Lost) stepRun()        {}

// ProcHandle: Unit is a systemd scope, else "".
type ProcHandle struct {
	Pid     int
	StartUs int64
	Unit    string
}
type DriverHandle struct {
	Driver  string
	Version int
	Ref     string
}
type SysVID struct {
	Kind byte // 'm' segment or 's' semaphore set
	Key  int64
	ID   int64
}
type ExitInfo struct {
	Code    int
	Signal  Signal
	OOM     bool
	ByLease bool // the core stopped it, with its whole step: nothing is left
}

// ---------- calls, admission, the whole state ----------

type Call struct {
	ID        CallID
	CLI       ProcHandle // the call lives exactly as long as this process (I12)
	Owner     OwnerURI
	Admitted  CallID  // the call whose TMPDIR the caller carried; "" if none (§4.4)
	Exec      LeaseID // exec only: the lease whose unit runs the command
	Uses      []LeaseID
	Ports     []uint16
	Admission Admission
	Stuck     *Cause  `json:",omitempty"` // an ended call whose stop failed; the next start retries it
	Opened    Instant `json:",omitempty"` // its open: a light call opened before the head got there is not held back by its window (I17)
	Work      string  `json:",omitempty"` // a run's command head, its program and first argument, as its CLI sent it; quiet's lines name a run by it
	Slot      *Slot   `json:",omitempty"` // --slot: the named slot its command runs in (I23); nil for none
	StopCLI   bool    `json:",omitempty"` // an ended call's record: it ended for its owner's Ended read while its CLI lived, so its stop, retried too, stops the CLI (I23)
	CPU       Milli   `json:",omitempty"` // what its work used when it last ran: work.json's p90 for its key at its open (§4.4); 0 unknown
	Mem       Bytes   `json:",omitempty"` // the memory its work's tree peaked at when it last ran: memory.json's for its key at its open (I21); 0 unknown
}

// Slot is a run's named slot (§4.4, I23): a unit of the machine that at
// most Size calls hold at once, such as one heavy proof at a time, which
// an agent names with `lease run --slot <name>`. Calls take it in the
// order they opened. Size is the machine config's for the name when the
// call opened, 1 by default. Held is when the call took it, 0 while it
// waits. A call inside the tree of one that holds the same slot holds it
// through the call that took it for that tree, Via, and the tree counts
// once, Via's end included. Never changed in place: a grant is a new
// Slot.
type Slot struct {
	Name string
	Size int
	Held Instant `json:",omitempty"`
	Via  CallID  `json:",omitempty"`
}

// Milli is CPU in thousandths of a core: 1000 is one core kept busy. The
// daemon records each call's use in it (§4.4), and a quiet hold admits
// other work by it (I18).
type Milli int

// Bytes is an amount of memory.
type Bytes int64

// Reading is the machine's memory as the daemon last read it (§4.4): what is
// available for new work without swapping, and the floor below which new
// work from outside every running call's tree waits (I21). Floor 0 is no
// floor.
type Reading struct {
	Avail Bytes
	Floor Bytes
	Cores int // the machine's logical cores: what a quiet call's reserve leaves to other work (I18); 0 unknown
	// Used is the memory each running call's tree used at the sampler's
	// last reading, by the call at its root (I21); a call it has not read
	// is missing. Never changed in place: each reading is a new map.
	Used map[CallID]Bytes
}

// Resume is where a wait on memory ends once a reading fell below the
// floor: a quarter above it, so admission does not flap on readings that
// hover at the floor (I21).
func (m Reading) Resume() Bytes { return m.Floor + m.Floor/4 }

// The bounds of quiet work (§4.4). Each bounds one operation, as
// ready_within does, and is no lifecycle timer (§0).
const (
	// LightWaitMax is the queue's head's window: the longest it holds back
	// a light call that opens while nothing holds quiet (I17). A hold
	// holds light work back for its whole length (I18).
	LightWaitMax Seconds = 30
	// QuietHoldMax is the longest a quiet call holds the machine (I18): a
	// timing run measured at 4 minutes, against long plain work sent to
	// --quiet that held it 54 minutes and over an hour on 3 Dec. It is
	// also the longest a plain run waits behind a hold.
	QuietHoldMax Seconds = 30 * 60
	// QuietDrainAfter is how long the queue's head waits before the machine
	// drains for it (I20): a quiet call waits for the machine at most as
	// long as it may then hold it, QuietHoldMax.
	QuietDrainAfter = QuietHoldMax
	// QuietDrainMax is the longest a drain lasts (I20): new light work it
	// holds back then waits at most the drain plus the hold that follows,
	// each QuietHoldMax. A head the machine has not drained for by then is
	// refused, so its wait at the head ends by QuietDrainAfter +
	// QuietDrainMax.
	QuietDrainMax = QuietHoldMax
	// MaxUrgent is the longest --urgent reason, in bytes.
	MaxUrgent = 200
)

//go-sumtype:decl Admission

// Admission is a call's class and where it stands in admission (§4.4).
// Light work never waits on the machine; it waits on quiet work for one
// hold, a drain and its hold, or the queue's head's window, and only when
// it does not fit beside the quiet call's reserve. Quiet work holds its
// reserve, or the whole machine with --alone, for at most QuietHoldMax.
type Admission interface{ admission() }

// Light: no --quiet, or a call inside a running call's tree, whose
// admission covers it (I15). Lapsed is a quiet call's hold, as it stood
// when it lapsed at QuietHoldMax: the call runs on as light work. Never
// changed once set.
type Light struct {
	Lapsed *QuietHeld `json:",omitempty"`
}

// QuietWaiting and QuietHeld: --quiet, queued, then holding the one
// grant. Urgent is --urgent's reason: an urgent call queues ahead of every
// waiting quiet that is not (I19). Alone is --alone: the call holds the
// whole machine; without it a hold keeps
// its reserve (Reserve) and lets in other work that fits beside it (I18).
// Head is when the call last reached the queue's head with nothing holding
// quiet, 0 until then: it starts the head's window (LightWaitMax), its
// drain (QuietDrainAfter later) and the drain's end (QuietDrainMax after
// that). Disturbed is only decoded: a release before I18's whole-hold wait
// counted the light calls it let in beside a hold there, and the journal
// refuses a field it does not know. Drained: the hold began in a drain
// (I20).
type QuietWaiting struct {
	Urgent string  `json:",omitempty"`
	Head   Instant `json:",omitempty"`
	Alone  bool    `json:",omitempty"`
}
type QuietHeld struct {
	Since     Instant
	Urgent    string `json:",omitempty"`
	Disturbed int    `json:",omitempty"`
	Drained   bool   `json:",omitempty"`
	Alone     bool   `json:",omitempty"`
}

func (Light) admission()        {}
func (QuietWaiting) admission() {}
func (QuietHeld) admission()    {}

//go-sumtype:decl Ask

// Ask is what an Open asks for: Light or QuietWaiting.
type Ask interface{ ask() }

func (Light) ask()        {}
func (QuietWaiting) ask() {}

//go-sumtype:decl Claim

// Claim is what holds a band port: a lease, by a port step or a client's
// port, or a call, by its --ports.
type Claim interface{ claim() }

type ClaimedByLease struct{ ID LeaseID }
type ClaimedByCall struct{ ID CallID }

func (ClaimedByLease) claim() {}
func (ClaimedByCall) claim()  {}

//go-sumtype:decl Waiter

// Waiter is a request waiting on a lease.
type Waiter interface{ waiter() }

// GetWait: a get or a use, answered with the lease's exports once it is
// ready. Warn is printed with the reply; ReadyAt is the lease's Ready.At
// when the get came to it ready, 0 when it had to start.
type GetWait struct {
	Req     ReqID
	Warn    string
	ReadyAt Instant
}

// ExecWait: an exec's open, answered once its command starts; its request
// is the call's in CallWaits.
type ExecWait struct{ Call CallID }

// SpawnWait: a client's spawn of the added proc Name, answered by its start.
type SpawnWait struct {
	Req  ReqID
	Name string
}

// ReleaseWait: a client's release of the running added proc Name,
// answered by its stop.
type ReleaseWait struct {
	Req  ReqID
	Name string
}

func (GetWait) waiter()     {}
func (ExecWait) waiter()    {}
func (SpawnWait) waiter()   {}
func (ReleaseWait) waiter() {}

type State struct {
	Leases  map[LeaseID]*Lease
	Calls   map[CallID]*Call
	Answers map[OwnerURI]Answer
	Ports   map[uint16]Claim
	Batch   uint64 // the last owner batch sent (§5.3)

	// Not journaled: they die with the daemon's connections and sources.
	Queue      []CallID // quiet calls waiting for admission: urgent first, then by Opened (I19)
	Parked     []CallID // new execs from outside every running tree, opened while the floor held: their use waits for memory (I21)
	Waits      map[LeaseID][]Waiter
	CallWaits  map[CallID]ReqID    // an open waiting for quiet, memory or its exec lease
	Mem        Reading             // the latest memory reading (§4.4)
	Low        bool                // a reading fell below Mem's floor, and none has reached Resume since: new work from outside every running tree waits (I21)
	ending     map[CallID]Call     // an ended call's record while its StopCall runs or after it failed (Stuck)
	now        Instant             // the latest clock reading an input carried
	heard      map[OwnerURI]uint64 // the last batch sent before the owner's latest request
	busy       map[uint16]bool     // band ports a foreign process listens on (Busy)
	asking     bool                // a batch is in flight
	askOutside bool                // that batch was triggered by an outside event
	again      bool                // a trigger arrived while it was in flight
	againOut   bool
}

// Now is the latest clock reading an input carried.
func (s *State) Now() Instant { return s.now }

func NewState() *State {
	return &State{
		Leases:    map[LeaseID]*Lease{},
		Calls:     map[CallID]*Call{},
		Answers:   map[OwnerURI]Answer{},
		Ports:     map[uint16]Claim{},
		Waits:     map[LeaseID][]Waiter{},
		CallWaits: map[CallID]ReqID{},
		ending:    map[CallID]Call{},
		heard:     map[OwnerURI]uint64{},
		busy:      map[uint16]bool{},
	}
}

// Layout is where lease's folders live; from the platform.
type Layout struct {
	Root        AbsPath // e.g. /Users/edo/.lease
	SocketLimit int     // 100 on both platforms (I11)
}

// Band is the port band, below both platforms' ephemeral ranges.
const (
	BandLow  uint16 = 20000
	BandHigh uint16 = 32767
)
