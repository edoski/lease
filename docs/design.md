# `lease`, the ideal design

Goal: the long-term ideal architecture for `lease`, a machine-level, project-agnostic tool through which agents, and the sandboxes they drive, request, use and release reserved computation on Edo's MacBook and his Linux OVH box. Production and the cloud fixer never run it (§9.3).

Labels: **measured** means run, read in code or in a report in this folder (`experiments/E1` to `E6`, `runtime-measurements.md`, `ovh-facts.md`, lanes A to D, `review-1.md`), or counted. **documented** means a primary source says so. **inferred** means reasoned from measured facts. **guess** means nobody has measured it. The 29 Nov design is v1. This revision fixes every finding of review 1; §13 maps each to its fix.

The one idea: **`lease` grants, it does not wrap.** A lease is a folder, some ports, a mark and a containment unit, owned by one opaque owner. A project's runtime runs inside that grant and keeps all its state in the lease's folder. So deleting a lease never needs the project's code: the core stops its unit and removes its own folder.

**On agent machines, all resource management lives in `lease`; none of a project's code decides anything there.** eve's and gtm's dev sandboxes pick no ports, take no locks, keep no registry, spawn nothing themselves, gate on no slots or memory, tag no owners, sweep no strays and run no Postgres lifecycle. They are thin clients: a recipe that launches them inside a grant, and a five-method runtime API through which they take every port, process and cluster (§5.4). Coupling runs one way. The core holds no eve, gtm or Amoreg name.

**Production and the fixer are unchanged.** The Academy and the cloud fixer keep the mechanism they run today. Stage 1 moves it, as is, behind one seam in eve, so that on agent machines eve's dev sandbox takes its resources from `lease` through the same seam (§5.4, §9). Agents use eight verbs (§4); the sandboxes use the client API (§5.4).

The lifecycle is on demand, with no lifecycle timer. Nothing runs before something asks. Everything stops when no owner or holder needs it: leased processes, containers, the Mac's container services and builder, Postgres clusters, and the daemon itself. Every stop is triggered by an event. The only clocks bound one operation: a step's `ready_within`, a hook's `stop_within`, a command's `--max`.

The example recipes are real files in `recipes/`. Each parses with Python's `tomllib` (measured).

---

## 0. What changed from v1, and why

| v1 (29 Nov) | This design | Why |
|---|---|---|
| Wraps eve and gtm through a machine interface, nonces and a legacy mode; their own arbitration stays | On agent machines the dev sandboxes take every resource from `lease` through one seam; production, the fixer and lease-less laptops run eve's own mechanism, moved as is behind the same seam | One arbiter on agent machines (lane D); production and the fixer unchanged; the fixer cannot run `lease` cleanly (§9.3) |
| 13 resource kinds, a router, a Docker socket proxy, cache stores, disk reclaim, pins | Three primitives (process tree, port, folder), two kinds (`pg`, `container`), recipes and a 5-method client API | Lane A's bar: nothing else has a recurring, harmful failure behind it |
| One shared Docker VM on the Mac (Colima), stopped after a grace | Apple `container` on the Mac, one small VM per container; native Docker on Linux | 18 MiB idle against 1,145 MiB, memory and disk back at removal, 0.28 s start (measured) |
| Postgres from Docker images where no native toolchain fits | Packaged Postgres with pgvector only; one cluster per lease from a content-keyed template cluster | Edo's ruling; eve's tests drop and create fixed-name databases and roles |
| An inherited `LEASE_MARK` variable | A `TMPDIR` path under the lease's folder, plus a closure over parents and process groups | `LEASE_MARK` reached 0 of 35 eve processes; `TMPDIR` plus closure 46 of 46 (E1) |
| Start, heavy and quiet slots, memory-demand stops, default caps | One opt-in quiet grant and a load stamp; no memory logic | No measured benefit from queues; Edo's rule on memory |
| A Node daemon, a Swift helper, always running | One static Go binary, socket-activated, exiting when it supervises nothing | Edo's decision (Go); zero processes when nothing is leased |
| Delete runs the repo's teardown | Delete never runs repo code; a recipe's bounded graceful stop runs before every shed and restart | eve's resume marker needs its own `stop` (E5) |
| An owner's `ended` deletes at once | Shed first; delete only on a second fresh `ended` in a later batch; `ended` only for archived or deleted threads | One wrong answer from a plug-in must not wipe data |
| `--recipe <ref>` for old commits, a parser per major | `lease.toml` from the working tree only, one contract major | Clean break: Edo's ruling |

## Measured basis

| Decision | Basis | The number |
|---|---|---|
| The mark is `TMPDIR` plus a parent and group closure | E1 (Mac) | 46/46 members, 0 false; `LEASE_MARK` 0/35 eve and practice processes; group or session alone 0/35; macOS 27 hides env from a non-root reader for 1,029 of 1,325 processes, every Postgres backend among them |
| `lease run` gets its own `TMPDIR`, outside every lease folder | E1 | A mark matching any lease path caught a `lease run`-shaped command through `PWD` and `XDG_STATE_HOME` |
| Linux with systemd: one scope per step in a slice per lease | E2 (systemd 259.5) | Scope kept a launcher's daemons 2/2; slice `cgroup.kill` left 0/2; a oneshot service killed them; scope start p50 3.6 ms, pipe handshake 2.6 ms, max 23.4 ms in 1,800 starts |
| Every exported URL's listener is checked; ports never move on resume | E3 (Mac) | eve's own ports held 30/30 resumes, 0/300 foreign URLs; a port moved only when a foreign process took it while stopped |
| No port holds; a shed lease's ports are simply unbound | review 1 (Mac) | A bound, non-listening socket made `connect` time out after 2 s; with nothing bound, refused in 0.00 s. Node's `listen` succeeded on `127.0.0.1`, `::` and `::1` beside a hold; the three-way hold itself fails with `EADDRINUSE` |
| A journal that fsyncs only before destructive effects | E4-mac | One `F_FULLFSYNC` 5 ms p50, 12 ms p99; two per `get` reach 16.5 to 17.6 ms p99 of a 20 ms budget |
| A bounded graceful stop before every shed and restart | E5 (Mac) | After a kill eve restarts in 9.3 s against 11.9 s, but clean: threads, sign-ins and blobs gone |
| Postgres stops by `INT` before any kill; recorded IPC ids reclaimed | review 1 (Mac) | `kern.sysv.shmmni` 32; 13 segments, 8 with `NATTCH 0`, against 5 live postmasters: leaks of killed clusters |
| The listener check reads the members' own sockets | review 1 (Mac) | A libproc scan of every socket (1,526 pids, 1,325 sockets) took 7.6 to 9.0 ms in Python at load 3.6 |
| Databases inside a cluster come from `CREATE DATABASE … TEMPLATE` | E6 | 0.151 s on APFS, 38.5 ms on ext4, against 1.90 s and 0.74 s for CI's fresh build |
| One cluster per lease, cloned from a template cluster | E6-mac, eve's tests | `cp -c` of a 321 MB cluster 2.20 s (2.36 s to ready); eve's `*.postgres.test.ts` run `DROP DATABASE IF EXISTS <fixed> WITH (FORCE)` and `CREATE ROLE <fixed>` (`origin/dev`) |
| Postgres from packages | E6, `ovh-facts.md` | Mac Homebrew 17.11 + pgvector 0.8.7; OVH apt 17.12 + 0.8.7; Homebrew's pgvector exists for 17 and 18 only |
| Apple `container` on the Mac | `runtime-measurements.md` | Idle 18 MiB (OrbStack 645, Colima 1,145); after a 4 GiB job 20 MiB at +0 s (Colima 5.2 GiB at +180 s); start 0.28 s; disk back at +0 s |
| Always pass `--platform` | same | 33.8 GiB for three images with every platform unpacked, 5.3 GiB with `linux/arm64` |
| Stop the builder when the last build ends | same | 671 MiB held after a build, 38 MiB after `builder stop` |
| Probe the published port once, fall back to the container IP | same | Localhost publishing failed with `No route to host`, then worked 7/7; the container IP always worked |
| Separate eve's mechanism behind one seam before anything is deleted | lane D, review 1 | The practice host calls `allocatePorts`, `spawnService`, `startPostgres` and `seedStoreFor` (≈1.8k lines); `academy up` also runs dev `up` on instances 0 and 98 (≈3.9k lines) and executes `owner`, `inventory`, `resume`, `startSlots`, `memory`, `strayInstalls`, `checkoutDrift`; the fixer runs dev's head unpinned, two sandboxes as two users |
| No memory-cap logic | Edo's ruling, `ovh-facts.md` | 33 of 38 OOM kills on OVH were machine-wide; 19 victims were `claude` |

---

## 1. The shape on one page

```
  agent's Bash call             dev sandbox CLI (a member of its lease)
 ┌──────────────────────┐       ┌───────────────────────────────────────┐
 │ lease get/run/exec/… │       │ lease-client/1: hello, port, spawn,   │
 └──────────┬───────────┘       │ need, release                         │
            │                   └──────────────────┬────────────────────┘
            └──────── unix socket, peer credentials ┘
                               ▼
        ┌──────────────────────────────────────────────────────────┐
        │ lease daemon (one Go binary, socket-activated)           │
        │  core: pure reducer step(S,in) -> (S,eff)                │
        │  kinds: pg, container                                    │
        │  drivers: apple (Mac) | docker (Linux)                   │
        │  world: journal, ports, template store                   │
        │  platform: darwin | linux                                │
        └──────┬──────────────────────────────┬────────────────────┘
               │ asks owner phases            │ spawns, marks, stops
  ┌────────────▼──────────────┐   ┌───────────▼────────────────────────────┐
  │ owner sources: lease-t3   │   │ one lease = folder + ports + mark + unit│
  └───────────────────────────┘   │  ~/.lease/<key>/, TMPDIR=…/tmp/<step>/  │
  recipes: lease.toml per repo    │  Linux: lease-<key>.slice, scopes       │
                                  │  macOS: setsid sessions + closure       │
                                  └────────────────────────────────────────┘
```

| Component | What it is | Runs where |
|---|---|---|
| `lease` | One static Go binary: CLI, daemon, installer (`lease setup`), spawn shim | Socket-activated: launchd `Sockets` on the Mac, `lease.socket` with linger on Linux |
| Core | A pure reducer over leases, owners, holds, calls and steps, with no I/O | Inside the daemon |
| Kinds and drivers | `pg`, `container`; the container driver is chosen by platform | Compiled in. The `core` package imports none |
| Platform | Ten OS operations, one backend per platform, plus a fake | Inside the daemon |
| Owner sources | "What phase is this owner in?" `lease-t3` for T3 | Children of the daemon, stdio JSON-RPC |
| Recipes and clients | `lease.toml` for a repo's static stack; `lease-client/1` for its dynamic needs | Read at `get`, frozen; called by members of a lease |

Six rules carry the design:

1. **A lease owns a folder, ports, a mark and a unit.** Everything it starts lives in its unit and carries its mark. Everything it writes lives in `~/.lease/<key>/`.
2. **The owner's phase decides the grade.** Active runs, dormant sheds (processes stopped, data kept), ended deletes, but only after a shed and a second, fresh `ended` read in a later batch. Unknown counts as active. No timers, no heartbeats.
3. **Only the core destroys, and gently first.** Recipes and clients describe. Drivers destroy only inside the core, through a function that rereads the mark first. Every stop runs the step's `stop` hook (never at delete), then its stop signal with a grace, then `KILL`.
4. **Long-lived processes leave the agent's tree, commands do not.** `lease get` starts servers in lease's units. `lease run -- cmd` runs `cmd` in the caller's tree, under T3's memory cap on Linux. `lease exec`'s command lives exactly as long as its CLI.
5. **Exact or refused.** A lease records the kind, version, size, image digest and tool paths it resolved. A mismatch is a refusal, never a substitution.
6. **Teardown and restarts yield to use.** A `get` during any teardown stage resumes the lease or gets a clear `gone`. Nothing restarts a step that another live call or holder is using.

