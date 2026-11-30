# `lease`, candidate 2: the grant architecture

Goal: the long-term ideal architecture for `lease`, a machine-level, project-agnostic tool through which agents, and only agents, request, use and release reserved computation on Edo's MacBook and his Linux OVH box.

Labels: **measured** means I read it in code, a lane report or `ovh-facts.md`, or counted it. **inferred** means reasoned from measured facts. **guess** means a number nobody has measured. Lane reports are cited as A, B, C, D; the v1 design as v1.

The one idea, stated first: **`lease` grants, it does not wrap.** A lease is a folder, some ports, a mark and a containment unit, owned by one opaque owner. A project's own runtime runs inside that grant, unchanged, and keeps all its state inside the lease's folder. So deleting a lease never needs the project's code: the core kills its containment unit and removes its own folder. Everything else in this document follows from that.

---

## 1. The shape on one page

```
  agent shell (T3 scope on Linux)                         same machine, same user
 ┌──────────────────────────────┐
 │ lease get / run / exec / …   │──unix socket──┐
 │ (Go CLI, 4 ms start)         │               │
 │ lease run -- cmd: cmd runs   │               ▼
 │ HERE, in the caller's tree   │   ┌──────────────────────────────────────────┐
 └──────────────────────────────┘   │ lease daemon (same binary)               │
                                    │  core: pure reducer  step(S,in)->(S,eff) │
  plug-ins, all out of process:     │  world: journal, ports, effects          │
 ┌──────────────────────────────┐   │  platform: darwin.go | linux.go          │
 │ providers (one-shot planners)│◀──│  (≈10 OS operations)                     │
 │  lease-pg, lease-docker      │   └───────────┬──────────────────────────────┘
 ├──────────────────────────────┤               │ spawns, kills, watches
 │ owner sources (long-lived)   │◀──JSON-RPC────┤
 │  lease-t3 (+ optional hook)  │               ▼
 └──────────────────────────────┘   ┌──────────────────────────────────────────┐
  recipes: lease.toml in each repo  │ leases: one containment unit each        │
  (data, frozen into the lease)     │  Linux: lease-<id>.slice in lease.slice  │
                                    │  macOS: setsid groups + LEASE_MARK env   │
                                    │  ~/.lease/<id>/  (all the lease's state) │
                                    └──────────────────────────────────────────┘
```

| Component | What it is | Runs where |
|---|---|---|
| `lease` | One static Go binary: CLI, daemon (`lease daemon`), installer (`lease setup`) | CLI in the agent's shell. Daemon as a macOS LaunchAgent or a Linux systemd user service with linger |
| Core | A pure reducer over leases, owners, holds and steps, with no I/O | Inside the daemon |
| Platform | About ten OS operations, one file per OS, plus a fake for simulation | Inside the daemon |
| Providers | `lease-pg`, `lease-docker`: executables that turn a request into a plan. They never act | Child of the daemon, one call per new lease, about 4 ms |
| Owner sources | `lease-t3` and any other: answer "what phase is this owner in?" | Long-lived child of the daemon, stdio JSON-RPC |
| Recipes | `lease.toml` at a repo's root: data, templated, versioned | Read by the CLI at `get`, frozen into the lease |

Five rules carry the design:

1. **A lease owns a folder, ports, a mark and a unit.** Everything it starts lives in its unit and carries its mark. Everything it writes lives in its folder `~/.lease/<id>/`.
2. **The owner's phase decides the grade.** Active runs, dormant sheds (processes stopped, data kept), ended deletes. Unknown counts as active. No timers, no heartbeats.
3. **Only the core destroys.** Plug-ins and recipes describe; the core kills by verified identity and deletes only its own folders and marked objects.
4. **Long-lived processes leave the agent's tree, commands do not.** `lease get` starts servers in lease's units. `lease run -- cmd` runs `cmd` in the caller's own tree, so tests stay where they are today, under T3's memory cap on Linux.
5. **Exact or refused.** A lease reports the kind, version and size it resolved, and a mismatch with the request is a refusal, never a substitution.

---

## 2. Core data model (Go)

Go has no sum types, so each variant set is a sealed interface: an unexported marker method means only this package can add a variant. Constructors parse at the boundary, so internal code never sees an unparsed string.

```go
package core

// ---------- identities ----------

type LeaseID string // "<name>-<4 base32>", e.g. "db-7m2q"; only newLeaseID makes one
type CallID  string // one `lease run` connection; only the server makes one
type Mark    string // "l:<LeaseID>" or "c:<CallID>"; written on every object at birth

// OwnerURI is opaque to the core: "<scheme>:<opaque>". The core parses only the scheme,
// to route the question to the owner source that registered it. It never reads the rest.
type OwnerURI struct{ scheme, opaque string }
func ParseOwner(s string) (OwnerURI, error) // rejects empty parts, whitespace, > 512 bytes

// ---------- phases and grades ----------

type Phase uint8 // what an owner source answers
const (
	Ended   Phase = iota // irreversible for this URI
	Dormant              // alive but idle: settled, paused by policy
	Active
)

// Answer is a phase or the absence of one. Unknown never becomes Ended.
type Answer struct {
	Phase Phase
	Known bool
	Why   string // one line, shown by `lease why`
}
func (a Answer) Effective() Phase { if !a.Known { return Active }; return a.Phase }

type Grade uint8 // ordered so that want = max
const (
	GradeDelete Grade = iota
	GradeShed
	GradeRun
)
func gradeOf(p Phase) Grade { return Grade(p) } // Ended→Delete, Dormant→Shed, Active→Run

// ---------- references ----------

// Holder is whatever keeps a lease alive besides its owner.
type Holder interface{ holder() }
type HeldByOwner struct{ URI OwnerURI } // another owner ran `lease get <id>`
type HeldByLease struct{ ID LeaseID }   // a lease that needs this one
type HeldByCall  struct{ ID CallID }    // a running `lease run` that uses it

// ---------- the lease ----------

type Lease struct {
	ID      LeaseID
	Name    string    // unique per owner among live leases (I6)
	Owner   OwnerURI  // exactly one; a field, not a list, so zero or two cannot be written
	Holds   map[Holder]struct{}
	Plan    FrozenPlan  // immutable after creation; a different plan is a different lease
	Runs    []StepRun   // Runs[i] is the live state of Plan.Steps[i]
	State   LeaseState
	Epoch   uint64      // bumped on any change to Owner, Holds or State; destructive effects carry it (I4)
	Checkout AbsPath    // the git top level the recipe was read from; "" for provider-only leases
}

// LeaseState: the lease's own machine. Deleted leases leave the state; the journal keeps a tombstone.
type LeaseState interface{ leaseState() }
type Starting struct{ Next int }               // Runs[:Next] are up; Next is being brought up
type Ready    struct{ At Instant; Load LoadStamp }
type Degraded struct{ Step int; Cause Cause }  // a proc exited or a probe failed after Ready
type Failed   struct{ Step int; Cause Cause; Tail []string } // a start failed; everything started is stopped
type Shedding struct{ Next int }               // stopping in reverse order
type Shed     struct{}                         // no process alive; data, ports and objects kept
type Deleting struct{ Next int }               // tearing down in reverse order; then removed

type Cause struct {
	Kind string // "exit", "probe", "oom", "job", "foreign-listener", "provider", "checkout-gone"
	Line string // one human line for the error grammar
}

// ---------- the frozen plan ----------

type FrozenPlan struct {
	Contract  uint16            // recipe or provider contract major it came from (1)
	Source    PlanSource        // recipe file sha256 and path, or provider name and version
	Resolved  map[string]string // what was actually chosen: "pg"="16.11", "engine"="native", "image"="sha256:…"
	Steps     []Step            // topologically ordered
	Exports   []Export          // KEY=template, printed by get and merged by run
	SocketMax int               // longest socket tail any step declares; checked by newSocketDir
}

// Step: the only five things that touch the machine, plus Need, which touches only the core.
type Step interface{ step(); Name() string }

type Dir struct {
	Name  string
	Class DirClass // Scratch (removed at shed) or Data (removed at delete)
}
type DirClass uint8
const ( Scratch DirClass = iota; Data )

type Port struct {
	Name  string
	Fixed uint16 // 0: allocated from the band. Non-zero: a claim on that exact port (gtm's 5173)
	Block uint8  // 1 for one port; n for a contiguous block a runtime allocates inside
}

type Proc struct { // a long-lived process tree the lease supervises
	Name       string
	Argv       []Template
	Cwd        RelPath    // relative to Checkout or to the lease folder
	Env        []EnvVar   // templates; the core adds LEASE_MARK, TMPDIR, and on Linux LEASE_SLICE
	Ready      Probe
	StopSignal Signal     // TERM by default; INT for Postgres's fast shutdown
	MemMax     Bytes      // 0: none. Linux: MemoryMax on the unit. macOS: refused as unenforceable (see §6)
}

type Job struct { // a command that must exit 0
	Name     string
	Argv     []Template
	Cwd      RelPath
	Env      []EnvVar
	Inputs   []Glob     // when set, the job reruns at get or run if their content hash changed
	Leaves   bool       // its children stay as the lease's processes (a launcher such as `sandbox up`)
	Output   OutputSpec // none, stdout JSON, or a JSON file; fields feed Exports
	Courtesy Courtesy   // optional argv the core TRIES before it stops or deletes; never required
}
type Courtesy struct{ Stop, Down []Template; Deadline Seconds }

type Object struct { // something an external manager holds: container, volume, VM
	Name   string
	Create []Template // must put the mark on the object (a label, a name); the provider guarantees it
	Find   []Template // prints the ids of objects carrying the mark, one per line
	Stop   []Template // per id, at shed; empty: leave it running
	Start  []Template // per id, at resume
	Delete []Template // per id, at delete; "not found" counts as deleted
	Env    []EnvVar
}

type Need struct { // another lease this one holds while it is not Shed
	Name string
	Of   NeedTarget
}
type NeedTarget interface{ needTarget() }
type NeedRecipe  struct{ Recipe string; Params Params } // private: a child lease owned by the same owner
type NeedMachine struct{ Name string }                   // shared: a machine lease declared in config

type Probe interface{ probe() }
type ProbeNone struct{}
type ProbeTCP  struct{ Port string }
type ProbeHTTP struct{ Port, Path string; Want StatusRange }
type ProbeCmd  struct{ Argv []Template }

// ---------- live state of each step ----------

type StepRun interface{ stepRun() }
type NotYet     struct{}
type DirMade    struct{ Path AbsPath; Dev, Ino uint64 }      // identity checked before removal (I3)
type PortsHeld  struct{ First uint16; Count uint8 }          // kept through shed; freed at delete
type ProcUp     struct{ H ProcHandle; Since Instant }
type ProcDown   struct{ Last ProcHandle; Exit ExitInfo }
type JobDone    struct{ InputsHash Hash; Out map[string]string }
type ObjectsUp  struct{ IDs []string; Running bool }
type NeedHeld   struct{ ID LeaseID }

// ProcHandle is a process's kernel identity. A pid alone is never enough.
type ProcHandle struct {
	Pid     int
	StartUs int64  // start time in µs; a reused pid has another start time
	Unit    string // Linux: "lease-<id>-<step>.service"; macOS: ""
}

// ---------- calls and quiet ----------

type Call struct {
	ID      CallID
	Owner   OwnerURI      // the caller's owner, for rights and for quiet ordering
	Uses    []LeaseID     // each held by HeldByCall{ID} while the call lives
	Ports   PortsHeld
	Scratch AbsPath       // its TMPDIR, removed when the call ends
	Quiet   QuietState
}
type QuietState interface{ quiet() }
type NoQuiet     struct{}
type QuietWaiting struct{ Ticket uint64 }
type QuietHeld   struct{ Since Instant }

// ---------- the whole state ----------

type State struct {
	Leases  map[LeaseID]*Lease
	Calls   map[CallID]*Call  // live connections only; a dropped connection removes its call
	Answers map[OwnerURI]Answer
	Ended   map[OwnerURI]Instant // every URI ever read as Ended (I5)
	Ports   map[uint16]LeaseOrCall
	Quiet   []CallID // FIFO; head holds it
}
```

