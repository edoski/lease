package core

// ---------- inputs ----------

//go-sumtype:decl Input

// Input is everything the reducer reacts to: requests from CLIs and clients,
// owner answers, and the completions of effects it asked for.
type Input interface{ input() }

// Get makes or resumes Owner's lease Name and waits until it is ready.
// Caller differs from Owner under --for, and then holds the lease. Call is set
// when a `lease run` makes or uses the lease, which the call then holds.
type Get struct {
	Req    ReqID
	Now    Instant
	Owner  OwnerURI
	Caller OwnerURI
	Call   CallID
	Name   string
	Ident  string
	Plan   FrozenPlan
	Asked  map[string]string // the exact fields asked for (I9)
	Key    Key               // a fresh key, used only if a lease is made
	Inputs map[string]Hash   // each job's inputs hash now, from the CLI's stat cache
}

// Use holds another owner's lease by id (`lease get <id>`, `lease run <id>`).
type Use struct {
	Req    ReqID
	Now    Instant
	Caller OwnerURI
	Call   CallID
	ID     LeaseID
	Inputs map[string]Hash
}

// Stop sheds a lease now; Rm deletes it now. Owner only, and only while no
// other owner, lease or call holds it.
type Stop struct {
	Req    ReqID
	Caller OwnerURI
	ID     LeaseID
}
type Rm struct {
	Req    ReqID
	Caller OwnerURI
	ID     LeaseID
}

// Open starts a call: the CLI of `lease run` or `lease exec`. Ask is its
// class (§4.4): light work, or quiet (the exclusive grant). Exec names the
// lease whose unit runs the command.
type Open struct {
	Req      ReqID
	Now      Instant
	Call     Call
	Ports    []string // --ports NAME,…
	Ask      Ask      // nil is Light
	Reattach bool     // the CLI's open was answered before a restart: the call was let in
}

// End: the call's CLI exited, however it died.
type End struct {
	Call CallID
	Now  Instant
}

// Hint is an owner source's `changed`; any CLI connection triggers the same.
type Hint struct{}

// Busy names band ports something outside lease listens on, which a new
// claim skips (§6, Ports). The daemon probes the next candidates before a
// request that may claim; a port that frees later is simply not chosen.
type Busy struct{ Ports []uint16 }

// Expired: the request's --max passed.
type Expired struct {
	Req ReqID
	Now Instant
}

// Tick is a clock reading the daemon delivers at Deadline: the instant a
// bound of quiet work runs out with no other input (§4.4), as --max's
// Expired.
type Tick struct{ Now Instant }

// Memory is a reading of the machine's memory, as Now is of its clock: the
// daemon's before each open, and its sampler's once a second while a call
// is open (§4.4).
type Memory struct {
	Now Instant
	Reading
}

// Client is one lease-client/1 call. Peer is what MemberOf resolved from the
// socket's peer credentials.
type Client struct {
	Req    ReqID
	Now    Instant
	Peer   Mark
	PeerOK bool
	Method ClientMethod
}

//go-sumtype:decl ClientMethod

type ClientMethod interface{ clientMethod() }

type ClientPort struct{ Name string }
type ClientSpawn struct{ Proc Proc }
type ClientRelease struct{ Name string }

// ClientNeed asks for a lease the caller's lease holds by name: a kind,
// as a recipe's needs entry gives one. Its reply carries the child's
// exports once it is ready.
type ClientNeed struct{ Need Need }

func (ClientPort) clientMethod()    {}
func (ClientSpawn) clientMethod()   {}
func (ClientRelease) clientMethod() {}
func (ClientNeed) clientMethod()    {}

// Answers completes AskOwners.
type Answers struct {
	Batch uint64
	Got   map[OwnerURI]Answer
}

// Started completes StartStep: step Index is up.
type Started struct {
	ID    LeaseID
	Index int
	Run   StepRun
}

// StartFailed completes StartStep: the step failed, or was not ready within
// its bound; the executor has stopped what that one step left.
type StartFailed struct {
	ID    LeaseID
	Index int
	Cause Cause
	Tail  []string
}

// Stopped completes StopStep: step Index is down, or with Err, its stop
// failed and something of it may still run (KindStopFailed).
type Stopped struct {
	ID    LeaseID
	Index int
	Err   *Cause
}

// Deleted completes DeleteStep. With Err, the delete failed and what it
// destroys may still be there.
type Deleted struct {
	ID    LeaseID
	Index int
	Err   *Cause
}

// Removed completes RemoveLease. With Err, the folder or what the kinds
// keep for the lease may still be there.
type Removed struct {
	ID  LeaseID
	Err *Cause
}

// Dropped: the executor dropped a stale effect before starting it.
type Dropped struct{ Effect Effect }