---

## 2. Core data model (Go)

Go has no sum types, so each variant set is a sealed interface: an unexported marker method means only this package adds variants, and the `go-sumtype` linter makes every `switch` exhaustive. Constructors parse at the boundary.

```go
package core

// ---------- identities ----------

type Key     string // 5 base32 chars, unique on the machine; names the folder and the Linux slice
type LeaseID string // "<name>-<key>", e.g. "db-7m2qa"; only newLeaseID makes one
type CallID  string // "<pid>@<startUs>" of the `lease run` or `lease exec` CLI, from the peer's credentials

// A mark is a path for processes and a label for objects, written at birth.
type Mark interface{ mark() }
type LeaseMark struct{ ID LeaseID; Step string } // TMPDIR=~/.lease/<key>/tmp/<step>/; label lease.mark=<id>/<step>
type CallMark  struct{ ID CallID }               // TMPDIR=~/.lease/c/<call>/

type OwnerURI struct{ scheme, opaque string } // opaque "<scheme>:<opaque>"; the core parses only the scheme
func ParseOwner(s string) (OwnerURI, error)  // rejects empty parts, whitespace, > 512 bytes

// ---------- phases and grades ----------

type Phase uint8
const ( Ended Phase = iota; Dormant; Active )

type Answer struct {
	Phase Phase
	Known bool   // false: unknown, which never becomes Ended
	Fresh bool   // read from the platform's durable record for this request, not from a cache
	Batch uint64 // the owner batch that carried it (§5.3)
	Why   string // one line, shown by `lease why`
}
func (a Answer) Effective() Phase { if !a.Known { return Active }; return a.Phase }

type Grade uint8 // ordered so that want = max
const ( GradeDelete Grade = iota; GradeShed; GradeRun )

// ---------- references ----------

type Holder interface{ holder() }
type HeldByOwner struct{ URI OwnerURI } // another owner ran `lease get <id>`
type HeldByLease struct{ ID LeaseID }   // a lease that needs this one
type HeldByCall  struct{ ID CallID }    // a `lease run` or `lease exec` whose CLI is alive

// ---------- the lease ----------

type Lease struct {
	ID      LeaseID
	Name    string           // unique per owner among live leases (I7)
	Owner   OwnerURI         // exactly one
	Holds   map[Holder]struct{}
	Plan    FrozenPlan       // immutable after creation
	Runs    []StepRun        // Runs[i] is the live state of Plan.Steps[i]
	Added   map[string]Added // what a sandbox added through lease-client/1, by name (§5.4); never part of the plan
	State   LeaseState
	Epoch   uint64           // bumped on any change to Owner or Holds and on every use (I4)
	LastUse Instant          // `lease ls` prints idle = now - LastUse
}
type Added struct{ Step Step; Run StepRun } // a Proc, Port or Need, journaled like a step

type LeaseState interface{ leaseState() }
type Starting struct{ Next int }                 // Runs[:Next] are up
type Ready    struct{ At Instant; Load LoadStamp }
type Degraded struct{ Step string; Cause Cause } // a step or added proc died, a probe or a URL check failed
type Failed   struct{ Step string; Cause Cause; Tail []string }
type Shedding struct{ Next int; Resume bool }    // Resume: a user arrived; finish step Next, then start
type Shed     struct{ EndedSeen uint64 }         // 0, or the batch whose Ended read was journaled
type Deleting struct{ Next int }                 // committed: no use can stop it now

type Cause struct{ Kind, Line string } // "exit", "probe", "oom", "job", "foreign", "toolchain", "not-ready", "checkout-gone"

// ---------- the frozen plan ----------

type FrozenPlan struct {
	Source    PlanSource        // lease.toml path, blob sha256, checkout, HEAD
	Resolved  map[string]string // "pg"="17.11", "image"="cgr.dev/…@sha256:…", "tool.pnpm"="/Users/edo/Library/pnpm/pnpm"
	PATH      string            // the caller's PATH at `get`, given to every step (I10)
	Steps     []Step            // topologically ordered
	Exports   []Export          // KEY=template; printed by get, merged by run
	SocketMax int               // longest socket tail any step declares (I11)
}

type Step interface{ step(); Name() string }
type Dir  struct{ Name string; Class DirClass }  // Scratch (removed at shed) or Data (removed at delete)
type Port struct{ Name string; Fixed uint16 }    // 0: from the band; else an exclusive claim (gtm's 5173)
type Proc struct {
	Name        string
	Exe         AbsPath  // argv[0], resolved on the caller's PATH at get
	Argv        []Word   // templated; a word that is exactly ${args} expands to zero or more
	Cwd         RelPath
	Env         []EnvVar
	Ready       Probe    // the readiness hook
	ReadyWithin Seconds  // start to ready, else Failed{not-ready}; default 600, at most 3600 (I16)
	Stop        Hook     // the graceful-stop hook; empty: StopSignal, grace, then KILL
	StopSignal  Signal   // TERM by default; INT for Postgres
}
type Job struct {
	Name        string
	Exe         AbsPath
	Argv        []Word
	Cwd         RelPath
	Env         []EnvVar
	Inputs      []Glob     // the job reruns at use when their content hash changed and nobody else uses the lease
	Leaves      bool       // a launcher: what it starts stays in its unit; a rerun must converge (§5.2)
	Output      OutputSpec // none, stdout JSON, or a JSON file; fields feed Exports
	ReadyWithin Seconds    // the job's whole run, plus its probe if any; same default and cap
	Stop        Hook
}
type Hook     struct{ Argv []Word; Within Seconds }      // before shed and restart only, bounded (≤ 60 s); never at delete
type Object   struct{ Name, Driver string; Spec []byte } // made and destroyed only by a compiled-in Driver
type Need     struct{ Name string; Of NeedTarget }       // NeedRecipe{Recipe, Params} | NeedKind{Kind, Params}
type Template struct{ Name string; Key Hash; Family string; Into string; Build []Step } // §5.1

type Probe interface{ probe() } // ProbeNone | ProbeTCP{Port} | ProbeHTTP{Port, Path, Want} | ProbeCmd{Argv}

// ---------- live state of each step ----------

type StepRun interface{ stepRun() }
type NotYet      struct{}
type DirMade     struct{ Path AbsPath; Dev, Ino uint64 }
type PortClaimed struct{ Port uint16 }                    // in the reducer only; nothing is bound while the step is down
type ProcUp      struct{ H ProcHandle; Since Instant; SysV []SysVID } // SysV: IPC ids its kind recorded at ready (§5.1)
type ProcDown    struct{ Last ProcHandle; Exit ExitInfo; SysV []SysVID } // ids still to reclaim after a KILL
type JobDone     struct{ InputsHash Hash; Out map[string]string }
type ObjectUp    struct{ H DriverHandle; Running bool }
type NeedHeld    struct{ ID LeaseID }
type Cloned      struct{ Key Hash; Mode CloneMode }       // "cow" or "copy"

type ProcHandle   struct{ Pid int; StartUs int64; Unit string } // Unit: a scope with systemd, else ""
type DriverHandle struct{ Driver string; Version int; Ref []byte }
type SysVID       struct{ Kind byte; Key int64; ID int64 }       // 'm' segment or 's' semaphore set

// ---------- calls, quiet, the whole state ----------

type Call struct {
	ID       CallID
	CLI      ProcHandle // the call lives exactly as long as this process (I12)
	Owner    OwnerURI
	Admitted CallID     // the call whose TMPDIR the caller carried; "" if none (§4.4)
	Exec     LeaseID    // exec only: the lease whose unit runs the command, as step "exec-<call>"
	Uses     []LeaseID  // each held by HeldByCall{ID}
	Ports    []uint16
	Quiet    QuietState // NoQuiet | QuietWaiting{Ticket} | QuietHeld{Since}
}

type State struct {
	Leases    map[LeaseID]*Lease
	Calls     map[CallID]*Call      // journaled at open and at end, like leases
	Answers   map[OwnerURI]Answer
	Ports     map[uint16]Claim      // lease or call
	Templates map[Hash]TplState     // Building{By LeaseID} | Stored{Family; At}
	QuietQ    []CallID              // FIFO; the head holds quiet once admitted
	Batch     uint64                // the last owner batch sent (§5.3)
}
```

What the types rule out:

- A lease with no owner or two owners.
- A plan edited after creation. `get` with other parameters is a `conflict`. A client's runtime additions live in `Added`, by name, apart from the plan, and die with the lease.
- A step whose program is found at run time. `Exe` is an absolute path fixed at `get` or at `spawn`.
- A process identified by pid alone. `ProcHandle` carries the start time; a call's id is its CLI's handle.
- An unknown owner treated as ended. `Effective` maps unknown to `Active`.
- A delete straight from a running lease on an owner's answer. `Deleting` is entered only from `Shed` with `EndedSeen` set, or by an explicit `lease rm`.
- A start with no bound. Every proc and job carries `ReadyWithin`.
- Project logic in the core. A recipe declares `ready` and `stop`; a client calls five methods; the core only runs what they declare, bounded.

### 2.1 The release rule

```go
// want is the only place a grade is decided.
func want(s *State, l *Lease) Grade {
	g := gradeOf(s.Answers[l.Owner].Effective())
	for h := range l.Holds {
		g = max(g, gradeOfHolder(s, h)) // owner: its phase; lease: Run unless Shed; call: Run while its CLI lives
	}
	return g
}
```

`GradeRun` keeps what exists. It never starts a shed lease by itself. A shed lease starts again only when something uses it: `get`, `run`, `exec`, or a dependent lease starting. A dormant owner whose lease an active owner holds keeps it running. An ended owner's lease stays while any holder lives.

### 2.2 The lease state machine

| From | Input | To | Effects |
|---|---|---|---|
| (none) | `get` with a new (owner, name) | `Starting{0}` | journal the lease, write `plan.json`, make step 0 |
| `Starting{i}` | step i up | `Starting{i+1}` or `Ready` | at the end: URL check (I8), print exports |
| `Starting{i}` | step i failed, or not ready within its `ReadyWithin` | `Failed` | stop started steps in reverse (hooks first), keep logs |
| `Ready` | a step's or added proc's exit, a failed re-probe or URL check | `Degraded` | none; the next use converges |
| `Degraded`, `Failed`, `Shed` | use by owner or holder | `Starting{first not up}` | resume, same folder and claims. A launcher (`Leaves`) reruns over what it left running; only if the rerun fails are its leftovers stopped, hook first, and it runs once more. A proc step's leftovers are stopped, hook first, before it restarts |
| `Starting`, `Ready`, `Degraded`, `Failed` | want ≤ Shed, or `lease stop` | `Shedding{n-1}` | stop added procs; per step in reverse its `stop` hook (the step is journaled down the moment the hook returns), then its procs and objects; remove scratch; release needs |
| `Shedding{i}` | use by owner or holder | `Shedding{i, Resume}` | none: step i's effect is in flight |
| `Shedding{i, Resume}` | step i's effect returns | `Starting{first not up}` | remaining shed steps dropped |
| `Shedding{0}` | done | `Shed{0}`, or `Shed{batch}` if want = Delete | for `Shed{batch}`: journal `ended-seen` |
| `Shed{0}` | an Ended read, want = Delete | `Shed{batch}` | the same |
| `Shed{b}` | a fresh Ended read from a batch after `b` that an outside event triggered (§5.3), `Epoch` unchanged | `Deleting{n-1}` | journal and fsync the commit; the (owner, name) pair is free from here (I7) |
| `Shed{b}` | any other answer, or the epoch moved | `Shed{0}` | none |
| any but `Deleting` | `lease rm` by owner, no other holder | `Deleting{n-1}` | stop every step by its stop signal and grace, then `KILL`; no hooks |
| `Deleting{i}` | use of its id | `Deleting{i}` | refuse: `gone` (exit 2) |
| `Deleting{0}` | done | removed | reclaim recorded SysV ids (§5.1), free ports and fixed claims, tombstone |
| `Starting`, `Ready` | a job's `Inputs` hash changed, seen at use, no other call or holder live | `Starting{that job}` | rerun it and every later step. With another user live: serve as is, `WARN=<job> inputs changed; rerun when free` |