What the types rule out:

- A lease with no owner or two owners (one field).
- A plan edited after creation (`FrozenPlan` is a value with no setters; `get` with other params is a conflict, not an update).
- A socket path over the OS limit (`newSocketDir` is the only constructor and refuses `len(dir)+SocketMax > 100`).
- A process identified by pid alone (`ProcHandle` carries the start time).
- An unknown owner treated as ended (`Answer.Effective` maps unknown to `Active`).
- A grade computed any other way than `max` (one function, `want`, below).

### 2.1 The release rule

```go
// want is the only place a grade is decided.
func want(s *State, l *Lease) Grade {
	g := gradeOf(s.Answers[l.Owner].Effective())
	for h := range l.Holds {
		g = max(g, gradeOfHolder(s, h)) // owner holder: its phase; lease holder: Run if it is not Shed;
	}                                   // call holder: Run while the call is live
	return g
}
```

A dormant owner whose lease another active owner holds keeps the lease running. An ended owner's lease stays while any holder is alive, and is deleted when the last one goes.

### 2.2 The lease state machine

| From | Input | To | Effects |
|---|---|---|---|
| (none) | `get` with a new (owner, name) | `Starting{0}` | journal the lease, then make step 0 |
| `Starting{i}` | step i up (dir made, ports held, proc ready, job exit 0, objects found, need ready) | `Starting{i+1}` or `Ready` | next step; at the end, print exports |
| `Starting{i}` | step i failed | `Failed` | stop started steps in reverse, keep logs |
| `Ready` | proc exit, or a re-probe at `get` fails | `Degraded` | none; the next `get` restarts the step |
| `Degraded`, `Failed`, `Shed` | `get` or `run` by owner or holder | `Starting{first not up}` | resume: same ports, same folder |
| `Ready`, `Degraded`, `Starting` | want = Shed | `Shedding{n-1}` | courtesy stop, then stop procs, stop objects, remove scratch, release holds on needs |
| `Shedding{0}` | done | `Shed` | |
| any | want = Delete, verified fresh (I4) | `Deleting{n-1}` | courtesy down, kill unit, delete objects, remove folder, free ports |
| `Deleting{0}` | done | removed | tombstone in the journal |
| `Starting`, `Ready` | a job's `Inputs` hash changed, seen at `get` or `run` | `Starting{that job}` | rerun that job and every later step that depends on it |

Steps have their own small machine (`NotYet → up → down → NotYet`), shown by the `StepRun` variants. There is no restart policy: a dead proc makes the lease `Degraded`, and the next `get`, `run` or `exec` brings it back. No failure class in lane A needs automatic restarts (inferred), and an automatic restart hides crashes from the agent.

### 2.3 Owners in the core

The core knows four built-in owner schemes. Anything else goes to an owner source.

| Scheme | Phase | Use |
|---|---|---|
| `call:<CallID>` | Active while the `lease run` connection is open, then Ended | Ryuk semantics for a lease that lives for one command |
| `pid:<pid>@<startUs>` | Active while that process lives, then Ended | Any harness with no owner source |
| `machine:<name>` | Dormant while `<name>` is declared in machine config, Ended once removed | Shared infrastructure, such as the Mac's Docker VM |
| any other | asked of the owner source registered for the scheme; Unknown if none answers | `t3:` and the rest |

The CLI finds the caller's owner from machine config, never from code:

```toml
# ~/.config/lease/config.toml (written by `lease setup` and by each plug-in's installer)
[owner]
from = ["$LEASE_OWNER", "t3:thread/$T3CODE_THREAD_ID"]   # first non-empty after expansion wins
```

The core contains no T3 name. The `lease-t3` installer adds the second line. With neither variable set, `lease get` refuses and names `lease run` (a call-scoped lease) as the way forward.

---

## 3. Invariants

Each invariant says how the design holds it and how the deterministic simulation (DST) checks it. The DST drives the real reducer with a seeded random schedule against a fake platform and fake plug-ins. Its faults: daemon crash between any two effects, pid reuse, a process escaping its group, stale and reordered owner answers, owner sources that die or answer Unknown, foreign listeners on leased ports, effects that fail or half-succeed, and objects created by others with look-alike names. It checks I1 to I12 after every step, and L1 to L2 when a run goes quiet.