// Lowered completes Lower: the plan of the lease a need names.
type Lowered struct {
	ID    LeaseID // the needing lease
	For   NeedFor // what Lower asked for, as it asked
	Ident string
	Plan  FrozenPlan
	Asked map[string]string
	Key   Key
	Err   *Refusal // unsatisfiable, mismatch, no recipe, bad params
}

// Exited: a proc of a lease died. Step is a plan step's or an added proc's
// name; H is the handle the platform watched.
type Exited struct {
	ID   LeaseID
	Step string
	H    ProcHandle
	Exit ExitInfo
}

// Checked completes CheckListeners: who serves each port.
type Checked struct {
	ID        LeaseID
	Now       Instant
	Load      LoadStamp
	Listeners []Listener
}

// Listener: Found false means nothing listens. Owner is the listener's mark,
// from MemberOf for a process or Driver.Owner for an object.
type Listener struct {
	Port  uint16
	Found bool
	Owner Mark
}

// AddedUp and AddedFailed complete StartAdded.
type AddedUp struct {
	ID   LeaseID
	Name string
	Run  StepRun
}
type AddedFailed struct {
	ID    LeaseID
	Name  string
	Cause Cause
}

// AddedStopped completes StopAdded; with Err, the proc may still run.
type AddedStopped struct {
	ID   LeaseID
	Name string
	Err  *Cause
}

// ExecStarted completes StartExec.
type ExecStarted struct{ Call CallID }

// CallStopped completes StopCall: nothing carries the call's mark any more,
// or with Err, something may.
type CallStopped struct {
	Call CallID
	Err  *Cause
}

func (Get) input()          {}
func (Use) input()          {}
func (Stop) input()         {}
func (Rm) input()           {}
func (Open) input()         {}
func (End) input()          {}
func (Hint) input()         {}
func (Busy) input()         {}
func (Expired) input()      {}
func (Tick) input()         {}
func (Memory) input()       {}
func (Client) input()       {}
func (Answers) input()      {}
func (Started) input()      {}
func (StartFailed) input()  {}
func (Stopped) input()      {}
func (Deleted) input()      {}
func (Removed) input()      {}
func (Dropped) input()      {}
func (Lowered) input()      {}
func (Exited) input()       {}
func (Checked) input()      {}
func (AddedUp) input()      {}
func (AddedFailed) input()  {}
func (AddedStopped) input() {}
func (ExecStarted) input()  {}
func (CallStopped) input()  {}

// ---------- effects ----------

//go-sumtype:decl Effect

// Effect is what the executor does. Effects on one lease run in order, one at
// a time; each lease effect is answered by exactly one completion input.
type Effect interface{ effect() }

// JournalLease appends the lease's whole resulting state. Sync: fsync before
// anything after it runs (I1).
type JournalLease struct {
	Lease Lease
	Sync  bool
}

// JournalCall appends a call's record; calls never sync.
type JournalCall struct{ Call Call }

// Tombstone ends a lease's or a call's records.
type Tombstone struct {
	Lease LeaseID
	Call  CallID
}

// AskOwners sends one owner batch. Outside: an outside event triggered it.
type AskOwners struct {
	Batch   uint64
	Owners  []OwnerURI
	Fresh   bool
	Outside bool
}

// Every effect carries what running it needs, decided when the core
// emitted it: the machine never reads the state back.

// StartStep brings step Index up in the lease's unit. Restart: the step has
// leftovers; stop them first (hook first), except a converging launcher,
// which reruns over them. Hook: run the step's stop hook before the rerun.
type StartStep struct {
	ID        LeaseID
	Key       Key
	Epoch     uint64
	Index     int
	Step      Step // templates expanded
	Mark      LeaseMark
	Env       []EnvVar
	Cwd       AbsPath // where it runs, its hook included
	Checkout  AbsPath // a job's inputs are hashed under it; "" for none
	ReadyPort uint16  // the port a tcp or http probe dials; 0: it names none
	Within    Seconds
	Restart   bool
	Hook      bool
	Rerun     bool // an input rerun of a job that was up
}

// StopStep stops step Index for a shed or a failed start: its stop hook, then
// its processes and objects; scratch is removed. Step is expanded, as its
// start got it, or as frozen when an expansion fails at the stop; Env and
// Cwd are its hook's.
type StopStep struct {
	ID    LeaseID
	Key   Key
	Epoch uint64
	Index int
	Step  Step
	Run   StepRun
	Mark  LeaseMark
	Env   []EnvVar
	Cwd   AbsPath
}

// DeleteStep destroys step Index by its stop signal and grace, then KILL; no
// hooks. Data folders, objects and recorded SysV ids go.
type DeleteStep struct {
	ID    LeaseID
	Key   Key
	Index int
	Step  Step
	Run   StepRun
	Mark  LeaseMark
}