**Teardown racing a new user.** During `Shedding`, the current step's effect finishes, bounded by its hook's `Within`; the rest is dropped and the lease resumes, inside the caller's `--max`. A graceful stop is never cut short, because a half-run `stop` can leave a runtime's state inconsistent (inferred). During `Shed` with a pending confirm, every use bumps the epoch, so the confirm is dropped. During `Deleting`, the delete is committed and `get <id>` answers `gone`; `get <recipe>` from a live owner makes a new lease with a fresh key under the same name, while the old one finishes deleting.

**Why a graceful stop before every shed and restart.** A shed keeps data, and only a runtime's own stop knows how to leave data it can resume from. After a kill of its whole process set, eve's `up` was faster (9.3 s against 11.9 s) but started clean, deleting threads, sign-ins and blobs, because only its `stop` writes the marker its resume reads (E5). A restart that killed a launcher's processes would wipe the same data, so a launcher reruns over its live processes, and any stop of a step, at shed or at restart, runs its hook first. The hook is generic. Delete never runs it.

**The two-step delete.** An `ended` answer never deletes on its own. It sheds, which is reversible, and journals `ended-seen` with its batch. The delete needs a second, fresh read in a later batch that an outside event triggered (a CLI connection or a `changed` hint), never the batch the shed itself caused, with no epoch change between. So the two reads are separated by real activity on the machine, not by milliseconds, and on a quiet machine the confirm simply waits. The two reads guard against a misread that one read gets wrong. A persistent misread passes both; three things guard against it: `lease-t3` answers `ended` only for archived or deleted threads, it answers `unknown` on a schema it does not pin, and shadow mode must show zero Ended answers for live threads before grades act (§5.3).

There is no restart policy: a dead proc makes the lease `Degraded`, and the next use brings it back. An automatic restart hides crashes from the agent, and no failure class needs one (inferred).

### 2.3 Owners in the core

| Scheme | Phase | Use |
|---|---|---|
| `call:<CallID>` | Active while that CLI process lives, then Ended. A lost connection is no end: the call is journaled and its CLI re-attaches | A lease that lives for one command |
| `pid:<pid>@<startUs>` | Active while that process lives, then Ended | A harness with no owner source |
| any other | Asked of the source registered for the scheme; Unknown if none answers | `t3:` and the rest |

When a call's CLI exits, however it dies, the daemon stops everything that carries the call's mark (its `TMPDIR`, or its `exec-<call>` step), then drops its holds, ports and quiet grant, then its per-call leases follow the release rule.

No resource is owned by the machine. The pieces that serve many leases (the Mac's container services and builder, the template store) belong to the driver or store that uses them and stop when their last user does.

The CLI finds the caller's owner from machine config: `[owner] from = ["$LEASE_OWNER", "t3:thread/$T3CODE_THREAD_ID"]`, first non-empty wins. The `lease-t3` installer adds the second entry. With neither set, `lease get` refuses and names `lease run`.

---

## 3. Invariants

The deterministic simulation (DST) drives the real reducer with a seeded schedule against a fake platform, fake drivers, fake clients and fake owner sources. Its faults: a daemon crash between any two effects, including during a live `lease run` or `exec`; a CLI killed mid-call; an idle exit with leases shed; pid reuse; a process escaping its unit; stale and reordered answers; sources that die or answer Unknown; an Ended misread that corrects itself; foreign listeners on leased ports, URLs and container addresses; half-done effects; look-alike objects without the label; a client acting on another lease; an input change under another holder; a start that never readies; and a `get` at every teardown stage. It checks I1 to I16 after every step, and L1 and L2 once a run goes quiet.

| # | Invariant | How the design holds it |
|---|---|---|
| I1 | **Single writer.** Only the daemon changes lease state; the journal record of an intent precedes its effect. | The executor appends the record, fsyncs it before any destructive effect or new driver object, then acts. |
| I2 | **Mark before effect.** Every process, object and folder the core makes carries its mark from its first instant. | Every spawn sets `TMPDIR` to the step's folder before exec; with systemd the shim is also in its scope before exec. `Driver.Create` takes the mark as a required argument. Folders live under `~/.lease/<key>/`. |
| I3 | **Destroy only by verified identity.** No destructive input is a name, pattern or port. | Each `destroy` rereads identity in the same step: start time and membership for a pid, dev and inode for a folder, the label for an object, key, `NATTCH` 0 and creator for a SysV id, the cluster's own membership for a database. Folder removal refuses any path outside the lease folder after `realpath` and never follows symlinks. |
| I4 | **Nothing is destroyed while wanted, nor restarted under another user.** | Destructive transitions carry the epoch; the executor drops one whose epoch moved. Unknown is Active. An input rerun waits until no other call or holder is live. |
| I5 | **Delete needs two Ended reads in separate batches around a completed shed.** | No other edge into `Deleting`, apart from an explicit `rm` by the owner. |
| I6 | **A delete is final, a read is not.** A deleted lease is never revived; an owner read Ended and later Active makes new leases as usual. | Only the delete commit is journaled as final. |
| I7 | **Unique claims.** A port belongs to at most one live lease or call; an (owner, name) pair to at most one lease not yet committed to delete. | One port map in the reducer. The name frees at the delete commit; ports and the folder stay claimed until the delete ends. |
| I8 | **Ready means mine.** Every probed port, and every exported loopback URL or container address, is served by a member of the lease or a lease it needs, or by an object carrying its mark. | At `Ready` and on every reuse: `ListenerOf` over the members' own sockets, `Driver.Owner` for a published port or container IP. |
| I9 | **Exact or refused.** `major`, `extensions`, `image`, `platform`, `cpus`, `memory`, `max_connections` each equal their `Resolved` value, or `mismatch`. | The kind's `Lower` returns `Resolved`; the core compares before creating anything. |
| I10 | **Frozen plan and toolchain.** Start, resume, shed and delete read only the frozen plan, with the caller's `PATH` and `Exe`s from `get`. | A missing `Exe` at resume fails with `toolchain`. |
| I11 | **Short sockets.** Every socket folder plus `SocketMax` fits 100 bytes. | Lease folders are `~/.lease/<key>`, 23 bytes on the Mac; `newSocketDir` refuses longer at freeze. |
| I12 | **No wait on the dead.** Every CLI call returns within `--max`; a call, its holds, ports and quiet grant live exactly as long as its CLI process. | The daemon watches each call's `CLI` handle. A lost connection ends nothing; the CLI's exit ends the call (§2.3). |
| I13 | **Daemon restarts and exits touch nothing.** | Steps live in units apart from the daemon's own (scopes on Linux, `setsid` sessions on macOS). Leases and calls are journaled. At start the daemon re-adopts both and verifies each handle; a CLI whose socket hit EOF reconnects, through activation, and re-attaches by its `CallID`. |
| I14 | **The core deletes only what it made.** Tool caches, image caches and runtime seed stores are never touched. | No API takes an arbitrary path or id; a recipe cannot name a `Dir` outside its lease folder. |
| I15 | **No self-deadlock on quiet.** Work started inside an admitted call never waits on quiet. | Admission is per call tree (§4.4). |
| I16 | **Bounded starts.** No lease stays `Starting` past the `ReadyWithin` of its current step. | Expiry gives `Failed{not-ready}`, which ends its share of quiet, frees template waiters (the next one builds) and lets the daemon idle. |

Each invariant has a DST seed that fails when its guard is removed. Liveness, checked once a run goes quiet: **L1**, if every reference of a lease is Ended, the lease ends with no marked process, object, port, folder or SysV id; the daemon re-asks owners in batches (§5.3), so this holds while the daemon runs, not only at activation. **L2**, after a crash or idle exit, one reconcile pass at the next start makes journal and world agree: a marked thing of a live lease or call is adopted, one of a deleting lease destroyed, one of a call whose CLI is gone stopped, and one with no record is matched to its folder's `plan.json` and destroyed only after the two-step rule says its owner ended.

**Storage.** An append-only redo log: each record is the whole resulting state of one lease or call after a transition, checksummed, and replay keeps the last valid record per id and stops at the first bad one. A newer release reads an older release's records without running the old reducer; a release that changes a record's shape converts the log once at start and drops the converter in the next release. One `plan.json` per lease folder, written at create and shed. A plain `get` pays zero fsyncs; a destructive effect or a new driver object pays one (5 ms p50, 12 ms p99 on APFS, E4-mac). A call's records pay none: a daemon crash loses nothing in the page cache, and a machine crash takes the call's processes with it. OVH's NVMe flush is unmeasured: E4-linux ran on a VM disk.

**Daemon lifetime.** The daemon is socket-activated and exits when it supervises nothing: no lease has a live process or object, no call is open, and nothing is starting, shedding, deleting or building. Shed leases need no supervisor; their owners are asked at the next activation. So with nothing leased, `lease` runs zero processes. The cost: a shed lease whose owner ended keeps its folder until the next `lease` call, hours on a machine used daily (inferred).

---

## 4. The agent interface

Eight verbs. A skill of at most 40 lines teaches them. Agents never supply ports, paths, instance numbers or their own identity.

**The skill teaches `lease run` first.** Anything needed for one command (test databases, a gate database, a stack for one e2e run) goes through `lease run <recipe> -- <cmd>`: made, used and deleted in one call, like `boat run`. `lease get` is for what must outlive a command.

Output: success prints at most six `KEY=VALUE` lines, first `LEASE=<id>`, last `READY=<how> LOAD=<1-min load>/<cores>`, plus `WARN=<text>` the first time a warning applies. A failure is one stderr line, `lease: <code>: <cause>; next: <command>`, then at most eight log lines prefixed `| `. `--json` prints the same as one object.

### 4.1 Commands

Lease's own flags come before the target. After it, `k=v` words are parameters and words starting with `-` pass through as `${args}`. Both are part of the lease's identity.

| Command | What it does | Blocks |
|---|---|---|
| `lease run [<lease-id\|recipe>,…] [--ports NAME,…] [--quiet] [--max S] -- <cmd…>` | Runs `cmd` as the CLI's child, in the caller's tree, with the leases' exports, its own `TMPDIR` under `~/.lease/c/<call>/` and `NAME=<port>` per requested port. A recipe makes a lease owned by `call:<id>`, so two runs never share one, unless `name=N` names the caller's own lease to use or make. A lease id is held for the call. At exit, stops what still carries the call's mark and removes its folder. Prints `lease: exit=0 48s load=9.8→11.0/12` on stderr | until `cmd` ends |
| `lease get [--for parent\|root] [--max S] <recipe\|kind> [name=N] [k=v…] [--flag…]` | Makes or resumes the caller's lease named N (default: the recipe's name) and waits until ready. Same owner and name returns the same lease; other parameters are a `conflict`. `--for` makes the caller's parent or root owner the owner, the caller a holder | until ready or `--max` (100 s); the start continues, bounded by `ready_within` |
| `lease get <lease-id>` | Holds another owner's lease, resuming it if shed. A holder may `get`, `run` and `exec`, never `stop` or `rm` | the same |
| `lease exec <lease> -- <cmd…>` | Runs `cmd` inside the lease's unit, env and mark, as step `exec-<call>`, with the CLI's stdin, stdout and stderr passed to the daemon by `SCM_RIGHTS`. The command's tree lives as long as the CLI: when the CLI exits or is killed, the daemon stops it. What must outlive the call is started through the client API's `spawn`. For a runtime's own verbs, such as `pnpm -s sandbox scenario …` | until `cmd` ends |
| `lease stop <lease>` | Sheds now; a later use resumes it. Owner or ancestors only; refused while another owner holds it | until done |
| `lease rm <lease>` | Deletes now, on the same terms. Prints `REMOVED=<id> FREED=<bytes>` | until done |
| `lease ls [--all]` | `id name state idle exports-head owner age`; `idle` is the time since last use. `--all` adds every lease, its owner's `why`, holders, quiet, load and folder size | no |
| `lease why <lease\|pid\|port\|path>` | Owner, holders, state, resolved versions, digest and tools, last five journal lines; for a thing no lease owns, `not leased` plus the listener's pid and command, or `skipped` for a shared daemon (§6) | no |
| `lease logs <lease> [step] [--tail N] [--grep RE]` | Log lines of the lease's steps | no |