| # | Invariant | How the design holds it | How DST checks it |
|---|---|---|---|
| I1 | **Single writer.** Only the daemon changes lease state, and the journal record of an intent precedes the effect it describes. | The reducer returns effects; the executor appends the journal record and fsyncs records that precede a delete, then acts. The CLI only reads the snapshot. | Crash after every journal append and before every effect; replay; assert the world never holds an object the journal does not explain. |
| I2 | **Mark before effect.** Every process, object and folder the core creates carries its lease's mark from its first instant. | Linux: the unit is created before exec, in `lease-<id>.slice`. macOS: `LEASE_MARK` in the env at exec. Objects: the provider's `Create` argv carries `--label lease.mark=<mark>`, checked by a plan validator that refuses a `Create` without `${mark}`. Folders: under `~/.lease/<id>/`. | Fake world records the mark at creation; any unmarked object created by the core fails the run. |
| I3 | **Destroy only by verified identity.** No input to any destructive effect is a name, pattern or port. The effect names a `ProcHandle`, a unit, an object id found by `Find` with the mark, or a `DirMade` (path, dev, inode), and the executor re-checks it immediately before acting. | One `destroy` function per resource kind, each re-reading identity (start time, cgroup membership, label, `lstat` dev and inode) in the same step. Folder removal refuses any path outside `~/.lease/<id>/` after `realpath`, and never follows symlinks. | Pid reuse between record and kill; a look-alike container without the mark; a symlink planted inside a lease folder pointing outside. Assert none is touched. |
| I4 | **Nothing is destroyed while wanted.** Delete runs only if `want = Delete` holds on owner answers read after the lease's last `Epoch` change; shed only if `want ≤ Shed` on such answers. Unknown is Active. | Destructive transitions carry the epoch; the executor re-reads the answers it needs (one batched `phase` call) and drops the transition if the epoch moved or any answer changed. | Stale answers, answers that flip between read and act, a `get` arriving between decision and effect. Assert no delete with a live ref. |
| I5 | **Ended is final.** Once a URI was read as Ended, it stays Ended. A later Active answer for it is a contract violation: logged, and new leases for that URI refused. | `State.Ended` is journaled. The owner-source contract requires a returning thread to get a new URI or to have been only Dormant. | An owner source that flips Ended back to Active; assert no lease resumes under it. |
| I6 | **Unique claims.** A port in the band, a fixed port and an (owner, name) pair each belong to at most one live lease or call. | One port map in the state; allocation and `get` are reducer steps, so they are serial. | Concurrent `get`s with the same key and racing port requests; assert uniqueness after every step. |
| I7 | **Ready means mine.** A lease is `Ready` only if every probed listener belongs to a process in the lease's unit (or carries its mark), or is published by an object carrying its mark. | The probe asks the platform for the listener's pid (Linux `/proc/net/tcp*` inode to pid; macOS `proc_pidfdinfo`), then checks membership. | Foreign listeners on leased ports, including on `::1` only. Assert `Ready` never reached. |
| I8 | **Exact or refused.** Every request field (`major`, `extensions`, `image`, `cpu`, `mem`, `disk`, `max_connections`) equals the matching `FrozenPlan.Resolved` field, or the `get` fails with `mismatch`. | The provider returns `Resolved`; the core compares before creating anything. A provider that cannot satisfy a field returns `unsatisfiable` with a `next`. | Fake providers that resolve a nearby version; assert refusal. |
| I9 | **Short sockets.** Every socket dir plus the plan's declared tail fits the OS limit (104 bytes on macOS, 108 on Linux, checked against 100). | `newSocketDir` is the only constructor. Lease folders are `~/.lease/<6 chars>` (24 bytes on the Mac, measured length of `/Users/edo`). | Generated plans with long tails; assert no plan with an over-long path reaches `Starting`. |
| I10 | **No wait on the dead.** Every CLI call returns within `--max`. A quiet grant goes only to a connected call; a dropped connection removes its ticket and its holds. | Calls exist only while their connection does; the server deletes the call on EOF. | Drop connections at random, including the quiet holder's; assert the next ticket is granted and no hold survives. |
| I11 | **Daemon restarts touch nothing.** Restarting or upgrading the daemon stops no leased process. | Linux: leases live in `lease.slice`, not in `lease.service`'s cgroup. macOS: `AbandonProcessGroup=true` and `setsid` children. On start the daemon re-adopts from the journal and verifies each handle. | Crash the daemon mid-start, mid-shed, mid-delete; assert every surviving process is adopted or (if its lease was deleting) killed, never left unexplained. |
| I12 | **The core deletes only what it made.** No effect removes a folder, process or object that is not recorded in a lease's runs with its mark. Caches and seed stores of tools and runtimes are never touched. | There is no API that takes an arbitrary path or id. A recipe cannot name a path outside its lease folder as a `Dir`. | Plant tool caches and runtime seed stores in the fake file system; assert untouched after every run. |

Liveness, checked once a DST run goes quiet:

- **L1 No leak after the owner ends.** If every ref of a lease is Ended and the owner source answers, the next reconcile of that lease leaves no marked process, object, port or folder. DST ends every owner, runs to quiet, and asserts the fake world holds nothing marked.
- **L2 Crash convergence.** After a crash at any point, one reconcile pass makes journal and world agree: a marked thing whose lease is live is adopted, a marked thing whose lease was deleting is destroyed, and a marked thing with no journal record (power loss after creation) is destroyed only if its mark's lease folder has no live owner file. DST crashes at every effect boundary and asserts agreement after one pass.

The DST is the core's main test, about 1,500 lines (guess). A small real-OS suite runs the same scenarios on each platform with real processes: SIGKILL the daemon at fault points, then check adoption. TLA+ is not needed while the protocol stays this size (B).

---

## 4. The agent interface

Eight verbs. A skill of at most 40 lines teaches them. Agents never supply ports, paths, instance numbers or their own identity.

### 4.1 Output grammar

- Success prints at most six `KEY=VALUE` lines on stdout. The first is `LEASE=<id>`. The last is the status line, `READY=<how> LOAD=<1-min load>/<cores>`, plus `WARN=<text>` the first time a warning applies to that lease.
- A failure is one stderr line, `lease: <code>: <cause>; next: <command>`, then at most eight lines of log tail prefixed `| `.
- `--json` prints the same content as one object, for scripts.

### 4.2 Commands

| Command | What it does | Success output | Blocks |
|---|---|---|---|
| `lease get <recipe\|kind> [name=N] [k=v…] [flag…] [--for parent\|root]` | Makes or resumes the caller's lease named N (default: the recipe name) and waits until ready. Idempotent: same owner and name returns the same lease. Different params for an existing name is a `conflict`. `--for` makes the caller's parent or root owner the owner, through the owner source's `ancestors`. | `LEASE=db-7m2q`, the recipe's exports, `READY=0.9s\|reused\|resumed LOAD=6.1/12` | until ready or `--max` (default 100 s); the start continues in the daemon |
| `lease get <lease-id>` | Holds another owner's lease and resumes it if shed. The holder may `get`, `run` and `exec`, never `stop` or `rm`. | the same | the same |
| `lease run [<lease\|recipe>,…] [--ports a,b] [--quiet] [--max S] -- <cmd…>` | Runs `cmd` as a child of the CLI, in the caller's own process tree, with the leases' exports, its own `TMPDIR`, `PORT_<NAME>` per requested port, and `LEASE_MARK=c:<call>`. Holds each lease for the call's life. A recipe name with no long-lived step is instantiated per call. At exit, kills any process still carrying the call's mark and removes its `TMPDIR`. | the command's own output, then one stderr line `lease: exit=0 48s load=9.8→11.0/12` | until `cmd` ends |
| `lease exec <lease> -- <cmd…>` | Runs `cmd` inside the lease's unit, with its env. Whatever `cmd` leaves running joins the lease. For a runtime's own verbs: `pnpm -s sandbox restart api`. | `cmd`'s output, streamed, and its exit code | until `cmd` ends |
| `lease stop <lease>` | Sheds now: processes stopped, scratch removed, data, ports and objects kept. A later `get` resumes it. Owner or its ancestors only. | `STOPPED=<id>` | until done |
| `lease rm <lease>` | Deletes now. Refused while another owner holds it. Owner or its ancestors only. | `REMOVED=<id> FREED=<bytes>` | until done |
| `lease ls [--all]` | One line per lease: `id name state exports-head owner age`. `--all` lists every lease on the machine with its owner's one-line `why` and holders, plus one line for quiet and load. | lines | no; reads the snapshot |
| `lease why <lease\|pid\|port\|path>` | Who owns and holds it, its state, and the last five journal lines about it. For a pid, port or path that no lease owns, says so. | lines | no |
| `lease logs <lease> [step] [--tail N] [--grep RE]` | Log lines of the lease's processes and jobs | lines | no |