// RemoveLease removes the lease's folder and unit; its last effect.
type RemoveLease struct {
	ID  LeaseID
	Key Key
}

// Lower resolves a need's target into a plan: a need step's, or a client's.
// Source, PATH and Login are the needing lease's frozen ones: a recipe need
// is frozen from the same file at the same commit, a kind with the same
// toolchain.
type Lower struct {
	ID     LeaseID
	For    NeedFor
	Need   Need
	Owner  OwnerURI
	Name   string
	Source PlanSource
	PATH   string
	Login  []EnvVar
}

//go-sumtype:decl NeedFor

// NeedFor is what a Lower is for: need step Index of the lease, or the
// need a client added as Name, answering its request Req.
type NeedFor interface{ needFor() }

type ForStep struct{ Index int }
type ForAdded struct {
	Name string
	Req  ReqID
}

func (ForStep) needFor()  {}
func (ForAdded) needFor() {}

// CheckListeners asks who serves each port (I8).
type CheckListeners struct {
	ID    LeaseID
	Ports []uint16
}

type StartAdded struct {
	ID        LeaseID
	Key       Key
	Name      string
	Proc      Proc
	Mark      LeaseMark
	Env       []EnvVar
	ReadyPort uint16 // as StartStep's
	Epoch     uint64
}

// StopAdded stops one added proc, hook first: at a shed (stale once the
// epoch moves) or at a client's release (never stale). Proc and Env are
// what it was started with.
type StopAdded struct {
	ID      LeaseID
	Key     Key
	Epoch   uint64
	Name    string
	Proc    Proc
	Env     []EnvVar
	Run     StepRun
	Mark    LeaseMark
	Hook    bool
	Release bool
}

// StartExec runs an exec call's command as step "exec-<call>" of the lease;
// idempotent by that mark, since a call re-attaching after a restart asks
// again.
type StartExec struct {
	Call CallID
	ID   LeaseID
	Key  Key
	Mark LeaseMark
	Env  []EnvVar
}

// StopCall stops everything carrying the call's mark, and its exec step.
// The call's record stays until it completes, so a restart stops it again.
// CLI is set when the call ended for its owner's Ended read (I23), not for
// its CLI's exit: that process, by its handle and never its group, which
// is its caller's, stops too, so it starts no command after its call.
type StopCall struct {
	Call CallID
	Exec LeaseID
	Key  Key
	CLI  ProcHandle
}

// Reply answers a request: with Refusal, its failure; without, its result.
type Reply struct {
	Req     ReqID
	Lease   LeaseID
	Refusal *Refusal
	Exports []EnvVar
	Ports   []uint16 // an open's requested ports
	Warn    []string
	Reused  bool // the lease was ready when the request came, and nothing started since
}

func (JournalLease) effect()   {}
func (JournalCall) effect()    {}
func (Tombstone) effect()      {}
func (AskOwners) effect()      {}
func (StartStep) effect()      {}
func (StopStep) effect()       {}
func (DeleteStep) effect()     {}
func (RemoveLease) effect()    {}
func (Lower) effect()          {}
func (CheckListeners) effect() {}
func (StartAdded) effect()     {}
func (StopAdded) effect()      {}
func (StartExec) effect()      {}
func (StopCall) effect()       {}
func (Reply) effect()          {}

// Queue is where the executor runs an effect, in order, one at a time: a
// lease's step queue, or its client queue. A launcher's start waits on its own
// spawn, and a stop hook may release, so a client's effects never queue behind
// a step. The zero Queue runs at once.
type Queue struct {
	Lease  LeaseID
	Client bool
}

func QueueOf(e Effect) Queue {
	switch e := e.(type) {
	case StartStep:
		return Queue{Lease: e.ID}
	case StopStep:
		return Queue{Lease: e.ID}
	case DeleteStep:
		return Queue{Lease: e.ID}
	case RemoveLease:
		return Queue{Lease: e.ID}
	case Lower:
		_, client := e.For.(ForAdded)
		return Queue{Lease: e.ID, Client: client} // a client's need never waits behind the step that asked
	case CheckListeners:
		return Queue{Lease: e.ID}
	case StartExec:
		return Queue{Lease: e.ID}
	case StopCall:
		return Queue{Lease: e.Exec}
	case StartAdded:
		return Queue{Lease: e.ID, Client: true}
	case StopAdded:
		return Queue{Lease: e.ID, Client: e.Release} // a shed's stops come before its steps'
	case JournalLease, JournalCall, Tombstone, AskOwners, Reply:
		return Queue{}
	}
	return Queue{}
}