Internal verbs: `lease daemon`, `lease setup`, `lease doctor`, `lease owns <pid…>` (the kill guard's lookup), `lease shim`, `lease api` (§5.4).

`idle` puts any future shed trigger on evidence: after a few weeks of journals, count leases idle for more than N hours in open threads and the memory they held. Until that shows harm, the owner's phase is the only trigger.

Exit codes: 0 ok; 2 refused (rights, held, conflict, bad params, no owner, no recipe, socket path, `gone`); 3 still waiting at `--max`, rerun the same command; 4 start failed; 5 foreign (something outside the lease answers on its port, URL or address); 6 mismatch or unsatisfiable; 7 daemon unavailable. `run` and `exec` return the command's code, or 125 when the lease failed first.

### 4.2 Error and warning lines

```
lease: refused: no owner (LEASE_OWNER and T3CODE_THREAD_ID are unset); next: lease run <recipe> -- <cmd>
lease: refused: sandbox-k1z9p is held by t3:thread/77ab… ("Iris verify"); next: wait for that thread, or lease get sandbox name=sandbox2
lease: gone: db-7m2qa is being deleted (its owner ended); next: lease get pg major=17
lease: no-recipe: ~/.t3/worktrees/eve/t3-ab12 has no lease.toml at this commit; next: lease get pg major=17, or the repo's own tooling
lease: unsatisfiable: pg major=16 extensions=vector: this machine's packages give 17 and 18 with vector; next: lease get pg major=17 extensions=vector
lease: start-failed: sandbox-k1z9p: job up exited 1 after 3.2s; next: lease logs sandbox-k1z9p up
lease: start-failed: dev-q2w3e: proc next not ready within 600s; next: lease logs dev-q2w3e next
lease: toolchain: /Users/edo/Library/pnpm/pnpm is gone since sandbox-k1z9p started; next: lease rm sandbox-k1z9p, then lease get sandbox
lease: foreign: WEB=http://127.0.0.1:21412 of app-q2w3e answers from pid 4411 (node, cwd ~/dev/x); next: lease why 21412
lease: waiting: sandbox-k1z9p is shedding (graceful stop, 41s); it resumes after; next: rerun the same command
lease: waiting: quiet held by t3:thread/3c2d… ("Bench") for 4m12s; next: rerun with run_in_background and --max 3600
lease: contract: lease.toml says lease = 2, this lease reads 1; next: upgrade lease
lease: stopped 1 leftover process (node, pid 51234) that the call started; to keep one, use lease get or the client API's spawn
WARN=sandbox-k1z9p runs ~/.t3/worktrees/eve/t3-ab12 at a1b2c3d; you are at d4e5f6a
WARN=dev-q2w3e port web moved 21412→21877 (another process took it while the lease was shed)
WARN=db-7m2qa job migrate inputs changed; rerun when free (held by a running call)
WARN=s3-4kd2p serves on its container address 192.168.64.5 (localhost publishing failed on this Mac)
```

The first warning is lane A's `serves` field: a PASS against another branch's stack was a measured harm (F4).

### 4.3 Cost of each command

Targets are against Go's measured 3.6 ms start and 6 µs socket round trip. Tokens assume about 4 characters a token (guess).

| Command | Lease's own latency | Tokens in / out |
|---|---|---|
| `get` of a ready lease | p50 ≤ 10 ms, p99 ≤ 20 ms: the CLI's start, one round trip, the listener check over the members' own sockets (P1), and input hashes read from a cache keyed by path, inode, size and mtime. The owner batch runs after the reply | 10 / 30 |
| `get`, new lease | ≤ 20 ms plus the resource's own start; one shim per proc with systemd (2.6 ms p50, E2) | 12 / 40 |
| new database from a stored template | ≤ 20 ms plus cluster clone and start: 2.36 s for a 321 MB cluster on APFS (E6-mac); a recipe's smaller template is unmeasured on either disk | 12 / 40 |
| new container | ≤ 20 ms plus the image pull at first use; on the Mac about 0.6 s of VM boot (warm `run` 0.65 s) | 12 / 40 |
| `run`, `exec` | ≤ 15 ms before `cmd`, ≤ 5 ms after | 15 / the command's own |
| `ls`, `why`, `logs` | ≤ 10 ms, plus the activation after an idle exit | 4 / 40 to 120 |

A builder session (one database, one app stack, three test runs, one log read) costs about 1,400 tokens in and 250 out (inferred), against 3,000 to 10,000 tokens of hand-run setup (v1's estimate). Teardown costs zero calls.

### 4.4 Quiet, and admission per call tree

`lease run --quiet -- <cmd>` takes the one exclusive grant. Shared work is every in-flight `run` or `exec` without `--quiet`, and every lease in `Starting`, which I16 bounds. A quiet request is granted once no shared work from outside its call tree is in flight; quiet requests queue FIFO, and new outside work waits behind them, bounded by `--max`. A call tree is a call plus every CLI invocation whose `TMPDIR` lies under `~/.lease/c/<call>/`: the mark that defines membership also defines the tree. Work inside an admitted tree proceeds at once, so a bench that runs `lease get sandbox` inside its quiet command, or a running test that calls `lease get db` while quiet waits, both finish. Outside load never gates anything; it is stamped on every result. A quiet grant is journaled with its call, so a daemon restart does not grant a second one.

---

## 5. The four contracts

All four share one rule: **a plug-in or client describes, the core destroys.**

### 5.1 Kinds and drivers: `provider/1`, compiled in

`pg` and `container` are Go packages registered in `main`; `core` imports none. Only `container` has a driver, and the platform picks it: `apple` on the Mac, `docker` on Linux. A driver is the only code besides the core that destroys something, so the label check sits where the deletion happens.

```go
type Kind interface {
	Name() string
	Params() Schema                             // typed; unknown keys refused
	Lower(p Params, m Machine) (Lowered, error) // pure, once at get: steps, exports, Resolved; or Unsatisfiable{Field, Line, Next}
	AtReady(step string, dir AbsPath) []core.SysVID // OS objects a killed process would leave; nil for most kinds
}
type Driver interface {
	Name() string; Version() int
	Create(ctx Ctx, m core.LeaseMark, spec []byte) (core.DriverHandle, error) // idempotent by mark
	Observe(ctx Ctx, h core.DriverHandle) (Observed, error)                   // exists, running, labelled, endpoint
	Stop(ctx Ctx, h core.DriverHandle) error
	Start(ctx Ctx, h core.DriverHandle) error
	Destroy(ctx Ctx, h core.DriverHandle) error   // rereads the object and its label, then removes; missing = nil
	List(ctx Ctx) ([]core.DriverHandle, error)    // every labelled object, for L2
	Owner(ctx Ctx, addr netip.AddrPort) (core.LeaseMark, bool) // for I8
}
```

A release that changes a handle's shape converts the journal once at start and drops the converter in the next release.

#### `pg`: one cluster per lease, from packages (about 500 lines, guess)

- `major` is required, never defaulted. Optional: `extensions`, `user`, `password`, `databases`, `max_connections` (default 100), `comment`, `template`.
- **Toolchains come only from the machine's packages,** by absolute path in machine config: `[pg.bin] 17 = "/opt/homebrew/opt/postgresql@17/bin"` on the Mac (17.11) and `"/usr/lib/postgresql/17/bin"` on OVH (17.12), each with pgvector 0.8.7 from the same package manager (measured). `lease setup pg <major>` installs from Homebrew or PGDG apt and nothing else: no source builds, no Postgres in a container. `Lower` checks `--version` and each `share/extension/<ext>.control`; a pair the packages cannot give is `unsatisfiable`, naming what they can.
- Steps: `Dir data`, `Dir sock`, `Port pg`, a `Template` clone into `data`, then `Proc postgres -D … -p … -k <sock> -c listen_addresses=127.0.0.1 -c max_connections=N` with `StopSignal: INT` and `Ready: pg_isready`. Roles, databases, extensions and the comment are already in the template.
- **Stopping without leaking IPC.** On the Mac `kern.sysv.shmmni` is 32, and every killed cluster has left a segment that no later start reclaims, since its data folder is gone (review 1, measured: 8 of 13 segments orphaned). So every stop of a cluster, `lease rm` and a delete after a crash included, sends `INT` (fast shutdown, in which Postgres removes its own IPC) and waits up to 60 s before any `KILL`. At ready, `AtReady` records the cluster's SysV ids: the segment key and id from `postmaster.pid`, and the semaphore sets keyed from the same base (P2). After a `KILL`, once no member is left, the delete removes each recorded id with `ipcrm`, only if its key still matches, `NATTCH` is 0 and its creator was the recorded postmaster (I3). Nothing else is ever removed; `lease doctor` lists orphaned ids of the user's that no lease recorded, for Edo.
- Exports: `url.<db>`, `port`, `sock`.

**Why one cluster per lease, not a shared cluster per toolchain.** A shared cluster clones a database in 0.15 s on APFS and 38.5 ms on ext4, where a cluster copy costs 2.2 s on APFS for a 321 MB cluster (E6). It loses on three counts that matter more:

1. *Cluster-wide names.* eve's tests run `DROP DATABASE IF EXISTS <fixed name> WITH (FORCE)`, `CREATE DATABASE <fixed name>` and `CREATE ROLE <fixed name>` (measured in `cutover/*.postgres.test.ts`, `LegacyDomainSql.postgres.test.ts`). Two leases on one cluster would drop each other's databases mid-test.
2. *Exact settings.* `max_connections`, the superuser (CI logs in as `postgres`) and every `-c` setting are cluster-wide. Per lease they are exactly what was asked (I9). F7's "too many clients" hit 19 sessions (A).
3. *Shared failure.* One OOM-killed backend restarts every backend; 33 of 38 OOM kills on OVH were machine-wide.

A per-lease cluster also keeps delete a unit stop plus a folder removal. The fast path survives inside a lease: a template's other databases are made with `CREATE DATABASE … TEMPLATE` within the cluster, once, at build.

**The content-keyed template store.** Every `pg` lease clones a template cluster.

- **Key:** sha256 of the toolchain identity, extensions, user, password, databases, comment, the template's argv and env, and the bytes of every file its `inputs` match.
- **Hit:** `Platform.Clone` copies the stored cluster into `data` (`clonefile` on APFS, a plain copy on ext4), and Postgres starts on it.
- **Miss:** the requesting lease builds in its own unit: `initdb -U <user>`, a temporary postmaster, roles, the first database and extensions, the recipe's `run` against it (`${url}`), `CREATE DATABASE <each other> TEMPLATE <db>`, `CHECKPOINT`, fast shutdown, then publish to `~/.lease/tpl/<key>/` by one rename. A template exists only once something needs it. One build per key: others wait in `Starting`; if the builder sheds, fails or passes its `ready_within`, the next waiter builds.
- **GC:** after each publish, keep the newest three per family (recipe and toolchain). A clone references nothing. This is the only eviction in `lease` (I14).

A seed cache is a template: a sandbox's seeded database is a `template` whose `run` is the sandbox's own seed command and whose `inputs` are its seed sources.

#### `container`: a generic Linux container, one driver per platform (about 800 lines, guess)

`lease get container image=… [platform=…] [cpus=…] [memory=…]`, or a recipe's `{ use = "container", … }`. Params: `image` (a tag resolved to a frozen digest) or `build = { context, file }`; `platform` (default `linux/arm64` on the Mac, the host's architecture on Linux); `cmd`; `env`; `ports = { <name> = <container port> }`; `data`, a Data folder bind-mounted at that path; `cpus`; `memory`; `ready`. Exports `addr.<name>` and `id`. Marks: label `lease.mark=<id>/<step>`, name and built-image tag `lease-<key>-<step>`.

| | `apple` (Mac) | `docker` (Linux) |
|---|---|---|
| Engine | Apple `container` 1.7.1: one small VM per container, nothing shared to size, stop or leak | Native `dockerd` (29.10 on OVH, `edo` in group `docker`) |
| Idle | Nothing runs. `container system start` before the first create (0.28 s); `container system stop` (0.14 s) once the driver holds no running object and `container ls` shows none at all, so a hand-made container is never stopped | `dockerd` is a system service outside `lease` |
| Create | `container run -d --platform <p> --label … --name … --cpus … --memory … -p 127.0.0.1:<band>:<port> -v <data>:<path>`; `--platform` on every pull, run and build | `docker run -d --platform <p>`, same label, name, sizes, port, mount |
| Size | the VM's size, exact; unset: `[container]` defaults in machine config, recorded in `Resolved` | exact when given; unset: unlimited |
| Endpoint | the published `127.0.0.1` port, probed once at first ready; on `No route to host`, the container's own IP for its life, with a `WARN` | the published port |
| Builds | `container build --platform <p>`; the driver counts builds in flight and runs `container builder stop` when the count reaches zero | `docker build` |
| Destroy | reread the label, `container rm -f`, remove images this lease built; never a base image, never `prune` | reread the label, `docker rm -fv`, networks, volumes, built images |

On the Mac, memory and disk return to macOS when a container or image is removed (measured), so shed and delete need no VM lifecycle. Neither driver changes the Docker context (F5).

There is no Docker Engine API kind. No repo under `~/dev` uses Testcontainers, pronta's recipe uses `container`, and nothing on an agent path speaks the Docker API (review 1, grep). A `docker-api` kind, through `socktainer` on the Mac, waits for that evidence.

### 5.2 Recipes: `lease.toml`, contract `lease = 1`

A data file at a repo's root that describes the repo's static stack inside a grant. The CLI reads it from the caller's git top level as the working tree has it, and nowhere else; resolves every `argv[0]` on the caller's `PATH`; and sends it to the daemon, which freezes it into `plan.json`. Teardown needs only the frozen plan, so a deleted or rewritten checkout cannot block it.

```toml
lease = 1                                   # contract major; required

[recipe.<name>]
summary = "<one line>"
args    = "pass"                            # flags after the recipe name become ${args}
params  = { <key> = "<default or 'required'>" }
dirs    = ["home"]                          # Data class; every lease also gets "scratch", the parent of each step's TMPDIR
ports   = ["web"]                           # or { web = { fixed = 5173 } }
socket_tail = 67                            # longest socket name a runtime makes under a lease dir
needs   = { db = { recipe = "db" } }        # or { use = "pg" | "container", … }
env     = { KEY = "<template>" }            # given to every step
export  = { KEY = "<template>" }            # printed by get, merged by run; loopback URLs checked (I8)

[[recipe.<name>.step]]                       # in order
proc | job = "<name>"
run    = ["argv", "…"]                      # argv[0] resolved and frozen at get (I10)
cwd    = "relative/to/checkout"
env    = { … }
ready  = "tcp:<port>" | "http:<port>/<path>" | "cmd:<argv>"   # the readiness hook
ready_within = 600                          # seconds to ready (a job: to its end); default 600, at most 3600
stop   = ["argv", …]                        # the graceful-stop hook; before shed and restart
stop_within = 60                            # seconds, at most 60
inputs = ["glob", …]                        # jobs only
leaves = true                               # jobs only: a launcher, which must converge
output = "json" | { file = "<template>" }   # jobs only
stop_signal = "INT"                         # procs only
```

**Lifecycle hooks, a closed set:** `ready` and `stop`. A resume reruns the steps that are not up. Anything else a runtime needs runs as a step, through `lease exec`, or through the client API.

**A launcher converges.** `leaves = true` declares that rerunning the job on a root it already started starts what is missing and leaves the rest running, as eve's and gtm's `up` do (P3). That is what lets a degraded lease recover without a kill.

**Templates, a closed set:** `${port.<n>}`, `${dir.<n>}`, `${args}`, `${param.<p>}`, `${need.<alias>.<KEY>}`, `${out.<json path>}`, `${url}` (inside a pg `template`), `${checkout}`, `${home}`, `${lease.id}`. A template naming a missing step, port or dir fails at freeze.

**What every step receives:** an environment built from nothing: the caller's frozen `PATH`, then `HOME`, `USER`, `LOGNAME`, `SHELL`, `LANG`, `LC_ALL`, `TZ`, then the recipe's `env`, then `TMPDIR=~/.lease/<key>/tmp/<step>/`. An agent's other variables, secrets included, never leak in.

**Versioning.** The core reads exactly one major. Minor additions are optional keys an older core refuses with `contract`. A breaking change ships with a codemod that rewrites every `lease.toml` in Edo's repos in the same wave, and the old parser is deleted in that release.

### 5.3 Owner sources: `lease-owner/1`

A process that answers, for the URIs of the schemes it registers: what phase is this owner in? It can also name an owner's ancestors, for `--for` and rights. It runs on the same machine as the daemon, as its child; nothing crosses machines. It is out of process because the platform's schema changes on its own schedule. A dead source means Unknown, which keeps everything.

```json
→ {"method":"initialize","params":{"protocol":"lease-owner/1"}}
← {"result":{"protocol":"lease-owner/1","schemes":["t3"]}}
→ {"method":"phase","params":{"owners":["t3:thread/9f1c…","t3:thread/77ab…"],"fresh":false}}
← {"result":[{"owner":"t3:thread/9f1c…","phase":"active","why":"open thread \"Findings review\""}, …]}
→ {"method":"ancestors","params":{"owner":"t3:thread/77ab…"}}
← {"result":["t3:thread/12cd…","t3:thread/0e9a…"]}                 // parent first, root last
← {"method":"changed","params":{"owners":["t3:thread/9f1c…"]}}     // a hint only
```

**Owner batches.** The daemon asks every live lease's owner in one `phase` request on every CLI connection, every `changed` hint and every lease transition. One batch is in flight at a time; a trigger during it marks one more batch to follow, so a burst costs two RPCs. A batch is never on a command's path: the reply goes out first. Missed hints therefore cost nothing: the next command anywhere on the machine re-reads every owner. A batch carries `fresh: true` when it holds a pending delete confirm.

A source answers `ended` only when irreversible, `unknown` on any doubt or schema mismatch, and only from the platform's durable record, never from a process being alive. With `fresh: true` it must not answer from a cache.

**`lease-t3`** (about 900 lines with its hooks, guess) reads T3's state database read-only, pinned to one schema version, and watches its WAL for hints. Open, running or paused threads are active (a usage-limit pause included); settled threads are dormant, with or without their worktree, since a settled thread can reopen and a worktree can be handed off; archived or deleted threads are ended; a helper is active while in its parent's `pendingBackgroundTasks` and ended after; T3 unreachable or an unpinned schema is unknown. It ships two optional Claude Code hooks: **the stamper**, which prefixes `LEASE_OWNER=t3:thread/<thread>/agent/<agent_id>` to a Bash command that mentions `lease`, so a helper's leases end with it; and **the kill guard**, which resolves the pids of `kill`, `pkill`, `killall` and `lsof … | xargs kill` through `lease owns` and refuses only a kill that would hit another owner's leased process.

### 5.4 The client boundary: how a dev sandbox uses `lease`

A dev sandbox is coupled to `lease` in three ways: a recipe that launches it inside a grant, a five-method runtime API through which it takes every port, process and cluster, and a socket it finds and is known on. Nothing else crosses: no shared files, no environment conventions, no `lease` code in the repo and no repo code in `lease`.

**1. The recipe launches the sandbox.** eve's and gtm's recipes keep one launcher step (`up`, `leaves = true`) with a graceful `stop`, plus their database recipes (`recipes/eve.lease.toml`). Their services are not listed as recipe `proc`s, because eve's sandbox must also run where `lease` never runs (the Academy, the fixer, a lease-less laptop): a second description of its services in `lease.toml` would drift from the one eve runs there.

**2. `lease-client/1` carries every resource.** A member of a lease calls it over the daemon's socket as JSON lines, or from a shell as `lease api <method> '<json>'`. Every method is idempotent by `name`, so a launcher that reruns after a crash, a shed or a degraded service converges instead of duplicating.

| Method | Request | Answer | Lifetime |
|---|---|---|---|
| `hello` | `{protocol: "lease-client/1"}` | lease id, step, folders, the methods this daemon serves, and `added`: every live name with its kind, state and handle | the connection |
| `port` | `{name}` | `{port}` from the band; the same name gives the same port | kept through shed; freed at `release` or delete |
| `spawn` | `{name, argv, cwd, env, ready?, ready_within?, stop?, stop_signal?}`; `argv[0]` absolute | `{pid}` once `ready` passes. A live proc of that name answers its pid; a dead one restarts | a proc in its own unit, marked like any step; its death degrades the lease; stopped at shed, hook first |
| `need` | `{name, kind, params}`, as a recipe's `needs` entry: a `pg` cluster from a template, or a container | `{exports}`; the same name and params give the same thing; other params are a `conflict` | kept through shed; freed at `release` or delete |
| `release` | `{name}` | `{}` | stops (hook first) and removes one thing this lease added, by verified identity |

Each call is journaled into `Lease.Added` before its effect (I1), so the invariants hold unchanged: marks before effects, destroy by identity, everything dies with the lease. At resume the launcher reruns, reads `added` from `hello`, and spawns what is not running. A sandbox's `restart web` is `release web` then `spawn web`; `park` is `release`. Its `status` reads `added`.

**3. Discovery and authentication.** The socket is `~/.lease/d.sock`, mode 0600 in a 0700 folder, so only the same user can connect. The daemon reads the peer from the socket by a handle that a reused pid cannot match (`SO_PEERPIDFD` on Linux, `LOCAL_PEERTOKEN` on macOS) and resolves it with `MemberOf`: a caller is whichever lease it is a member of, and acts only on that lease. There is no token to leak and no variable to forget. A caller that is no member gets `refused: not a member`.

**Versioning.** `lease-client/1` is a major. New methods are additive and listed by `hello`; a client that needs one the daemon lacks fails closed with `contract`. A breaking change is `lease-client/2`, shipped with both sandboxes' change in one wave.

**The seam inside eve, two adapters.** eve keeps one resource interface (ports, processes, Postgres and the seed store) with two implementations:

| Adapter | Chosen when | Ports | Processes | Postgres, seed store | Coordination |
|---|---|---|---|---|---|
| `lease` | the caller is a member of a lease (`hello` answers) and passes no `--instance` | `port` | `spawn`, `release` | `need` of a `pg` with a seed `template` | none; `lease` decides |
| `self` | every other case: the Academy, the practice host, the fixer, a lease-less laptop, `--instance N` | today's allocator under its lock | today's `spawnService` | today's `startPostgres`, `seedCache` | today's slots, memory guard and registry |

The `self` adapter is today's code moved as is in stage 1, which production needs anyway (lane D, fact 1). An agent caller outside any lease (`T3CODE_THREAD_ID` set) is refused by eve with `next: lease get sandbox`, so on an agent machine `lease` is the only arbiter. `academy up` inside a grant passes `--instance 0`, so on agent machines it runs production's mechanism inside the grant, contained like any launcher's daemons; the practice host never learns `lease` exists. Inside a lease, eve refuses `academy up --launchd`: lease's units already survive a T3 restart, and launchd's heal job would bring killed processes back after a shed or delete. gtm has the same seam; its `self` adapter is its current mechanism (§11, decision 5).

**What is state, not coordination, stays.** `resume.ts` is eve's stop and resume state: the `stopped.json` marker its `stop` writes and its `up` reads (E5), `seeded.json`, and `ports.json`, which keeps ports stable across resume (E3). `strayInstalls.ts` guards the checkout against a stray pnpm install (the 24 Nov incident). Both run under both adapters; under `lease`, `port` makes `ports.json` redundant, so it is read only by `self`.

**What each repo deletes and keeps.** eve's line counts are measured file sizes (lane D); gtm's split is inferred from file names.

| Repo | Deletes, in stage 3 | Keeps |
|---|---|---|
| eve, `apps/server/scripts/sandbox/` | Agent-only coordination, each only once the parity harness and the fixer bench show it inert in `self`: `owner.ts`, `inventory.ts`, `checkoutDrift.ts` (`lease`'s `serves` warning replaces it) and their `cli.ts` callers (`autoInstance`, `ownedByThisThread`, `leastRecentlyUsedOfMine`). A file the harness shows acting stays in `self` | App knowledge: services' argv, env and probes, the fakes, the egress sink, seeds, scenarios, `dateShift`, the app verbs. State: `resume.ts`, `strayInstalls.ts`. The `self` adapter: `lock.ts`, `processes.ts`, `services.ts`'s ports and spawn specs, `state.ts`, `postgres.ts`, `seedCache.ts`, `startSlots.ts`, `memory.ts`. The new `lease` adapter (≈200 lines, guess) |
| gtm, `apps/server/src/bin/sandbox/` | `owner.ts`, `inventory.ts`, the checkout-hash roots in `paths.ts` | Sign-in and `workos-credentials.ts` (port 5173 is a fixed recipe port), `act`, `chat`, `interpret`, `observe`, `plan`, `checkpoint`, `snapshot`, `words`, the fakes in `src/sandbox/`, its mechanism as `self`, and the new `lease` adapter; its seed cache becomes a `need` template under `lease` |

---

## 6. The platform interface

```go
type Platform interface {
	Spawn(l Key, step string, s SpawnSpec) (ProcHandle, error)   // in the step's unit, TMPDIR set before exec; stdio may be passed fds
	Members(l Key) ([]ProcHandle, error)                          // every live process of the lease
	MemberOf(pid int) (Mark, ProcHandle, bool)                    // for why, owns, I8, call cleanup and client auth
	Kill(l Key, step string, sig Signal, grace time.Duration) error // step "" = the whole lease
	Watch(h ProcHandle) <-chan ExitInfo                           // exit, with OOM named where the OS can
	Same(h ProcHandle) bool                                       // still this pid with this start time
	ListenerOf(port uint16, among []ProcHandle) (pid int, ok bool) // only the given processes' own sockets
	Clone(src, dst AbsPath) (CloneMode, error)                    // "cow" or "copy", always reported
	Layout() Layout                                               // lease root, socket limit
	Load() LoadStamp                                              // 1-min load and logical cores
}
```

Ten operations, one backend per OS. Everything else is the same code on both.

**Membership.** A process belongs to lease L, step S, by the first of these that holds:

1. The daemon spawned it for S: its `(pid, start time)` stamp matches.
2. Linux only: its cgroup is under `lease-<key>.slice`, in S's scope.
3. Its initial environment's `TMPDIR` is readable. Under `~/.lease/<key>/tmp/<S>/` it names S; elsewhere in the folder it names the lease, and the closure names the step; under `~/.lease/c/<call>/` it names that call; anything else names no lease. A readable `TMPDIR` always wins over rule 4.
4. Its environment is unreadable, and its parent or its process-group leader is a member, each re-stamped. This closure covers what cannot be read: on macOS 27 a non-root read returns no environment for Apple binaries and Postgres backends.

Every stamp a scan finds is remembered until that process exits, and journaled at `Ready` and at shed, so a process whose parent exits after a scan stays a member. An executable listed in machine config's `[members] skip` (by absolute path, such as `watchman`, `git fsmonitor--daemon`, `gpg-agent`) is no member, nor are its descendants, so a shed never stops a shared daemon a member happened to start; `lease why` shows `skipped`. A group or session alone is no mark: every eve service, and Playwright's browser, leads its own. Restarting step S stops S's members first, so a resume needs no generation counter.

| Operation | macOS (LaunchAgent, launchd `Sockets`) | Linux (`lease.socket`, `lease.service`, linger) |
|---|---|---|
| Spawn | `fork`, `setsid`, `exec`, `TMPDIR` set; stamp from `proc_pidinfo` | `lease shim` blocks on a pipe, D-Bus `StartTransientUnit` makes `lease-<key>-<step>.scope` in `lease-<key>.slice` with `PIDs=[shim]`, then the shim `execve`s: in its scope before its first instruction |
| Members | stamps, `TMPDIR` carriers (`KERN_PROCARGS2`), closure | the slice's `cgroup.procs`, `TMPDIR` carriers anywhere (`/proc/*/environ`), closure |
| Kill | each member by verified stamp: `sig`, grace, `SIGKILL`, until none is left | `cgroup.kill` after `sig` and grace on the slice or scope (unprivileged, E2), then verified signals for carriers outside, such as a launcher's own `systemd-run` scopes |
| Watch | `kqueue NOTE_EXIT`, rescan when the leader exits | pidfd; `cgroup.events`; `memory.events` `oom_kill` |
| ListenerOf | each given process's fds (`PROC_PIDLISTFDS`), then `proc_pidfdinfo` on its sockets | each given process's socket inodes (`/proc/<pid>/fd`), matched in `/proc/net/tcp{,6}` |
| Clone | `clonefile(2)`: `cow` | plain copy (ext4 has no reflink on OVH, measured) |

The Linux backend needs a systemd user manager, which both agent machines have.

**Why a scope per step on Linux.** A scope has no main process. A launcher such as `pnpm -s sandbox up` exits 0, and the daemons it started stay in its scope (2/2, E2). A oneshot service without `RemainAfterExit` kills them at once; with it, it reads `active (exited)` after `cgroup.kill`, a state that lies. A dash in a slice name means nesting, so `lease-q8rt5.slice` is a child of `lease.slice` by name alone.

**Ports.** The band is 20000 to 32767 everywhere, below both ephemeral ranges (macOS 49152 to 65535, OVH 32768 to 60999). A claim lives in the reducer only (I7). While a step is down nothing is bound, so a connection to a shed lease is refused at once (0.00 s, measured), where a bound, non-listening hold made it hang for 2 s and blocked no other binder on the Mac (review 1). If a foreign process took the port meanwhile, the resume moves it and prints `WARN` (E3: only then); a taken fixed port is `foreign`.

**What T3's scopes force on Linux** (lane C, read in T3's code). T3 stops an agent's `t3code-claude-*.scope` when its session ends and the whole agents slice when its server starts, so the CLI never forks a long-lived process: the daemon spawns every proc, launcher and `exec` into `lease.slice`, whose `CPUWeight` comes from machine config (`[linux] slice_weight`, set to match the agents' weight on OVH). A `systemd-run --scope` from inside an agent's scope moves the launcher out, and stopping that scope leaves the daemons alive (E2). `lease run`'s command stays in the agent's scope on purpose, under T3's memory cap; an `exec`'s command leaves it, bounded by its CLI's life.