Internal verbs, not taught: `lease daemon`, `lease setup`, `lease doctor`, `lease owns <pid…>` (the kill guard's fast lookup).

### 4.3 Exit codes

| Code | Meaning |
|---|---|
| 0 | ok |
| 2 | refused (rights, held, conflict, bad params, missing owner, socket path) |
| 3 | still waiting at `--max`; the work continues; rerun the same command |
| 4 | start failed (job exit, probe timeout, proc exit) |
| 5 | foreign: a process outside the lease holds one of its ports |
| 6 | mismatch or unsatisfiable: the machine cannot give exactly what was asked |
| 7 | daemon unavailable |
| `run` and `exec` | the command's own code; 125 when the lease failed before the command ran |

### 4.4 Error lines, exactly

```
lease: refused: no owner (LEASE_OWNER and T3CODE_THREAD_ID are unset); next: lease run <recipe> -- <cmd>
lease: refused: db-7m2q belongs to t3:thread/9f1c… ("Findings review"); a holder may use it, not stop it; next: lease get db-7m2q
lease: refused: sandbox-k1z9 is held by t3:thread/77ab… ("Iris verify"); next: lease stop sandbox-k1z9, or wait for that thread
lease: conflict: db exists with major=16; next: lease get pg name=db17 major=17
lease: missing: pg needs major; next: lease get pg major=16|17|18
lease: mismatch: pg major=16 extensions=vector: native 16 has no vector here, docker is not configured; next: lease get pg major=17 extensions=vector
lease: start-failed: sandbox-k1z9: job up exited 1 after 3.2s; next: lease logs sandbox-k1z9 up
| Error: Cannot find module '@amoreg/platform-shared'
lease: foreign: port 21412 of app-q2w3 is held by pid 4411 (node, cwd ~/dev/x), not by the lease; next: lease why 21412
lease: waiting: sandbox-k1z9 still starting (job up, 1m40s); next: rerun the same command
lease: waiting: quiet held by t3:thread/3c2d… ("Bench") for 4m12s; next: rerun with run_in_background
lease: refused: socket dir for sandbox would be 107 bytes (max 100); next: report the recipe (socket_tail too long)
lease: contract: lease.toml says lease = 2, this lease knows 1; next: upgrade lease
lease: daemon: no answer on ~/.lease/d.sock after 2s; next: lease doctor
lease: killed 1 leftover process (node, pid 51234) that the call started; to keep a process, use lease get or lease exec
```

`WARN` lines, once per lease:

```
WARN=mem is not enforced on macOS; the lease runs uncapped
WARN=engine=docker (native pg 16 lacks vector on this machine)
```

### 4.5 Cost of each command

Latency targets are B's (T1 to T4), set against Go's measured 3.6 ms start and 6 µs socket round trip (B, measured). Tokens assume about 4 characters a token (guess).

| Command | Lease's own latency | Tokens in / out |
|---|---|---|
| `get` of a ready lease | p50 ≤ 10 ms (one round trip plus one re-probe) | 10 / 30 |
| `get`, new lease from a recipe | ≤ 20 ms plus the resource's own start; plus about 4 ms for a provider plan | 12 / 40 |
| `run` | ≤ 10 ms before `cmd` starts, ≤ 5 ms after it ends | 15 / 15 plus the command's own |
| `exec` | ≤ 15 ms before `cmd` starts (a transient unit on Linux, guess 5 ms over D-Bus) | 15 / the command's own |
| `stop`, `rm` | ≤ 10 ms plus the processes' own shutdown | 6 / 8 |
| `ls`, `why`, `logs` | ≤ 10 ms; ≤ 50 ms reading the snapshot with the daemon down | 4 / 40 to 120 |
| Skill read, once per session | 0 | 1,200 / 0 |

A typical builder session (one database, one app stack, three test runs, one log read) costs about 1,400 tokens in and 250 out (inferred from the table), against 3,000 to 10,000 tokens of hand-run setup today (v1 §1.7 estimate). Teardown costs zero calls: the owner's phase does it.

---

## 5. The three plug-in contracts

All three share one rule: **a plug-in describes, the core destroys.** No plug-in receives a destructive capability, so a buggy plug-in can fail a start but cannot remove another owner's thing.

### 5.1 Providers: `lease-provider/1`

**What:** an executable that turns a request for a kind into a `FrozenPlan`. Two ship with lease: `lease-pg` and `lease-docker`. Neither is in the core binary.

**Where it runs:** on the same machine, as a one-shot child of the daemon, once per new lease (never on a hit, never at teardown). It may read the machine (find binaries, check `docker info`), but not change it.

**Why out of process:** the core then holds no kind knowledge at all, and a kind's knowledge (Postgres flags, Docker teardown flags) ships and versions on its own. One-shot means nothing to supervise, and a crash fails one `get`. The plan is frozen, so teardown never needs the provider, even after it was upgraded or removed. That answers the Terraform flaw B names, where destroying needs the plug-in that made the thing.

**Protocol:** JSON on stdin, JSON on stdout, exit 0.

```json
// request
{"contract":1,"op":"plan","kind":"pg",
 "params":{"major":"16","extensions":["vector"],"databases":["app","app_test"],"max_connections":"200"},
 "machine":{"os":"darwin","arch":"arm64","config":{"docker":{"host":"colima","vm":"docker-vm"}}},
 "lease":{"id":"db-7m2q","dir":"/Users/edo/.lease/7m2q","mark":"l:db-7m2q"}}
// reply
{"contract":1,"plan":{"resolved":{"pg":"16.11","engine":"native","extensions":"vector 0.8.7"},
 "steps":[…],"exports":[…],"socket_tail":19}}
// or
{"contract":1,"unsatisfiable":{"field":"extensions","line":"native pg 16 lacks vector","next":"lease get pg major=17 extensions=vector"}}
```

**Versioning:** `contract` is a major. Minors only add optional fields. The daemon refuses a provider whose major it does not know, with `lease: contract: …`. A frozen plan records its contract major, and the core keeps reading every plan major it ever shipped, so a lease outlives any provider upgrade.

**`lease-pg`** (about 600 lines, guess) knows: native binaries by absolute path for the exact major (Homebrew's `postgresql@N` on the Mac, `/usr/lib/postgresql/N/bin` on Linux), extension availability by the `.control` file under that major's `sharedir`, and the docker engine as fallback when the native major or extension is missing and config allows it. Its plan: `Dir data`, `Dir sock`, `Port pg`, `Job initdb`, `Proc postgres -D … -p … -k <sock> -c max_connections=N` with `StopSignal: INT` and `Ready: ProbeCmd pg_isready`, `Job createdb` per database, and, when the recipe gives a `template`, a `Job` with the recipe's `Inputs` that runs the recipe's migrate command and then makes `<db>_template`. Resetting a database is `lease exec db -- lease-pg reset <db>` (drop and recreate from the template, under a second on a warm template, B's T5).

On the OVH box: native PG17.12 with pgvector 0.8.7 (measured, `ovh-facts.md`). A request for major 16 resolves to the docker engine with an exact image (`postgres:16` or `pgvector/pgvector:pg16` by digest), since native docker needs no VM there.

**`lease-docker`** (about 700 lines, guess) knows: containers, compose projects, volumes and networks, all labelled `lease.mark=<mark>`, created with exact `--cpus` and `--memory` when asked, deleted with `docker rm -fv` and `compose down -v` in the order containers, networks, volumes (Ryuk's order). It never runs `docker context use` and never changes `currentContext`: every argv gets `DOCKER_HOST` explicitly. Where Docker lives is machine config, not code:

| Config | Mac (measured: Colima present) | OVH (measured: Docker 29.10, `edo` in `docker`) |
|---|---|---|
| `docker.host` | `colima` | `native` |
| `docker.cmd` | `["docker"]` | `["docker"]` (`["sudo","-n","docker"]` would also be a config line) |
| `docker.vm` | `docker-vm`, a machine lease (below) | none |

On the Mac, the shared VM is a **machine lease** declared in config:

```toml
[machine.docker-vm]
kind = "docker-vm"            # planned by lease-docker
cpu = 6
memory = "16GiB"              # Edo's 6/16 (lane A, F5)
disk = "100GiB"
arch = "aarch64"
```

Its owner is `machine:docker-vm`, which is always Dormant, so it runs only while some lease that needs it is not shed, and stops (keeping its disk and image cache) when none does. It is deleted, with `colima delete --data`, only when its config entry is removed or changed. A container request larger than the shared VM gets a private VM of exactly that size, owned by the requesting lease and deleted with it with `--data`. Nobody resizes the shared VM, which removes F5's resize wars.

### 5.2 Project recipes: `lease.toml`, contract `lease = 1`

**What:** a data file at a repo's root, describing how that repo's resources come up inside a grant. Templated (`${port.web}`, `${dir.data}`, `${need.db.DATABASE_URL}`, `${out.webUrl}`, `${flags}`, `${checkout}`, `${home}` (the user's home), `${mark}`), never executable on its own.

**Where it runs:** nowhere. The CLI reads it from the caller's git top level at `get`, validates it, and sends it to the daemon, which freezes it into the lease (the file's bytes and hash go into the lease folder). The steps it names run inside the lease's unit, in the recorded checkout.

**Why data and frozen:** old commits keep working, because the lease runs the recipe it was created with, and a checkout on an old commit carries an old `lease.toml` whose major the core still reads. Teardown needs only the frozen plan, so a deleted or rewritten checkout cannot block it. Data rather than code keeps every destructive action in the core.

**Schema (contract 1):**

```toml
lease = 1                                  # contract major; required

[recipe.<name>]
summary = "<one line>"
flags   = { <word> = ["--arg", …] }        # bare words on `lease get`; expand into ${flags}
params  = { <key> = "<default or 'required'>" }
dirs    = ["data", "home"]                 # Data class; every lease also gets "scratch"
ports   = ["web", "api"]                   # or { web = { fixed = 5173 } } or { app = { block = 16 } }
socket_tail = 67                           # longest socket name a runtime makes under a lease dir
needs   = { db = { recipe = "db" } }       # or { use = "pg", major = "16", … }, or { machine = "docker-vm" }
env     = { KEY = "template" }             # given to every step
export  = { KEY = "template" }             # printed by get, merged by run

[[recipe.<name>.step]]                      # in order
proc | job = "<name>"
run    = ["argv", "…"]
cwd    = "relative/to/checkout"
env    = { … }
ready  = "tcp:web" | "http:web/health" | "cmd:<argv>"
inputs = ["glob", …]                        # jobs only
leaves = true                               # jobs only
output = "json" | { file = "template" }     # jobs only
courtesy = { stop = […], down = […], deadline = 30 }
stop_signal = "INT"                         # procs only
```

**Versioning:** `lease = N` is a major. Minor additions are optional keys that older cores reject with `contract`, so a recipe that needs a newer core fails closed. The core reads every recipe major it ever shipped, upgrading old ones inside the core (Terraform's state upgrade, turned around, as B proposes).

### 5.3 Owner sources: `lease-owner/1`

**What:** a process that answers one question for the URIs of the schemes it registers: what phase is this owner in? Optionally it also names an owner's ancestors, for `--for parent|root` and for rights.

**Where it runs:** on the same machine as the daemon and the agent platform it reads, as a long-lived child the daemon supervises. Each machine's `lease` talks only to its own owner sources; nothing crosses machines (C §3.4: OVH builders launched from the Mac have no parent link, measured).

**Why out of process and long-lived:** the agent platform's schema and its quirks change on the platform's schedule, not the core's. A long-lived source can keep a read connection open and turn the platform's events into hints. A dead source means Unknown for its schemes, which keeps everything (I4), so its failure is always safe.

**Protocol:** JSON-RPC 2.0 over stdio, MCP-style handshake.

```json
→ {"method":"initialize","params":{"protocol":"lease-owner/1"}}
← {"result":{"protocol":"lease-owner/1","schemes":["t3"]}}
→ {"method":"phase","params":{"owners":["t3:thread/9f1c…","t3:thread/9f1c…/agent/a91c…"]}}
← {"result":[{"owner":"t3:thread/9f1c…","phase":"active","why":"open thread \"Findings review\""},
            {"owner":"t3:thread/9f1c…/agent/a91c…","phase":"ended","why":"helper finished 13:02"}]}
→ {"method":"ancestors","params":{"owner":"t3:thread/77ab…"}}
← {"result":["t3:thread/12cd…","t3:thread/0e9a…"]}      // parent first, root last
← {"method":"changed","params":{"owners":["t3:thread/9f1c…"]}}   // notification, a hint only
```

Rules a source must follow: `ended` only when irreversible for that URI (I5); any doubt, error or schema mismatch answers `unknown`; answers come from the platform's durable record, never from a process being alive, so a paused agent is Active with no heartbeat.

**`lease-t3`** (about 900 lines with its hook, guess) is T3's source. It reads T3's state database read-only and watches its WAL for hints (C: written at least every 2 s; `t3 thread show` costs 0.28 s, too slow to poll many owners, measured). Its mapping:

| T3 fact | Phase |
|---|---|
| thread open, running or paused (usage limit included) | active |
| thread settled | dormant |
| thread settled and its own worktree removed | ended |
| thread archived or deleted | ended |
| helper `…/agent/<id>` still in the parent's `pendingBackgroundTasks`, or the parent itself active and the helper never seen ending | active |
| helper left `pendingBackgroundTasks` | ended |
| T3 unreachable, schema version not the one it pins | unknown |

It ships two optional Claude Code hooks, installed into the user's hook dispatcher, never into the core:

- **The stamper** (PreToolUse on Bash). Only for a command whose text contains `lease`, it prefixes `LEASE_OWNER=t3:thread/<thread>/agent/<agent_id>` so a helper's leases end with the helper. A command without `lease` pays one shell substring test. Without the stamper, helpers' leases belong to their thread, which is coarser but never wrong: they shed when the thread settles.
- **The kill guard** (PreToolUse on Bash). For `kill`, `pkill`, `killall` and `lsof … | xargs kill` patterns, it resolves the target pids and calls `lease owns <pid…>`. It refuses only a kill that would hit another owner's leased process, naming that owner and `lease why <pid>` (A: the one refusal lease may impose). This replaces the logbook's guard.

**Built-in fallbacks** (no plug-in): `call:`, `pid:` and `machine:` (§2.3), plus the config `owner.from` list. A plain Claude Code terminal session, `claude -p` or another harness gets `pid:` ownership by setting `LEASE_OWNER=pid:$PPID@…` in its own environment, or uses call-scoped leases.

---

## 6. The platform interface

```go
type Platform interface {
	// containment
	Spawn(l LeaseID, step string, s SpawnSpec) (ProcHandle, error) // in the lease's unit, with LEASE_MARK
	Members(l LeaseID) ([]ProcHandle, error)                        // every live process of the lease
	Kill(l LeaseID, step string, sig Signal, grace time.Duration) error // step "" = the whole lease
	Watch(h ProcHandle) <-chan ExitInfo                              // exit, with OOM named where the OS can
	Same(h ProcHandle) bool                                          // still this pid with this start time
	Marked(m Mark) ([]ProcHandle, error)                             // processes whose env carries the mark
	// ports
	Hold(port uint16) (Held, error)                                  // bind 127.0.0.1, ::1 and the wildcard, no reuse flags
	ListenerOf(port uint16) (pid int, ok bool)
	// facts
	SocketRoot() AbsPath
	Load() LoadStamp                                                 // 1-min load and logical cores
}
```

Ten operations. Everything else (ports band, journal, folders, plug-in RPC, reducer) is the same code on both OSes. There is no `clone` operation: no in-scope failure needs copy-on-write (see §12), and the OVH box has none (ext4, `cp --reflink=always` fails, measured).

| Operation | macOS (LaunchAgent `lease`) | Linux (user service `lease.service`, linger) |
|---|---|---|
| Spawn | `fork`, `setsid`, `exec` from the daemon; env carries `LEASE_MARK`; stamp `(pid, start µs)` from `proc_pidinfo` | D-Bus `StartTransientUnit` for `lease-<id>-<step>.service` in `lease-<id>.slice` inside `lease.slice`; `Type=exec` for procs, `Type=oneshot` with `RemainAfterExit=yes` for jobs with `leaves = true`, so a launcher's children stay in its cgroup after it exits (inferred from systemd's semantics; proven in U1) |
| Members | process group members plus `Marked(l:<id>)`, each re-stamped | `cgroup.procs` of `lease-<id>.slice`, recursive |
| Kill | each member by verified stamp, `sig`, grace, then SIGKILL | `systemctl --user kill --signal`, grace, then `cgroup.kill` on the slice (kernel 7.0, measured) |
| Watch | `kqueue EVFILT_PROC NOTE_EXIT`, re-checked after registering | pidfd for the leader; `cgroup.events` `populated 0` for the tree; `memory.events` `oom_kill` names the cause |
| Same | `proc_pidinfo` start time equal | `/proc/<pid>/stat` start time equal and still in the lease's cgroup |
| Marked | scan with `sysctl KERN_PROCARGS2` for `LEASE_MARK=` | scan `/proc/*/environ` (same uid) |
| Hold, ListenerOf | the same Go code; listener pid by `proc_pidfdinfo` | the same Go code; listener pid by socket inode in `/proc/net/tcp{,6}` |
| SocketRoot | `~/.lease` (lease folders are short enough) | `~/.lease` (on disk; `/tmp` is a 16 GB RAM tmpfs there, measured) |
| Load | `getloadavg`, `hw.logicalcpu` | `/proc/loadavg`, `nproc` (24 logical CPUs, measured) |

**The port band:** 20000 to 32767 on both machines, below both ephemeral ranges (macOS 49152 to 65535, OVH 32768 to 60999, both measured), so no outgoing connection ever takes a leased port. The daemon holds each port with listening sockets until the step that binds it starts.

**What T3's systemd scopes force on Linux** (C, read in T3's code; matched by the OVH symptom):

1. T3 stops an agent's `t3code-claude-*.scope` when its session ends and stops the whole agents slice when its server starts. So **the CLI never forks a long-lived process**: every proc and every job with `leaves` is spawned by the daemon, in `lease.slice`, which is a sibling of `app-t3code.slice`, never inside it.
2. The daemon itself must not be in T3's tree, so it is its own user unit, started at boot by linger (`Linger=yes`, measured).
3. Leased processes live in **separate units** from `lease.service`, so a daemon restart or upgrade kills none of them (I11).
4. `lease run`'s command stays in the agent's scope on purpose. It is the agent's own work, it should die with the agent's session, and it stays under T3's memory cap.
5. A runtime that makes its own systemd scopes (eve's practice host runs `systemd-run --user --scope`, measured) would escape the lease's slice. The core therefore exports `LEASE_SLICE=lease-<id>.slice`, and eve's seam passes it as `--slice` (§9).
6. The user manager has `cpu`, `memory` and `pids` delegated, not `io` (measured), so lease sets no `IOWeight`. `lease.slice` gets `CPUWeight=10`, the same weight as `app-t3code.slice` (measured), so a server moved out of an agent's scope gets the same CPU share it had inside it: behaviour-identical by default.

**Memory, stated exactly (Edo's rule: no cap logic unless proven necessary).** Lease adds no memory-capping logic on either OS.

- *What protection moves.* Today, a server an agent starts inside its scope counts against `app-t3code-agents.slice` (`MemoryHigh` about 25.2 GiB, `MemoryMax` about 27.2 GiB, measured). With lease, long-lived servers and databases run in `lease.slice`, which has no limit. Together the two can reach more than the 31 GB of RAM. What is lost is exactly this: *a leased server's growth is no longer throttled at 25.2 GiB, and is no longer counted against the agents' 27.2 GiB, so the kernel's machine-wide OOM killer, not the slice's, handles it.* Test runs, builds and the `tsgo` and `node` processes that ran away before (A F9m) stay inside the slice, because `lease run` keeps them in the agent's scope.
- *Was it protecting much?* On OVH, 33 of 38 OOM kills between 22 and 25 Nov were machine-wide, not slice-local, and 19 victims were `claude` itself (measured). The council's stacks already ran in their own user units outside the slice then (C, measured). So the slice cap did not stop those OOMs either (inferred).
- *The cheapest proof of need.* Read-only, no new code: the kernel's OOM reports for those 33 machine-wide kills are already in the journal, with a task dump per event. Sum the dumped RSS by process role (stack services such as `postgres`, `bun`, `next-server`, Vite `node`, against agents and their tools). If stack services held more than the 4 GiB the agents slice leaves as headroom in most events, one static line, `MemoryMax=<n>` on `lease.slice`, is justified. That is a unit property, not logic. Until then, `lease ls --all` shows `lease.slice` `memory.current` and its `memory.events` counters, so the next incident is attributable in one call.
- *macOS.* No cgroups and no enforced `RLIMIT` (C, documented). A `MemMax` on a proc is accepted on Linux (one unit property) and printed as `WARN=mem is not enforced on macOS` on the Mac. No poller.

---

## 7. Worked examples

Each recipe is complete as written. Line counts are of the TOML only, comments and blank lines included, counted on the blocks of this file (measured).

### 7.1 eve (`amoreg-eve/lease.toml`)

```toml
lease = 1

# eve's sandbox, unchanged, with its whole state home inside the lease.
[recipe.sandbox]
summary = "eve sandbox: server, web, fakes; pg, api, seed on request"
flags = { pg = ["--pg"], api = ["--api"], seed = ["--seed"], findings-next = ["--findings-next"], state-pg = ["--state-pg"] }
dirs = ["home"]
socket_tail = 67                     # <home>/amoreg-eve-sandbox/<16 hex>/postgres/socket/.s.PGSQL.65535
env = { XDG_STATE_HOME = "${dir.home}" }
export = { WEB = "${out.webUrl}", SERVER = "${out.serverUrl}" }

[[recipe.sandbox.step]]
job = "up"
cwd = "apps/server"
run = ["pnpm", "-s", "sandbox", "up", "${flags}", "--instance", "1", "--json"]
leaves = true
output = "json"
courtesy = { stop = ["pnpm", "-s", "sandbox", "stop", "--instance", "1"], deadline = 60 }

# A private practice host at this commit, with an optional sandbox in the same home
# (a sandbox's API finds the broker in its own home's practice/broker.json).
[recipe.practice]
summary = "eve practice host at this checkout's commit"
dirs = ["home"]
socket_tail = 67
env = { XDG_STATE_HOME = "${dir.home}" }
export = { DOOR = "http://127.0.0.1:${out.ports.door}" }

[[recipe.practice.step]]
job = "host"
cwd = "apps/server"
run = ["pnpm", "-s", "sandbox", "practice", "up", "--max-copies", "4"]
leaves = true
output = { file = "${dir.home}/amoreg-eve-sandbox/practice/host.json" }
courtesy = { stop = ["pnpm", "-s", "sandbox", "practice", "down", "--force"], deadline = 60 }

# The Postgres that CI's server-suite-postgres job uses, migrations included.
[recipe.ci-db]
summary = "CI's PostgreSQL 16 test databases for apps/server"
needs = { pg = { use = "pg", major = "16", user = "postgres", password = "test", databases = ["replica_test", "query_test", "inbox_test"] } }
export = { AMOREG_REPLICA_TEST_DATABASE_URL = "${need.pg.url.replica_test}", AMOREG_QUERY_TEST_DATABASE_URL = "${need.pg.url.query_test}", AMOREG_INBOX_TEST_DATABASE_URL = "${need.pg.url.inbox_test}" }

[[recipe.ci-db.step]]
job = "v2-baseline"
cwd = "apps/server"
run = ["sh", "-c", "node src/amoreg/v2/sql/baseline.ts \"$AMOREG_REPLICA_TEST_DATABASE_URL\" && node src/amoreg/v2/sql/baseline.ts \"$AMOREG_QUERY_TEST_DATABASE_URL\""]
inputs = ["apps/server/src/amoreg/v2/sql/**"]
```

**Lines: 47.** Use: `lease get sandbox pg api seed`, then `lease run sandbox -- pnpm playwright test e2e/findings`, and `lease exec sandbox -- pnpm -s sandbox restart api`. `lease run ci-db -- pnpm --filter server test .postgres.test.ts`. The `ci-db` steps mirror `ci.yml`'s `server-suite-postgres` job (read at `origin/dev` `60bf1df0d`). The full variable list must be checked against `ci.yml` by a CI step in eve, as v1 proposed.

What this needs from eve: nothing to run on Linux, where the cgroup holds every process eve starts. On the Mac, two inert lines (the seam, §9) so the mark survives eve's env allowlist. Zero core changes.

### 7.2 gtm (`amoreg-gtm/lease.toml`)

```toml
lease = 1

# gtm's sandbox, one per lease: its root is <state home>/iris-sandbox/<checkout hash>,
# so a private state home gives every lease its own sandbox in the same checkout.
[recipe.sandbox]
summary = "gtm sandbox: server and API; web, dev or WorkOS sign-in on request"
flags = { api = ["--api"], web = ["--web"], dev = ["--dev", "--no-open"] }
dirs = ["home"]
socket_tail = 40
env = { XDG_STATE_HOME = "${dir.home}", IRIS_SEED_CACHE = "${home}/.local/state/iris-sandbox/seed-cache" }
export = { API = "${out.api_url}", WEB = "${out.web_url}" }

[[recipe.sandbox.step]]
job = "up"
run = ["pnpm", "-s", "sandbox", "up", "${flags}", "--json"]
leaves = true
output = "json"
courtesy = { stop = ["pnpm", "-s", "sandbox", "stop"], deadline = 60 }

# The release gate's throwaway cluster.
[recipe.gate-db]
summary = "gtm release-gate database"
dirs = ["home"]
socket_tail = 40
env = { XDG_STATE_HOME = "${dir.home}" }
export = { LINKEDIN_DATABASE_URL = "${out.database_url}" }

[[recipe.gate-db.step]]
job = "db"
run = ["pnpm", "-s", "sandbox", "db", "--json"]
leaves = true
output = "json"

# Vite on WorkOS's one registered redirect port.
[recipe.workos]
summary = "gtm sandbox signed in through WorkOS on port 5173"
ports = { web = { fixed = 5173 } }
needs = { sandbox = { recipe = "sandbox", flags = ["api"] } }
export = { WEB = "http://localhost:${port.web}" }

[[recipe.workos.step]]
proc = "vite"
cwd = "apps/web"
run = ["pnpm", "vite", "--port", "${port.web}", "--strictPort"]
env = { PORT = "${port.web}" }
ready = "http:web/"
```

**Lines: 46.** `socket_tail = 40` is a guess until gtm's cluster layout is read. The `database_url` output field of `db --json` and the Vite proxy wiring of `workos` are inferred, not read, and are checked when the recipe lands. Five verifiers in one checkout each get their own sandbox root, ending gtm's one-sandbox-per-checkout serialisation (A F8), with no gtm flag added. gtm's seed cache lives beside its root (`dirname(root)/seed-cache`, measured), so a private home would cold-seed for 357 s (A F11). One gtm line, `IRIS_SEED_CACHE`, points every lease at the machine's shared cache (§9). Zero core changes.

### 7.3 pronta (`~/dev/pronta/lease.toml`), Edo's non-Amoreg project

pronta is a Next.js 16 app on PostgreSQL 16 with Drizzle and Playwright (read: `README.md`, `scripts/db.sh`, `e2e/support/env.ts`). Today it hardcodes port 54329 for Postgres, puts the socket in `/tmp`, hardcodes the e2e port 3140, and puts e2e storage in `os.tmpdir()/pronta-e2e-storage`, so two worktrees collide on all four (inferred from the code).

```toml
lease = 1

[recipe.db]
summary = "pronta's PostgreSQL 16, migrated"
needs = { pg = { use = "pg", major = "16", user = "pronta", databases = ["pronta", "pronta_test", "pronta_e2e"], template = "pronta" } }
export = { DATABASE_URL = "${need.pg.url.pronta}", TEST_DATABASE_URL = "${need.pg.url.pronta_test}", E2E_DATABASE_URL = "${need.pg.url.pronta_e2e}" }

[[recipe.db.step]]
job = "migrate"
run = ["sh", "-c", "pnpm db:migrate && DATABASE_URL=$TEST_DATABASE_URL pnpm db:migrate"]
inputs = ["drizzle/**"]

[recipe.app]
summary = "pronta dev server"
needs = { db = { recipe = "db" } }
ports = ["web"]
dirs = ["data"]
env = { APP_URL = "http://localhost:${port.web}", STORAGE_DIR = "${dir.data}/storage", BETTER_AUTH_SECRET = "local-only-better-auth-secret-0123456789abcdef", SECRETS_KEY = "bG9jYWwtb25seS1zZWNyZXRzLWtleS0zMi1ieXRlcyE=", MESSAGING_PROVIDER = "log" }
export = { WEB = "http://localhost:${port.web}" }

[[recipe.app.step]]
proc = "next"
run = ["pnpm", "dev", "-p", "${port.web}"]
ready = "http:web/api/health"

[recipe.e2e]
summary = "ports for one Playwright run"
needs = { db = { recipe = "db" } }
ports = ["e2e"]
env = { E2E_PORT = "${port.e2e}" }
```

**Lines: 30.** Use: `lease get app`; `lease run db -- pnpm test`; `lease run e2e -- pnpm e2e`. The e2e call gets its own port, and its own `TMPDIR`, which isolates `pronta-e2e-storage` with no pronta change (`os.tmpdir()` reads `TMPDIR`). The secrets are the local-only values pronta's own `docker-compose.yml` already ships. Zero core changes and zero pronta changes.

### 7.4 A public stack I did not design for: Rails with PostgreSQL, Redis and Sidekiq

```toml
lease = 1

[recipe.services]
summary = "PostgreSQL 16 and Redis 7.4 for this app"
needs = { pg = { use = "pg", major = "16", databases = ["app_development", "app_test"] },
          redis = { use = "docker", image = "redis:7.4", ports = ["6379"] } }
export = { DATABASE_URL = "${need.pg.url.app_development}", REDIS_URL = "redis://127.0.0.1:${need.redis.port.6379}/0" }

[[recipe.services.step]]
job = "db-prepare"
run = ["bin/rails", "db:prepare"]
env = { RAILS_ENV = "development" }
inputs = ["db/migrate/**", "db/schema.rb", "db/seeds.rb"]

[recipe.web]
summary = "puma and sidekiq"
needs = { s = { recipe = "services" } }
ports = ["web"]
dirs = ["data"]
env = { PORT = "${port.web}", RAILS_ENV = "development", RAILS_STORAGE_ROOT = "${dir.data}" }
export = { WEB = "http://127.0.0.1:${port.web}" }

[[recipe.web.step]]
proc = "puma"
run = ["bin/rails", "server", "-b", "127.0.0.1", "-p", "${port.web}"]
ready = "http:web/up"

[[recipe.web.step]]
proc = "sidekiq"
run = ["bundle", "exec", "sidekiq"]
```

**Lines: 30.** Use: `lease get web`; `lease run services -- bin/rails test`. Rails 7.1+ serves `/up` as its health check (inferred from Rails defaults). `RAILS_STORAGE_ROOT` stands for whatever Active Storage path the app reads; an app that hardcodes `storage/` needs one line of its own config. Redis runs from an exact image through `lease-docker`, so its version is exact on both machines. Zero core changes.

### 7.5 What the four examples prove

| Recipe | Lines | Core changes | Project changes |
|---|---|---|---|
| eve | 47 | 0 | 2 inert lines for macOS, 2 for the practice host on Linux (§9) |
| gtm | 46 | 0 | 1 line (`IRIS_SEED_CACHE`) |
| pronta | 30 | 0 | 0 |
| Rails | 30 | 0 | 0 |

---

## 8. Mapping to evidence

Every in-scope failure class from lane A, and what prevents it.

| Class | Mechanism | Left unprevented |
|---|---|---|
| F1 kills of another's processes | Nothing in lease takes a name or port as a kill target (I3). `lease why <pid\|port>` answers "whose is it" in one call. The `lease-t3` kill guard refuses raw kills that hit another owner's leased process | Raw kills of processes no lease owns (an agent's own `nohup` server) stay possible. That is correct: they have no owner record to protect |
| F2 lifetime tied to the shell, harness or T3 | Long-lived processes are spawned by the daemon in its own units (Linux) or sessions (macOS), outside every agent tree. Owner liveness is a durable record, so a usage-limit pause, a provider recycle or a T3 restart is Active, not Ended | A T3 restart on the Mac is believed not to reach a LaunchAgent's children (inferred); U2 proves it with one real restart |
| F3 orphans and leaks | Every leased thing has an owner whose end sheds or deletes it (L1). `lease run` kills its call's leftovers, so a timed-out test's Chrome goes with it | Processes agents start by hand, outside lease |
| F4 port collisions, wrong server | Ports from a band no ephemeral allocation reaches, held until bind, unique (I6); ready only if the listener is the lease's (I7); `foreign` names the intruder | A recipe that hardcodes a port instead of using `${port.…}`: the mine check catches it as `foreign` rather than preventing it |
| F5 shared Docker VM stop, context switch, resize | One machine lease for the VM, fixed size from config, stopped only when no lease needs it; `DOCKER_HOST` on every argv, never a context switch; larger requests get a private VM | Raw `colima stop` by an agent. Lane A forbids refusing an agent's own raw commands, so the skill names the lease way instead |
| F6 VM and container leaks | Objects carry the mark; teardown uses the provider's frozen `rm -fv`, `compose down -v`, `colima delete --data`; L1 | Containers and VMs made by hand |
| F7 wrong Postgres version or setup | `major` required, never defaulted; binaries by absolute path; extensions checked; I8 refuses a substitute; socket dir constructed short (I9); `max_connections` a param; migrations as a job with `inputs`, rerun when they change | None in scope |
| F8 app stack identity and isolation | Each lease is its own state home, so no instance numbers and no hand-made homes; holds let another owner use a stack without owning it; `--for root` keeps a stack past its creator | A `--for root` lease cannot resume after its creator's worktree is removed (no checkout clone, §12) |
| F9 overload | One opt-in quiet grant, FIFO, that blocks new lease starts and `lease run` calls while held; `LOAD=` stamped on every result | Load from outside lease. Lane A rules out gating on it |
| F10 disk leaks | Per-call and per-lease `TMPDIR` under the lease folder, removed at call end or shed; state homes removed at delete | Tool caches, Playwright and `timeline-proof` outputs: out of scope by lane A |
| F11 slow cold starts after cleanup | Dormant owners shed (stop, keep data), so a resume is a restart, not a rebuild; delete only on Ended; eve's courtesy `stop` keeps its resume marker | eve's cold start when a lease is deleted and recreated, by design |
| F12 cleanup of something in use | Holds keep a lease alive for every user (want = max); `rm` refused while held; the template for a database lives inside that database's lease | None in scope |

---

## 9. Migration

### 9.1 From today to the end state

| Today | End state |
|---|---|
| eve: `--instance auto`, hand-picked instances, hand-made `XDG_STATE_HOME`s, eve's owner, inventory, start slots and memory guards for agents | `lease get sandbox …`: one state home per lease. eve's agent-only guards (`owner`, `inventory`, `checkoutDrift`, `resume`, `strayInstalls`: 418 lines, measured in D) are deleted once no agent path needs them. `memory` and `startSlots` (219 lines) stay until teammates' lease-less machines are checked (D) |
| gtm: one sandbox per checkout, `sandbox db` replacing the previous cluster | one sandbox per lease, one gate cluster per lease |
| logbook: its own `env up`, `proc start`, release pipeline and kill guard | the logbook asks lease for environments (`lease get <recipe> --for root`) and processes (`lease get` of a one-proc recipe); its release pipeline and guard are deleted |
| Hand-made Postgres clusters, `nohup` servers, Colima profiles, state homes | `lease get pg`, recipes, the machine VM. Existing ones are reported once by `lease doctor --strays` and removed only on Edo's go |

### 9.2 What changes in eve and gtm, and why production and the fixer stay identical

**eve's seam** (one PR, about 10 lines, inert when the variables are unset):

1. `env.ts`: `LEASE_MARK` joins `PARENT_KEYS`, so on macOS every sandbox service carries the mark. A test asserts the key carries no app meaning.
2. `practice/hostMemory.ts`: when `LEASE_SLICE` is set, `systemd-run` gets `--slice=$LEASE_SLICE`, so on Linux the practice host's copies stay inside the lease.
3. Optional, later: `SANDBOX_PORT_RANGE` lets `allocatePorts` pick inside a granted block, so a resumed sandbox keeps its ports (today, a stopped sandbox's recorded ports can be taken by another home's `listen(0)`, v1 §6.6). Not needed for correctness.

eve's state home was already a caller's choice (`XDG_STATE_HOME`, measured in `state.ts`), so the grant needs nothing else. This is lane D's Option 3, reduced to what the evidence needs: ports and state come from the caller, and no memory budget is passed, by Edo's rule.

**gtm's seam** (one line): `seedCacheRootOf` reads `IRIS_SEED_CACHE` first. Unset, it is today's path.

**Production and the fixer.** Railway, the academy-dev droplet and the cloud fixer never set `LEASE_MARK`, `LEASE_SLICE`, `SANDBOX_PORT_RANGE` or `IRIS_SEED_CACHE`, so they execute exactly today's code path. The Academy reaches eve only through its pinned `EVE_SHA` (measured, D), so nothing reaches it until a separate pin bump. The fixer runs dev's head unpinned (D), so the eve seam PR must pass the fixer's `bench.sh` on a locally built fixer box at base and at candidate before merge (D §4). eve's sandbox keeps working with no `lease` anywhere: the seam only reads variables. The Academy split is not part of this plan, and D's production wins (no instance 0, fixed container ports) stay separate from `lease`.

### 9.3 Units, in order, each with its check

| Unit | What lands | Check |
|---|---|---|
| U0 | Prototypes on each OS, no product code: (a) Linux oneshot `RemainAfterExit=yes` unit keeps a launcher's children in its cgroup after exit; (b) a T3 server restart on each OS leaves a daemon-spawned process alive; (c) `KERN_PROCARGS2` reads `LEASE_MARK` from a `setsid` grandchild | each prototype's script prints pass or fail, run twice |
| U1 | `lease` repo: core reducer, DST, platform fakes, journal, ports, CLI grammar | DST: 10,000 seeds green, every invariant checked per step; each invariant has a seed that fails when its guard is removed |
| U2 | Platform files and installers: LaunchAgent with socket activation; `lease.service`, `lease.socket`, `lease.slice` with `CPUWeight=10` | real-OS suite: SIGKILL the daemon at every fault point; leases survive and are adopted; latency targets of §4.5 measured with `benchmark-checklist` |
| U3 | `lease-pg` and `lease-docker`, the machine VM on the Mac | exact versions resolved on both machines; PG16 with vector resolves to docker on both; after `rm`, zero objects carry the mark; the shared VM never resized |
| U4 | `lease-t3` owner source, shadow mode: it answers, the daemon logs the grade it would apply, and nothing acts | replay of the logbook's `release.log` decisions (1,542 lines, v1) against the source's answers; every disagreement explained |
| U5 | Grades act; generic one-proc recipes; the kill guard; the skill | a builder's dev server survives a T3 restart and sheds at settle; a kill of another thread's leased server is refused |
| U6 | eve seam PR; eve's `lease.toml` | fixer `bench.sh` base vs candidate before merge; with the variables unset, eve's sandbox test suite unchanged; on each OS, after `rm`, no eve process and no home left |
| U7 | gtm seam and `lease.toml` | five gtm leases in one checkout, each its own root; second `up --dev` hits the shared seed cache |
| U8 | Logbook on lease; its release pipeline and guard deleted | the logbook's environment tests pass against lease; `release.log` replay shows the same or safer grades |
| U9 | eve's agent-only guards deleted (after the teammates check for `memory` and `startSlots`) | eve's suite green; fixer bench unchanged |
| U10 | `lease doctor --strays` report of hand-made resources on both machines | the report lists them; removal waits for Edo |

---

## 10. Size

Estimates (guess), Go, excluding tests:

| Part | Lines |
|---|---|
| Core reducer: state, `want`, transitions, rights, quiet | 1,000 |
| Recipe and plan: TOML contract 1, templating, validation | 600 |
| World: executor, journal and snapshot, ports, plug-in RPC | 1,000 |
| Platform: macOS | 550 |
| Platform: Linux | 450 |
| CLI and daemon server, output grammar | 800 |
| **Core total** | **≈ 4,400** |
| DST harness and fake platform (tests) | 1,800 |
| `lease-pg`, `lease-docker`, `lease-t3` (plug-ins, outside the core) | 600 + 700 + 900 |

Concepts an implementer must hold: **lease, owner, hold, phase, grade, step (five kinds plus need), mark, plan, quiet**: nine. An agent holds fewer: a lease, its name, eight verbs.

Against v1 (read from its §2 and §1.3): v1 has 4 owner kinds, 3 holder kinds, 4 grades, 10 lease states, 13 resource kinds, 3 storage classes and 3 store classes, 3 admission slots, 13 event kinds, 15 invariants and 9 agent verbs, plus a router, a Docker socket proxy, pins, a disk floor and reclaim, a cache API and a Swift helper. This design has opaque owners with 4 built-in schemes, 3 holder kinds, 3 grades, 7 lease states, 6 step kinds, 2 dir classes, 1 slot, 12 invariants and 8 verbs, and none of the extras. v1 states no total line count; on its feature list it would be roughly 2 to 3 times this core (guess).

---

## 11. Risks and open questions

**Risks** (each with the unit that retires it):

1. *Linux launcher jobs.* That a `Type=oneshot`, `RemainAfterExit=yes` unit keeps a launcher's daemonised children in its cgroup is inferred from systemd's documentation, not run. If false, jobs with `leaves = true` run under a per-lease scope created by the daemon instead. U0(a).
2. *macOS membership depends on env inheritance.* A runtime that scrubs env (eve's allowlist) hides its children until its seam lands. Until then the courtesy `stop` and `down` plus kill of the process group do the work, and `lease doctor` reports any marked-less survivors under the lease folder's paths. U6.
3. *T3's state database is private.* `lease-t3` pins a schema version and answers Unknown on a mismatch, which keeps everything and leaks nothing, but stops shedding until the plug-in is updated. A T3 feature request for a stable thread-phase API would remove this risk.
4. *Unbounded `lease.slice` memory on OVH* (§6). The read-only OOM-report analysis decides it.
5. *Shared VM overcommit on the Mac.* Containers placed on the 6/16 VM can together exceed 16 GiB. Placement checks one request against the VM's size, not the sum. No measured failure needs more yet.
6. *Courtesy commands run repo code.* They are bounded by a deadline and never required. A broken courtesy `stop` costs only F11's slower resume.

**Questions only Edo can answer:**

1. On OVH, should `lease.slice` get a static `MemoryMax` once the OOM-report analysis is done? My default: no line until the analysis shows stack services above 4 GiB in most machine-wide OOMs.
2. Is the Mac's shared Docker VM still 6 CPUs, 16 GiB, 100 GiB? My default: yes, as the config entry.
3. Should a settled thread's leases be deleted when its worktree is removed (my default, in `lease-t3`), or only when the thread is archived?
4. Teammates' machines have no lease. May eve's `memory` and `startSlots` guards stay for them while the other agent-only guards go? My default: yes.
5. The Mac's existing launchd review stack (`com.amoreg.academy-stack.0.heal`) stays outside lease. Should it move to a `--for root` lease of Edo's own thread? My default: leave it until Edo asks.

---

## 12. Rationale: alternatives considered and rejected

| Alternative | Why rejected |
|---|---|
| **Wrap each runtime through a versioned machine interface (v1, D73)** | It needs `machine: 1` JSON, two nonces, pass-through verbs, an any-checkout teardown order and a legacy mode, because v1 did not own the runtime's state home. Granting the state home makes delete a folder removal plus a unit kill, so eve needs two inert lines instead of an interface |
| **Recipes as code, or providers that destroy (Terraform)** | A plug-in that destroys can destroy someone else's thing, and teardown would need the plug-in that made it. Plans are data and only the core destroys |
| **Providers compiled into the core** | The core would carry Postgres and Docker knowledge and release with them. A one-shot planner costs about 4 ms per new lease and keeps the core kind-free |
| **`lease run` commands inside lease's units** | They would leave T3's capped slice on Linux, so the class that actually ran away (test runs, `tsgo`) would lose its cap. In the caller's tree they keep today's protection and die with their agent, which is right for a command |
| **A per-call hook as the only identity** | Commands the hook misses (Monitor, scripts) would be unattributed. Config-declared env templates give thread identity with no hook; the stamper only adds helper precision |
| **Heartbeat or TTL liveness (etcd)** | Reaps paused agents (usage limits). Owner liveness is a durable record (B) |
| **Memory caps or memory-demand stops** | Edo's rule, and lane A's evidence is below the bar (two days of runaway memory) |
| **Start and heavy queues, load gating** | No measured benefit; a text cap once cost a 46-minute wait (A) |
| **A `*.localhost` router (v1)** | Its jobs were stable URLs across port moves and wake on visit. Ports are kept through shed, so URLs are stable; resume is one `get`. No failure class needs it |
| **Copy-on-write checkout clones for `--for root` (v1)** | OVH has no reflink (measured), so a clone is a multi-GB copy there; a cloned worktree's `.git` pointer breaks when T3 removes the original (v1 P4). The cost is named in §8 F8 instead |
| **Machine-wide template and cache stores, disk reclaim** | Zero host `ENOSPC` (A). A database template lives inside its lease, so it never needs eviction |
| **A Docker socket proxy (v1 U13)** | The leaks are of containers lease creates and labels itself (A) |
| **SQLite registry** | A few hundred leases fit an append-only journal plus a snapshot, which the CLI reads with no client and which replays through the reducer for free (B) |
| **A per-step restart policy** | No in-scope failure needs it, and it hides crashes. `get` converges a degraded lease back to ready |
| **The Academy split** | Not part of the plan (Edo). D found it not required: production keeps its own copy of the mechanism under every option |

Principles that shaped the choices: the release rule and the grade are one structure (`want`), not scattered conditionals; destruction lives behind one boundary in the core; the grant removes a whole interface (eve's machine protocol) instead of adding one; and everything lane A ruled out stays out.