**Memory.** `lease` adds no memory-capping logic (Edo's rule). On OVH, long-lived servers run in `lease.slice`, which has no limit, instead of the agents slice (`MemoryMax` about 27.2 GiB); test runs, builds and `tsgo` stay inside it through `lease run`. The slice protected little: 33 of 38 OOM kills were machine-wide. The read-only proof of need is to sum RSS by role in those kills' task dumps; only if stack services held more than the agents slice's roughly 4 GiB of headroom does `lease.slice` get one static `MemoryMax`. `lease ls --all` shows its `memory.current` and `memory.events`. On the Mac a container's memory is its VM's size.

---

## 7. Worked examples

Each file in `recipes/` parses with `tomllib`. Line counts are `wc -l`, then content lines (measured). Each uses only §5.2's schema.

| Recipe | Lines | What it shows |
|---|---|---|
| `eve.lease.toml` | 51 / 37 | Stage-2 shape: `sandbox` and `practice` launch eve's CLI inside a granted state home (`leaves = true`, a JSON or file `output` for exports, a graceful `stop` that keeps eve's resume marker); `test-db` and `comments-db` are packaged PostgreSQL 17 clusters, the second with pgvector. In stage 3 the `sandbox` step drops `--instance 1`, which selects eve's `lease` adapter. CI runs 16; aligning it is a later eve cleanup (Edo's ruling) |
| `gtm.lease.toml` | 43 / 33 | `sandbox` with exports from gtm's JSON; `workos` claims port 5173 exclusively, since WorkOS redirects only there, and probes it so I8 checks its listener; `gate-db` on CI's PostgreSQL 18, which the Mac's Homebrew has and OVH answers `unsatisfiable` for, until `lease setup pg 18` |
| `pronta.lease.toml` | 31 / 23 | `db` with a migrated template keyed by `drizzle/**`; `dev` on a granted port; `s3`, MinIO as a `container` with its data in the lease and the bucket made by `curl --aws-sigv4` (not run here). Zero pronta changes |
| `rails.lease.toml` | 29 / 23 | A stack nobody designed for: a `db:prepare` template, Redis as a `proc`, puma with `-P ${dir.scratch}/server.pid` so leases in one checkout do not collide, Sidekiq |

- **eve:** `lease get sandbox --pg --api --seed`; `lease run sandbox name=sandbox -- pnpm playwright test e2e/findings` on that same lease; `lease run test-db -- node --test packages/database/src/queries/user-connections.test.ts` on a cluster of its own, even with another such run in the same thread. Its Postgres socket path is 28 + 67 = 95 bytes, under the 100 checked (computed). `WEB` and `SERVER` come from eve's JSON, and I8 checks both before `READY`.
- **gtm:** five verifiers in one checkout each get their own sandbox root, ending gtm's one-sandbox-per-checkout serialisation (F8). `socket_tail = 40` is a guess. In stage 2 gtm's seed cache sits outside the lease folder, shared by every lease through one inert line; that is an accepted exception to rule 1 (gtm's cache is already shared by its sandboxes today), and stage 3 replaces it with a `need` template.
- **pronta:** `lease run db --ports E2E_PORT -- pnpm e2e` gets its own port and `TMPDIR`, which isolates `os.tmpdir()/pronta-e2e-storage`. `S3_ENDPOINT` comes from `addr.api`, right even when the Mac falls back to the container's IP.
- **Rails:** `lease run db -- sh -c 'DATABASE_URL=$TEST_DATABASE_URL bin/rails test'`. A Django and Celery stack has the same shape.

---

## 8. Mapping to evidence

| Class | Mechanism | Left unprevented |
|---|---|---|
| F1 kills of another's processes | No name or port is a kill target (I3). `lease why` answers whose a thing is. The kill guard refuses raw kills of another owner's leased process. A cluster per lease and per call, so tests cannot drop another's databases. Shared daemons are skipped by membership | Raw kills of processes no lease owns |
| F2 lifetime tied to the shell, harness or T3 | Long-lived processes run in lease's own units, outside every agent tree. Owner liveness is a durable record, so a usage-limit pause or a T3 restart is Active. A daemon restart ends no call | Whether a T3 restart on the Mac reaches a LaunchAgent's children (P5) |
| F3 orphans and leaks | Every leased thing has an owner whose end sheds and then deletes it (L1), re-read in batches while the daemon runs. `lease run` and `exec` stop their call's leftovers, including a timed-out test's Chrome. Postgres IPC is recorded and reclaimed | Processes started by hand |
| F4 port collisions, wrong server | Band ports, unique (I7); a shed lease's ports are unbound, so connections are refused at once. Every probed port and exported URL checked at `READY` and on reuse (I8). The `serves` warning | A URL an agent kept from before a port moved; a fresh `get` is always checked |
| F5 shared Docker VM stop, context switch, resize | No shared VM: each Mac container is its own VM, sized by its request. No driver touches the Docker context | Raw `colima` or `docker context use` |
| F6 VM and container leaks | Labelled objects, destroyed by label reread. Memory and disk return to macOS at removal | Hand-made containers |
| F7 wrong Postgres version or setup | `major` required; package binaries; extensions checked; I9; exact `max_connections`; short sockets; migrations as a keyed template | CI's 16 against 17 until eve's CI moves |
| F8 app stack identity and isolation | A state home per lease; holds for other owners; `--for root` | A `--for root` lease after its creator's worktree is removed |
| F9 overload | One opt-in quiet grant, admission per call tree, `LOAD=` on every result | Outside load; lane A rules out gating on it |
| F10 disk leaks | Per-call and per-lease `TMPDIR` removed at end or shed; homes at delete; templates capped at three per family; `--platform` (33.8 against 5.3 GiB) | Tool caches and Playwright outputs (out of scope); shed leases of settled threads until archived (decision 4) |
| F11 slow cold starts after cleanup | Dormant owners shed and keep data; eve's graceful `stop` keeps its resume marker, before a shed and before a restart; new databases are clones | A cold start after a real delete, by design |
| F12 cleanup of something in use | Holds keep a lease for every user; `stop` and `rm` refused while held; a `get` during teardown resumes; no input rerun under another user | Playwright's browser GC setting |

---

## 9. Delivery

### 9.1 The staged path

Each stage ends in a check, and nothing in a later stage starts before it passes. Separation and its proof come before any deletion; deletion comes last.

| Stage | What lands | Check |
|---|---|---|
| **1. Production's parity harness, and eve's mechanism behind one seam, behaviour unchanged** (eve, amoreg-academy) | Lane D's parity harness for the Academy, kept as a rerunnable script, and the fixer bench on a locally built box. Then eve's resource code (ports, locks, registry, spawning, Postgres, seed store, slots, memory guard, `resume.ts`'s ports) moves as is behind one interface with a single adapter, `self`. Nothing is deleted, no flag changes, and the academy↔eve contract (lane D §1.1) stays byte for byte. It rides a normal Academy pin bump | The harness at pin against pin first: three runs, to measure its own spread; request outcomes that differ between pin runs are fixed in the harness before any candidate. Then pin against candidate, three runs per arm: identical request outcomes and lifecycle sequences (cold start, warm restart, `kill -9` heal, SIGTERM leaves nothing, idle copy close, `/end`, pool hours, `academy down` then `up` resumes instance 0 with its data), resources within the pin's spread. The fixer bench (`bench.sh` with `summarise.py`: cold and cached `up`, `two-up-idle`, one repro plan, plus `status`, `world`, `doctor`, `stop` and resume) three runs at base and candidate: equal. eve's suite green |
| **2. `lease` v1 on agent machines** (lease repo; may be built alongside stage 1, since it changes no eve code) | U0: the proofs before building (§11). U1: core, DST, journal, ports, CLI. U2: the macOS and Linux backends, socket activation, idle exit, the shim. U3: `pg`, `container`, templates. U4: `lease-t3` in shadow mode, then acting with the kill guard and the skill. eve's and gtm's `lease.toml` in the launcher shape: their CLIs run unchanged inside a grant, on their own mechanism (eve's with `--instance 1`). The logbook moves onto `lease` (`lease get <recipe> --for root`), deleting its own environment pipeline and kill guard | DST 10,000 seeds green. Real-OS suite on both machines: the daemon `SIGKILL`ed at every fault point, including during a `lease run` and an `exec`, with leases and calls adopted and no command killed; a CLI killed mid-`exec` leaves no process of its call; a step from an agent scope survives that scope's stop; a shed port refuses at once; `lease rm` of a cluster leaves no IPC id (`ipcs`); a degraded eve and gtm lease recovers by a launcher rerun with its data; zero processes with nothing leased; ready `get` p50 ≤ 10 ms, p99 ≤ 20 ms on eve's sandbox; E4 rerun on OVH's NVMe; template clones timed on APFS and ext4. `lease-t3` replay of `release.log`: zero Ended answers for open or settled threads. eve's suite green; the fixer bench unchanged at base and candidate, since the fixer runs dev's head |
| **3. eve and gtm take every resource from `lease` on agent machines** (needs 1 and 2) | eve's `lease` adapter (§5.4), selected inside a lease with no `--instance`; the refusal of an agent caller outside a lease; the refusal of `--launchd` inside one; then the deletion of agent-only coordination that the harness and bench show inert (§5.4). eve's recipe drops `--instance 1`. gtm: the same seam and deletions, and its seed cache becomes a `need` template | The stage-1 harness at pin against candidate and the fixer bench, as in stage 1: equal. Both suites green. On both machines, under `lease`: eve's and gtm's sandboxes start, shed and resume with their threads and sign-ins kept; a killed service degrades the lease and the next `get` restores it without a clean start; `restart web` keeps its port; a grep of each repo's `lease` adapter finds no port probing, locking, spawning or cluster code |

`lease doctor --strays` reports hand-made clusters, Colima profiles, containers, SysV ids no lease recorded, and launchd jobs whose environment names a lease folder, once; removal waits for Edo. `docs/final-cleanup.md` runs after stage 3.

### 9.2 Production: behaviour unchanged

Production runs eve's sandbox mechanism today. The practice host calls `allocatePorts`, `spawnService`, `startPostgres` and `seedStoreFor` (about 1.8k lines), and `academy up` also runs the dev sandbox's `up` on instance 0, plus instance 98 on a seed-cache miss (about 3.9k lines, the host's set a subset; lane D, measured). Stage 1 moves exactly that code behind eve's seam as the `self` adapter, moved rather than rewritten, so Railway, the academy-dev droplet and Edo's review stack run the same instructions at the same cost. That is the only stage that changes code the Academy runs for its behaviour, and the harness proves it unchanged before its pin bump. Stage 3 deletes only agent-only code from `self`, and only what the harness shows inert there; anything it shows acting stays. There is one mechanism in eve, not two: `self` serves production, the fixer and lease-less laptops, and `lease` serves agent machines.

Production gains such as no instance 0 or fixed container ports are optional, proven separately by the same harness, and owned by the Academy thread, not this design.

**`lease` in production: rejected for now.** It would put a developer tool, built for agents, inside a production container. Railway containers have no systemd, so it would need another platform backend, and an owner source for learner sessions, widening `lease` from agents to any program holding resources for anyone. A `lease` bug would become a production incident debugged inside a container. None of that reduces cost or problems for production today, which is Edo's bar.

### 9.3 The cloud fixer: it keeps eve's standalone path

Edo approved `lease` on the fixer only once proven, and only as a clean, orthodox change. It is not one, for five reasons read in eve's `scripts/fixer/box/` at `origin/dev` (measured):

1. **Its network jail.** The gate and the named tests run as `fixer-tests` in a network namespace of their own with only loopback (`isolated`, `unshare --net`; `verify.ts`'s runner). `lease` runs long-lived services in its own units, outside the caller's tree and so outside that namespace: a jailed test could not reach a leased Postgres over TCP. A namespace-aware spawn is a feature no agent machine needs.
2. **No systemd and no socket activation.** The box is `node:24-bookworm` with `tini` as PID 1. It would need a third backend (the Mac's `setsid`, stamps and closure on `/proc`) and a `lease daemon` that `run.sh` starts per user, closing fd 3 so Railway's exec returns.
3. **Two users, empty environments.** `fixer-tests` and `fixer-judge` each run a sandbox, so two daemons with disjoint bands; every user switch is `env -i`, so `sandbox.sh` must set an owner pinned to the box (`pid:1@<start>`); `sandbox.sh read` and `guard.ts` assume the state home under `~/.local/state/amoreg-eve-sandbox/`.
4. **Two generations.** The box's scripts come from main's sha and drive dev's head on a request run, while an incident run uses main's sandbox, which has no `lease.toml`. `sandbox.sh` would carry both paths: a compatibility shim.
5. **Nothing to gain.** Each box lives for one run and is destroyed; `run.sh` already kills each user's processes (`pkill -KILL -u`) and wipes the sandbox's files between passes (`fresh_sandbox`). No failure `lease` prevents is open there.

**The minimal standalone path.** The fixer keeps running `pnpm -s sandbox up --pg --api --findings-next --seed --instance 1`, which selects eve's `self` adapter, unchanged: no change to the box, its scripts or its users. Its bench runs at base and candidate before every eve merge in stages 1 and 3, because it is unpinned.

**What it means for the full handover.** The handover is complete where `lease` runs: on agent machines eve's and gtm's sandboxes make no resource decision. eve's own mechanism is not deleted, because production needs it anyway and the fixer is a second lease-less user of it; it shrinks by the agent-only coordination and lives in one place, behind one seam. A teammate's laptop rides the same `self` path, so no human ever needs `lease` (finding 16). Reopen the fixer question only if the box drops its network jail or `lease` gains a reason of its own to spawn into a caller's namespace, and then with a bench that shows a gain.

---

## 10. Size

Estimates (guess), Go, excluding tests: core reducer 1,150; recipe, plan and hooks 550; world (executor, redo log, ports, owner batches, templates, idle exit, client API, call re-attach) 1,300; platforms 520 (macOS) and 480 (Linux); CLI and server 850. **Core total ≈ 4,850.** Kinds and drivers: `pg` 500, `container` 800. `lease-t3` 900, in its own repo. DST harness 1,900. In eve: the seam is a move; the `lease` adapter ≈200 lines.

Concepts an implementer holds: **lease, owner, hold, call, phase, grade, step, mark, plan, quiet, template**: eleven. An agent holds a lease, its name and eight verbs; a sandbox holds five methods. Against v1's 13 resource kinds, 4 grades, 10 states, 3 slots, router, socket proxy, pins, reclaim, cache API, Swift helper, shared VM lifecycle and legacy mode, this design has 2 kinds, 3 grades, 7 states, 1 slot and no lifecycle timer.

---

## 11. Proofs before building, risks and decisions

**Proofs before building** (U0). Each is a fact a fix depends on, with its test and the result that would change the design.

| # | Fact | Test | Result that changes the design |
|---|---|---|---|
| P1 | The listener check over members' own sockets fits the ready `get` budget | A Go probe of `ListenerOf` over a running eve sandbox lease (about 25 members), 1,000 calls at a load near 4 on the Mac, and on OVH | p50 above 2 ms: I8 runs at `Ready`, at resume and after `Degraded` only, not on every reuse |
| P2 | Which SysV objects a killed Postgres 17 leaves, and how they tie to its cluster | A packaged cluster on the Mac and a Linux VM: `ipcs -m -s` and `postmaster.pid` before, `SIGKILL` of the postmaster, `ipcs` after; then a fast shutdown by `INT`, with clients connected, timed | Semaphores left that no key in `postmaster.pid` or the data folder's inode ties to the cluster: delete relies on the `INT` stop alone and `lease doctor` reports leftovers. A fast shutdown over 60 s with clients: the grace becomes a recipe parameter |
| P3 | eve's and gtm's `up` converge on a running root | `up` with one service killed, rerun on the live root, five times each: every service back, threads and sign-ins kept, no other pid changed | Either one kills or wipes: its launcher rerun runs its `stop` hook first (slower, data kept), and the recipe says so with `converges = false` |
| P4 | The longest legitimate start, for the `ready_within` default | eve's `up --pg --api --findings-next --seed` with a template miss, and gtm's `up --dev`, three runs each on the Mac and OVH | The slowest run times two above 600 s: the default rises to it; above 3600 s, template builds get their own bound |
| P5 | Socket activation, idle exit and T3 restarts | launchd `Sockets` and `lease.socket` with linger activating the Go binary, idle exit, then a T3 restart on each machine with a lease running | A T3 restart that reaches a LaunchAgent's children, or an activation that fails: stage 2 stops until another start path is designed |

**Risks.**

1. *A persistent owner-source misread.* The two-step delete stops a misread that lasts one read, not a repeated one. `ended` only for archived or deleted threads, schema pins that answer `unknown`, and a shadow mode with zero Ended answers for live threads before grades act, are the guards.
2. *Two adapters in eve.* A change to eve's services must work under `self` and under `lease`. The fixer bench and the harness prove `self`; `lease`'s real-OS suite proves the other. A change that skips one can break it.
3. *Apple `container` is young* (1.0 in June 2026). Localhost publishing failed for about 100 minutes at first, likely until a Local Network prompt was approved (guess); the IP fallback covers it. `npm i` inside a container took 6.4 s against 1.4 s on the shared-VM runtimes (one run, unprofiled). Many containers at once are unmeasured.
4. *macOS membership depends on `TMPDIR` and the closure.* A runtime that scrubs `TMPDIR` and re-parents children into new groups would hide them, and so would an Apple binary born and orphaned between two scans. E1 found none among eve, the practice host, Chromium and Postgres. `lease doctor` reports unmarked processes whose cwd is in a lease folder.
5. *Separating eve's mechanism is a move of live code.* Stage 1 changes no behaviour by intent, and the harness at pin against candidate is what proves it; the Academy's pin keeps it away from production until then.
6. *T3's state database is private.* `lease-t3` answers Unknown on a schema it does not pin, which keeps everything but stops shedding until updated.
7. *Unbounded `lease.slice` memory on OVH.* The read-only OOM analysis decides it.
8. *eve's `--inspector-docker` assumes Colima.* `docs/final-cleanup.md` removes Colima; that flag then needs a Docker engine of its own, outside `lease`.

**Still unmeasured:** fsync on OVH's NVMe; a template clone on ext4, and on APFS below E6's 321 MB; Apple `container` under many parallel containers; the owner batch's read time on T3's database (off every command's path either way).

**Edo's decisions**, each with my default:

1. On OVH, a static `MemoryMax` on `lease.slice` after the OOM analysis? Default: no line unless stack services exceed 4 GiB in most machine-wide OOMs.
2. The Mac's default container size when a request names none (Apple's own is 4 CPUs and 1 GiB, which undersizes a browser). Default: 4 CPUs and 4 GiB (guess).
3. The cloud fixer stays on eve's `self` path (§9.3). Default: yes, reopened only on the conditions there.
4. Shed leases of settled threads keep their data until the thread is archived, since a settled thread can reopen. Default: yes; revisit if `lease ls --all` shows their folders growing.
5. gtm's own mechanism, kept as its `self` adapter for lease-less users, or deleted if only agents use gtm's sandbox? Default: kept, like eve's.

---

## 12. Rejected alternatives

| Alternative | Why rejected |
|---|---|
| **Wrap each runtime through a machine interface (v1)** | Schemas, nonces and a legacy mode, because v1 did not own the state home. Granting the home makes delete a folder removal plus a unit stop |
| **`lease` in production** | A developer tool inside a production container, another platform backend for no-systemd containers, and a scope widened beyond agents, with no cost or problem it removes there (§9.2) |
| **`lease` on the cloud fixer, for now** | Its network jail, no systemd, two users with empty environments and two sandbox generations, for no failure left open there (§9.3) |
| **A rewritten container-native runtime for the Academy** | A rewrite of every production lifecycle path at once, which lane D rated high risk; moving today's code as is gives the same separation with no behaviour change |
| **Eve's services as recipe `proc`s (the old stage 4)** | A second description of eve's services beside the one production and the fixer run; the client API gives `lease` the same ownership through eve's own code |
| **Leave the sandboxes' own arbitration beside `lease`** | Two arbiters disagree: eve's slot cap against `lease`'s admission, eve's memory refusal against `lease`'s grants (lane D). On agent machines only the `lease` adapter runs |
| **Grants patched into eve's allocator (`LEASE_PORT_*`)** | It keeps eve's allocator and adds a second. The `lease` adapter's `port` replaces the allocator there instead |
| **Port holds while a step is down** | On the Mac a bound, non-listening socket blocks no binder and makes connections hang 2 s (review 1); unbound, they are refused at once |
| **A `step` method in the client API** | A sandbox restarts its own services by `release` and `spawn` by name; its static stack is one launcher |
| **A `docker-api` kind and `socktainer` in v1** | No repo uses the Docker API from an agent path (review 1, grep) |
| **A shared Docker VM on the Mac (Colima, OrbStack)** | Colima idles at 1,145 MiB, never returns memory or disk, and starts in 12.7 s. OrbStack idles at 645 MiB, is a paid GUI app, and edited `~/.zprofile`, `~/.ssh/config` and the CLI plugins on first launch. Either needs a grace timer |
| **Postgres in containers, or from source** | Edo's ruling. Packages give exact majors with pgvector by absolute path |
| **A shared Postgres cluster per toolchain** | Faster to clone, but eve's tests drop and create fixed-name databases and roles, settings cannot be exact per lease, and one OOM kill restarts every lease's backends (§5.1) |
| **An environment variable mark (`LEASE_MARK`), or any variable holding a lease path** | eve's allowlist drops the first (0 of 35, E1); the second claims an agent's own `lease run` command through `PWD` |
| **A `.service` per step** | Without `RemainAfterExit` it kills a launcher's daemons; with it, its state goes stale after `cgroup.kill` (E2) |
| **One atomic file per lease instead of a journal** | Two `F_FULLFSYNC`s per `get` reach 16.5 to 17.6 ms p99 of 20 ms (E4-mac) |
| **A journal of inputs replayed through the reducer** | A newer reducer replays an older release's inputs into a different state; a redo log of resulting states does not |
| **A kill-only shed, or a restart that kills a launcher's processes** | eve then restarts clean and loses threads, sign-ins and blobs (E5) |
| **`lease.toml` from a git ref, parsers for old majors** | Clean break (Edo's ruling) |
| **A token or environment variable for client auth** | Peer credentials plus membership identify a caller exactly, with nothing to leak or forget |
| **Any lifecycle timer: TTLs, heartbeats, idle detection, a VM grace** | A timer reaps paused agents and approximates what the owner's record states exactly. Bounds on one operation (`ready_within`, `stop_within`, `--max`) are not lifecycle timers |
| **Out-of-process providers; recipes as code; plug-ins that destroy** | The label check must sit where the deletion happens, and teardown must not need the plug-in that made a thing |
| **Repo code at delete** | Up to 120 s, at whatever commit the checkout is now on |
| **`lease run` inside lease's units** | The work that ran away (tests, `tsgo`) would leave T3's capped slice |
| **Memory caps, memory-demand stops, start and heavy queues, load gating** | Edo's rule; no measured benefit; a text cap once cost a 46-minute wait (A) |
| **A `*.localhost` router; a Docker socket proxy** | I8 checks URLs at every `get`; the leaks in evidence are of containers `lease` labels itself |
| **Copy-on-write checkout clones; disk reclaim; cache stores** | No reflink on OVH; zero host `ENOSPC` (A); templates are the only store |
| **A VM per lease, a fork verb, memory suspend, wake-on-request** | No failure in evidence needs them; a suspend that keeps memory frees nothing, and wake-on-request needs a linger timer |
| **SQLite; a restart policy or `restart` verb** | A redo log needs no query engine; `get` converges a degraded lease and the client API restarts a sandbox's own service |

---

## 13. Review 1, finding by finding

| # | Finding | Fix, or why accepted |
|---|---|---|
| 1 | A daemon restart deletes a database a running test uses | Calls are journaled with their CLI's handle; `call:` is Active while that process lives; a lost connection ends nothing and the CLI re-attaches; at the CLI's exit the call's marked processes stop first, then its holds go (§2.3, I12, I13) |
| 2 | Stage 1 deletes `resume.ts` | `resume.ts` and `strayInstalls.ts` are state and checkout integrity: kept under both adapters. Deletions are re-derived by what each file does, and come last, after the harness (§5.4, §9.1) |
| 3 | A degraded launcher's restart wipes eve's data | A launcher reruns over its live processes; only a failed rerun stops its leftovers, hook first; every stop runs the hook (rule 3, §2.2, P3) |
| 4 | An input change restarts a server under another holder's test | Rerun only with no other call or holder live; else serve as is with a `WARN` (I4, §2.2) |
| 5 | One wrong `ended` refuses new leases forever; reads milliseconds apart | `State.Ended` is gone; only a delete commit is final (I6). The confirm needs a later batch triggered by an outside event. `ended` only for archived or deleted threads; settled is dormant (§2.2, §5.3) |
| 6 | A start that never readies blocks quiet, waiters and idle exit | `ready_within` on every step, default 600 s, at most 3600 (I16, P4) |
| 7 | Leases of ended owners leak while the daemon runs | Owner batches on every CLI connection, hint and transition, off the command path (§5.3, L1) |
| 8 | Mac port holds block nothing and make connections hang | Holds dropped on both platforms; claims live in the reducer; resume moves a taken port with `WARN` (§6) |
| 9 | Killing Postgres leaks SysV memory; 32 segments | `INT` before any kill, `lease rm` included; the cluster's IPC ids recorded at ready and reclaimed by verified id (§5.1, P2) |
| 10 | eve's `--launchd` heal revives killed processes | eve refuses `--launchd` inside a lease; `lease doctor` lists launchd jobs naming a lease folder (§5.4, §9.1) |
| 11 | `lease run <recipe>` shares one cluster between parallel runs | A recipe in `lease run` makes a per-call lease unless `name=` is given (§4.1) |
| 12 | The client API cannot express eve's verbs or recover after resume | Every method idempotent by name; `hello` lists `added`; restart and park are `release` and `spawn`, so five methods suffice (§5.4) |
| 13 | `lease exec` commands outlive the call | The exec's tree lives exactly as long as its CLI; stdio by `SCM_RIGHTS`; what must outlive it uses `spawn` (§4.1) |
| 14 | Stage 2 needs the no-systemd backend §9.2 rejects | The fixer does not run `lease`; it keeps eve's `self` path unchanged (§9.3) |
| 15 | Stages delete what the Academy runs before the harness exists | Reordered: harness and separation first, `lease` second, deletion last, each proven by harness and bench (§9.1) |
| 16 | Stage 4 needs teammates to install `lease` | Lease-less machines use `self`; no human needs `lease` (§9.3) |
| 17 | macOS membership blind spots; closure overrides a call mark | A readable `TMPDIR` always wins; stamps remembered until exit and journaled. A process born and orphaned between scans: accepted (risk 4) |
| 18 | The mark captures shared daemons | `[members] skip` in machine config; `lease why` shows `skipped` (§6) |
| 19 | A ready `get` will not fit 10 ms | Members' own sockets only; input hashes cached by stat; p50 ≤ 10, p99 ≤ 20 ms; P1 decides how often I8 runs (§4.3) |
| 20 | `get <recipe>` during `Deleting` contradicts I7 | The name frees at the delete commit; the new lease gets a fresh key (I7) |
| 21 | `Shedding{i, Resume}` leaves the stopped step undefined | A step is journaled down the moment its hook returns (§2.2) |
| 22 | Project names in the platform and recipes | The slice weight is machine config. Recipes only from the git top level: accepted, every repo in scope is one. gtm's shared seed cache: accepted for stage 2, removed in stage 3 (§7) |
| 23 | `docker-api` is ahead of its evidence | Dropped with `socktainer`; `--inspector-docker` stays outside `lease` (risk 8) |
| 24 | Owner identity can be copied | The peer is read by `SO_PEERPIDFD` or `LOCAL_PEERTOKEN`. The rest accepted: owners are one user's cooperating agents, and a stamper miss only lengthens a lease's life |
| 25 | Replay through a newer reducer differs | The journal is a redo log of resulting states (§3, Storage) |
| 26 | gtm's fixed port is only a mutex | The `workos` step probes `tcp:workos`, so I8 checks its listener (recipe) |
