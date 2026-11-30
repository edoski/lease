# `lease`, candidate 3: one directory per lease, grants instead of wrappers

Goal: the long-term ideal architecture for `lease`, a machine-level, project-agnostic tool through which agents, and only agents, request, use and release reserved computation on Edo's MacBook and his Linux OVH box.

The smallest design that meets it: **a lease is a directory plus a frozen plan; its owner's durable phase decides how far it winds down; every object it makes carries its mark; and a project's runtime receives its resources as plain `LEASE_*` variables instead of being wrapped.**

Labels: **measured** (read or run, here or in the named lane report), **inferred** (reasoned from measured facts), **guess** (a number or judgment nobody has measured). Lane reports are cited as A, B, C, D; the OVH facts file as OVH; the v1 design as v1.

Example recipes are real files next to this one, in `recipes/` (`eve.lease.toml`, `gtm.lease.toml`, `pronta.lease.toml`, `rails.lease.toml`). Each one parses with Python's `tomllib` (measured), and their line counts in section 7 come from `wc`.

---

## 1. The shape on one page

```
  agent's Bash call (T3 thread T, helper a91c)
  │  env LEASE_OWNER=t3:T/a91c     ← stamped by the harness adapter's PreToolUse hook (not core)
  ▼
  lease <verb> …  (CLI, same Go binary, about 4 ms to start)
  │  one JSON line over a unix socket
  ▼
┌──────────────────────────── lease daemon (one per machine, socket-activated) ─────────────────────────────┐
│  core: pure reducer   Step(state, input) → (state, effects)       single writer, no timers when idle         │
│    ├─ recipe: parse lease.toml (per major) → Plan IR, frozen into l/<id>/plan.json                          │
│    ├─ providers (in-process Go): pg (Lower only), docker (Lower + Driver)                                    │
│    ├─ owner sources: built-in proc:, call:, machine:   +  plug-ins over stdio JSON-RPC (lease-t3 serve)      │
│    └─ platform: darwin | linux   (spawn, members, kill, watch, clone, hold port, listener owner, adopt, load) │
│  storage: ~/.local/state/lease/l/<id>/{lease.json, plan.json, data/, logs/}   + audit.log (never read back) │
└────────────────────────────────────────────────────────────────────────────────────────────────────────────┘
        │ macOS: children of the daemon, setsid, env LEASE_MARK          │ Linux: transient units in lease-<id>.slice
        ▼                                                                ▼        (under lease.slice, outside T3's slices)
   postgres, next dev, pnpm -s sandbox up → eve's services, colima "lease" VM / native dockerd containers (labelled)
```

**Components and where they run:**

| Component | What it is | Runs where |
|---|---|---|
| `lease` CLI | The agent surface: 8 verbs | In the agent's Bash call. It never forks the daemon and never starts a leased process itself. |
| `lease daemon` | The single writer: the reducer, the effect workers, the owner-source supervisor | macOS: a LaunchAgent with `Sockets`, `KeepAlive`, `ProcessType=Interactive`, `AbandonProcessGroup=true`. Linux: `lease.socket` + `lease.service` in the systemd user manager (linger is on, OVH measured). |
| Leased processes | Everything a recipe step starts | macOS: daemon children in their own sessions. Linux: one transient service per step in `lease-<id>.slice`. Never in the caller's process tree or cgroup. |
| `lease run` commands | The agent's own command with leases' env | The caller's own process tree and cgroup, on purpose: it is call-scoped, so it should die with the caller. |
| Owner plug-in `lease-t3` | Answers "what phase is owner X in?" for T3 threads and helpers; its hook stamps `LEASE_OWNER` and runs the kill guard | A child process of the daemon (`serve`), and a PreToolUse hook (`hook`). Separate module, separate repo. |
| Recipes | `lease.toml` in each repo | Read by the daemon from the caller's checkout at `get`, frozen into the lease. |
| Machine config | `~/.config/lease/config.toml` | Per machine: port band, scratch root, socket root, Postgres toolchains, Docker mode, Linux slice properties, owner plug-ins. Every unknown OVH fact is one key here. |

**The five ideas:**

1. **The owner's durable phase decides everything.** An owner is an opaque string. A plug-in reports its phase: active, dormant, ended or unknown. Active keeps the lease running, dormant sheds it, ended deletes it, and unknown counts as active. No heartbeats, no TTL, no timers.
2. **Mark before create, destroy only what still carries the mark.** Every process, folder, container and VM is marked with its lease at birth. Nothing is ever destroyed by name, pattern or port.
3. **One directory per lease is the whole database.** There is no journal and no shared index. The single writer rebuilds its port table from those files at start, and recovery compares the files with the marks found in the world.
4. **Grants, not wrappers.** Every step gets `LEASE_PORT_<NAME>`, `LEASE_DIR_<NAME>`, `TMPDIR`, `LEASE_SOCK` and `LEASE_MARK`. eve and gtm read them through a seam of about 20 lines each and stay complete runtimes without `lease` (Railway, the fixer). A runtime that starts its own detached tree is a `launch` step, and anything an agent runs *inside* a lease goes through `lease exec`.
5. **Three plug-in seams, each with its own reason to exist.** Providers are compiled in, because they destroy things. Recipes are data, frozen at start. Owner sources run out of process, because they read another system's records and may hang.

---

## 2. Core data model (Go)

Go has no sum types, so each closed set is a sealed interface: an unexported marker method, constructors that validate, and the `go-sumtype` linter in CI to make every `switch` exhaustive (Type System Discipline). Every external input (CLI arguments, `lease.toml`, plug-in JSON, `lease.json` read back from disk) goes through one `parse*` function that returns these types. Nothing downstream re-validates.

```go
package core

// ---- identities (branded primitives; constructors validate) ----

type LeaseID string   // "<recipe>-<4 base32>", e.g. "pg-7m2q"; ParseLeaseID
type OwnerID string   // "<scheme>:<opaque>"; scheme ∈ registered sources; opaque never parsed by core
type StepName string  // unique within a plan
type ConnID uint64    // a live client connection to the daemon
type Gen uint32       // bumps on every (re)start of a lease

type Mark struct {    // written on every object at birth: env LEASE_MARK=<id>.<gen>, label lease.mark, path under l/<id>/
	Lease LeaseID
	Gen   Gen
}

type ProcStamp struct { // kernel identity of a process; a pid alone is never a target
	Pid     int
	StartUs int64 // darwin: kinfo_proc p_starttime; linux: /proc/<pid>/stat starttime → µs
}

// ---- owners and holders ----

type Phase uint8
const (
	PhaseUnknown Phase = iota // zero value: a missing answer can never read as Ended
	PhaseActive
	PhaseDormant
	PhaseEnded
)

type Holder interface{ holder() }
type LeaseHolder struct{ ID LeaseID }      // a dependent lease (needs.*): active while it runs
type CallHolder  struct{ Conn ConnID }     // a live `lease run` / `exec`: active while connected
type PeerHolder  struct{ Owner OwnerID }   // another owner that did `lease get <this id>`

// ---- the lease ----

type Lease struct {
	ID      LeaseID
	Owner   OwnerID            // exactly one, set at creation, immutable
	Name    string             // unique per Owner among live leases (I5)
	Plan    FrozenPlan         // immutable after creation; teardown reads only this
	Claims  Claims             // ports, immutable after creation (sticky through shed)
	Holders map[string]Holder  // key = canonical string of the holder
	Gen     Gen
	State   State
}

type Claims struct {
	Ports map[string]uint16 // name → port in the band, or a fixed singleton port
	Fixed map[string]bool   // which of them are singletons (5173)
}

// The observed state. Each variant carries only what is true in it.
type State interface{ state() }
type Starting struct{ Gen Gen; Done []Object; Next StepName; Deadline int64 }
type Ready    struct{ Gen Gen; Objects []Object; At int64; Load LoadStamp }
type Degraded struct{ Gen Gen; Objects []Object; Lost StepName; Cause ExitCause }
type Failed   struct{ Cause FailCause; Tail []string } // no live process; data and claims kept
type Shed     struct{ At int64 }                        // no live process, no scratch; data, claims, stopped driver objects kept
type Deleting struct{ Left []Object }                   // destroying; claims still held until Left is empty

// The wanted grade, a pure function of phases (never stored).
type Grade uint8
const ( GradeRun Grade = iota; GradeShed; GradeDelete )

// ---- objects: what exists in the world because of a lease ----

type Object struct {
	Step   StepName
	Mark   Mark
	Handle Handle
}
type Handle interface{ handle() }
type ProcHandle   struct{ Leader ProcStamp; Unit string }           // Unit: "" on darwin, transient unit name on linux
type DirHandle    struct{ Path string; Dev, Ino uint64; Class DirClass }
type DriverHandle struct{ Driver string; Version int; Ref []byte }  // opaque to core; a driver of ≥ Version reads it

type DirClass uint8
const ( DirScratch DirClass = iota; DirData ) // scratch: deleted at shed; data: deleted at delete

// ---- the frozen plan (what a recipe lowers to; the only thing teardown reads) ----

type FrozenPlan struct {
	RecipeMajor int               // the `lease = N` it was read with
	Source      RecipeSource      // checkout path, HEAD, dirty, sha256 of lease.toml
	Recipe      string            // "sandbox", "pg"
	Params      map[string]Value  // resolved, typed
	Needs       []Need            // dependent leases, created as LeaseHolder of each
	Ports       []PortReq         // name, or name+fixed port
	Dirs        []DirReq          // name + class
	Steps       []Step            // run in order; each waits for its readiness
	Env         []EnvVar          // fully resolved except ${port.*}/${json:*}, which bind at start
	Out         []EnvVar          // ≤ 4 headline lines
	Inputs      *InputsKey        // template inputs (pg); nil for most
}

type Step interface{ step() }
type JobStep    struct{ Name StepName; Argv []string; Cwd string; Env []EnvVar; Timeout int64; SkipIf string }
type ProcStep   struct{ Name StepName; Argv []string; Cwd string; Env []EnvVar; Ready Probe; StopSignal string }
type LaunchStep struct{ Name StepName; Up, Stop []string; Cwd string; Env []EnvVar; Timeout int64; Ready Probe }
type DriverStep struct{ Name StepName; Driver string; Spec []byte } // container, compose, vm

type Probe interface{ probe() }
type TCPProbe  struct{ Port string }
type HTTPProbe struct{ Port, Path string; Status int }
type PGProbe   struct{ Port string }
type LogProbe  struct{ Step StepName; Regexp string }
type ExitProbe struct{}   // launch: Up exited 0 and printed JSON
```

Illegal states the types rule out: a lease with no owner or two owners; a holder of an unknown kind; a `Ready` with no generation; a destroy target that is a pid without a start time; a plan step that names no kind; a `Phase` that defaults to `Ended`. What the types cannot rule out (port uniqueness across leases, holders pointing at deleted leases) is an invariant in section 3, checked by the simulation.

### 2.1 The two state machines

**Lease (observed state), driven toward the wanted grade:**

```
             get (new)                       all steps ready
   ∅ ───────────────────▶ Starting ────────────────────────────▶ Ready ◀─────┐
                             │  step failed / deadline                │       │ restart, lost proc re-run
                             ▼                                        ▼       │ (only by `lease restart`)
                           Failed ◀──────── start fails ───────── Degraded ───┘
                             │                                        │
       grade=Shed ───────────┴──────────▶ Shed ◀──────────────────────┘ (grade=Shed from any live state)
                                           │  get / run / exec / LeaseHolder becomes active  → Starting (Gen+1)
       grade=Delete (from any state) ─────▶ Deleting ──(Left empty)──▶ ∅ (directory removed, tombstone in audit.log)
```

**Grade (wanted), a pure function evaluated on fresh facts:**

```go
func Want(owner Phase, holders []Phase) Grade {
	p := strongest(owner, holders...) // order: Active = Unknown > Dormant > Ended
	switch p {
	case PhaseActive, PhaseUnknown: return GradeRun // Run means "keep what exists"; it never starts a Shed lease by itself
	case PhaseDormant:              return GradeShed
	default:                        return GradeDelete
	}
}
```

A holder's phase: a `LeaseHolder` is active while its lease's grade is Run, dormant while Shed, ended once deleted. A `CallHolder` is active while its connection is open, ended after. A `PeerHolder` takes its owner's phase. GradeRun never resurrects: a Shed lease starts again only when something uses it (`get`, `run`, `exec`, or a dependent lease starting). So a T3 thread that is unsettled again does not wake every lease it ever had (inferred: it should not, nobody asked).

**Per-object lifecycle** is trivial on purpose: created (marked) → live → destroyed. Stopping is destroying a process object; a stopped container is a live driver object in state "stopped", which the driver reports.

### 2.2 Storage on disk

```
~/.local/state/lease/                       (config: state_root)
  l/<id>/lease.json        the Lease record; replaced only by write-temp, fsync, rename, fsync dir
  l/<id>/plan.json         the frozen plan; written once, before any object exists
  l/<id>/data/<dir>/       data dirs (class data)
  l/<id>/logs/<step>.log   capped at 50 MB, newest half kept (O_APPEND, so truncation is safe)
  tpl/pg/<key>/            Postgres templates, content-keyed
  audit.log                one line per decision, for `lease why`; never read for a decision
<scratch_root>/<id>/       TMPDIR and scratch dirs (Mac default /private/tmp/lease; OVH: on disk, see 6.3)
<sock_root>/<id>/          short socket dir (Mac /tmp/l/<id>, 13 bytes + name; Linux $XDG_RUNTIME_DIR/lease/<id>)
```

Why no journal: every decision the core makes touches exactly one lease (Separate Before Serializing Shared State). The only cross-lease facts are port uniqueness and holder edges. The single writer keeps the port table in memory and rebuilds it from `l/*/lease.json` at start. Holder edges are stored on the held lease, as in Kubernetes' owner references (B). One directory per lease also means a corrupt record damages one lease, and that `rm -rf` of a lease's state is one path.

---

## 3. Invariants

Each one says how the design guarantees it and how the deterministic simulation (DST) checks it. The DST runs the real reducer against a fake world (fake platform, fake drivers, fake owner sources, fake clock) from a seed. It injects crashes between any two effects, stale and reordered phase answers, `unknown` storms, missed `changed` hints, pid reuse, foreign listeners, slow probes and driver errors (B's Sieve perturbations). It asserts the safety invariants after every step and the liveness ones once the run goes quiet.

| # | Invariant | Guaranteed by | DST check |
|---|---|---|---|
| I1 | **Mark before create.** Every object exists only after `plan.json` and a `lease.json` naming its step and generation are durable, and it carries `Mark{lease, gen}` from its first instant (env at exec, label in the create call, path under `l/<id>/`, unit in `lease-<id>.slice`). | The effect executor accepts a create effect only with a record version that was fsynced; the platform spawns with the mark in the initial env; drivers take the mark as a required argument. | After every step: every marked object in the fake world maps to a lease directory that names its step. A crash between fsync and create leaves an intent with no object, which the next pass creates or drops. |
| I2 | **Destroy only by re-verified identity.** A destroy names one object by handle. In the same writer step, just before acting, the platform or driver re-reads the object and confirms that its identity (pid and start µs, unit, dev and inode, container id) and its mark are unchanged. No API takes a name, a pattern or a port as a target. | The `Platform.Kill` and `Driver.Destroy` signatures take handles only. The re-read is inside them. | Pid reuse injected between the observe and the kill: the reused pid carries no mark, so no signal reaches it. The assertion: no unmarked fake process ever receives a signal. |
| I3 | **Nothing is shed while anything is active, nor deleted while anything is not ended.** Unknown counts as active. | `Want` runs on phases read *after* the lease's last holder or owner change (an epoch on the record); if the epoch moved between the read and the act, the core does nothing and re-reads (Kubernetes' fresh lookup, B). | After every step: no Shed or Deleting transition happened while the fake truth had an active or unknown reference. Sieve-style stale answers are the main attack. |
| I4 | **Ended is absorbing.** Once an owner is ended, it stays ended for that `OwnerID`. | The plug-in contract requires it (5.3). The core also records `ended` in the lease record and refuses any later `get` naming that owner: `lease: refused: owner t3:T is ended`. | A plug-in that flips ended → active is injected: the lease must already be Deleting or gone, and no new lease may name that owner. |
| I5 | **Unique claims.** Each band port, each fixed port and each `(owner, name)` belongs to at most one lease that is not deleted. | The single writer allocates from its in-memory table, which it rebuilds from every `lease.json` before serving; claims are written in the same record write as the lease's creation. A claim is freed only when the directory is removed. | After every step, including after crashes and restarts: the multiset of claims across all records has no duplicates. |
| I6 | **Ready means mine.** `READY` is printed only if every probed port's listener carries the lease's mark (the listening pid is a member of the lease, or, for a container, the publishing container carries the label). | `Platform.ListenerOwner(port)` and the docker driver's `PortOwner` before the transition to Ready. A foreign listener at first start reallocates that port once; at resume it fails with exit 5. | Foreign listeners injected on granted ports: no `Ready` with a foreign owner. |
| I7 | **Frozen plan.** Start, resume, stop, shed and delete read only `plan.json`. The repo's current `lease.toml` is read only by `get` to create a lease, or to warn that it changed. | `plan.json` is write-once; the teardown code takes a `FrozenPlan`, not a recipe path. | The fake repo's recipe is mutated or deleted at random: teardown outcomes are unchanged. |
| I8 | **The core touches only what it made.** Every destroy target carries the mark of the lease being destroyed. Unmarked processes, other people's containers and the Docker context are never touched. A marked object with no lease directory is reported, never destroyed. | I2's re-verification plus the mark comparison; no "adopt foreign" path exists. | Unmarked objects seeded into the fake world must all survive every run. |
| I9 | **No wait on the dead.** The quiet grant and every `CallHolder` live exactly as long as a connection. A dead CLI frees what it held. | Both are keyed by `ConnID`; the connection's close is an input to the reducer. | Random connection drops: the quiet grant is never held by a closed connection after the step that observed the close. |
| I10 | **No leak once everything has ended.** If the owner and every holder are ended and the platform and drivers answer, the next reconcile of that lease leaves no object with its mark and removes its directory. | `Want = Delete` drives `Deleting`, whose `Left` shrinks with each verified destroy; "not found" counts as destroyed (CSI, B). | Liveness: at quiescence, after ending every owner, the fake world holds no marked object and no lease directory. |
| I11 | **Crash convergence.** After a daemon crash at any point, the first reconcile pass makes records and world agree without destroying anything a live owner wants. | Crash-only daemon: start is recovery. `Platform.Adopt` and `Driver.List` find marked objects; each is matched to its record by mark and generation, re-stamped, and watched again. | A crash injected between every pair of effects in long runs, followed by restart: I1 to I10 still hold, and the end state equals the crash-free run's end state. |
| I12 | **Shed keeps what a resume needs.** A shed keeps data dirs, port claims and stopped driver objects, so a resume gets the same ports and URLs and the runtime's own resume path (F11). | Shed removes only process objects, scratch dirs and the socket dir, and releases VM holds. | After shed → resume in the fake world, the ports and data handles are equal. |

---

## 4. The agent interface

### 4.1 What an agent never supplies

Its identity (read from `LEASE_OWNER`), port numbers, instance numbers, paths, socket directories, a Postgres major it did not mean (the major is always explicit: a parameter or a repo recipe), or a teardown.

### 4.2 Commands

Eight verbs. Leases are addressed by id (`pg-7m2q`) or by name among the caller's own leases (`pg`). Parameters are `key=value`, so one grammar serves every recipe without per-recipe flags.

| Command | Does | Blocks |
|---|---|---|
| `lease get <recipe> [k=v…] [--name N] [--for root] [--replace] [--max 110s]` | Creates or returns the caller's lease of that name (default name = recipe). The same owner, name and parameters return the same lease (`READY=reused`), or resume a shed one (`READY=resumed …`). Different parameters are a conflict unless `--replace`. `--for root` asks the owner source for the root owner and makes it the owner, with the caller as a `PeerHolder`. | Until ready or `--max`. Rerunning the same command resumes the wait: (owner, name) is the idempotency key, so no ticket exists. |
| `lease get <lease-id>` | Uses another owner's lease: adds a `PeerHolder`, resumes it if shed, prints its headline. | Until ready |
| `lease run [<lease>[,<lease>…]] [--ports a,b] [--quiet] -- <cmd…>` | Runs the command in the caller's own process tree with the leases' env merged, a fresh `TMPDIR` deleted at exit, its own ports as `LEASE_PORT_<A>`, and a `CallHolder` on each lease for the call's life. `--quiet` takes the exclusive quiet grant (4.5). | Until the command ends |
| `lease exec <lease> -- <cmd…>` | Runs the command *inside* the lease: the daemon spawns it with the lease's mark, env and cwd (Linux: in the lease's slice), and streams its output back. Anything it starts belongs to the lease. This is how an agent runs a runtime's own verbs (`pnpm -s sandbox restart api`, `scenario x`). | Until it ends |
| `lease restart <lease> [<step>]` | Stops and starts one step, or all, on the same ports. | Until ready |
| `lease release <lease> [--delete]` | Sheds now, or deletes. Only the owner, or an ancestor its owner source names, may do so; a holder may only drop its own hold (`lease release <id>` by a holder does exactly that). | Until done |
| `lease ls [--all]` | One line per own lease; `--all` adds every lease on the machine with its owner and holders. | No |
| `lease logs <lease> [<step>] [--tail N] [--grep RE]` | Log lines. | No |
| `lease why <lease\|pid\|port\|path>` | Who owns and holds it, its state, and its last five audit lines. For a pid, port or path that is not a lease's: `not leased`, plus the listener's or owner's pid and command when the OS says. | No |

Internal, not taught: `lease daemon`, `lease doctor` (health and the config's effective values), `lease who <pid…>` (the kill guard's query; one line per pid: `<pid> <lease|-> <owner|->`).

### 4.3 Output grammar

- Success: at most five `KEY=VALUE` lines on stdout. First `LEASE=<id>`, then the recipe's headline lines, then one status line: `READY=<s|reused|resumed <s>|rebuilt <s>> LOAD=<1-min load ÷ cores, 2 decimals>`, plus `CLONE=copy` only when a clone fell back to a full copy, and `WARN=<text>` only the first time it applies to that lease. The full env is in `--json` and in every `run` and `exec`.
- A failure: one stderr line, `lease: <code>: <cause>; next: <command>`, then at most 8 lines of log tail prefixed `| ` when a process failed.
- `lease run`'s own line, on stderr after the command: `lease: exit=<n> <dur> load=<a>→<b>`.
- At most one progress line on stderr, only when a call waits.

### 4.4 Exit codes and exact lines

| Code | Class |
|---|---|
| 0 | ok |
| 2 | refused, conflict, missing, unknown, upgrade |
| 3 | still waiting at `--max` |
| 4 | failed to start |
| 5 | foreign listener on a granted port |
| 6 | capacity (port band exhausted) |
| 7 | daemon unreachable |
| `run`, `exec` | the command's own code; 125 when the lease failed before the command ran |

```
lease: refused: no owner (LEASE_OWNER is unset); next: lease run <recipe> -- <cmd>, or set LEASE_OWNER
lease: refused: owner t3:7f3c is ended; next: run lease from a live thread
lease: refused: sandbox-q8rt belongs to t3:7f3c (main); you may use it, not release it; next: lease get sandbox-q8rt
lease: refused: port 5173 (workos) is held by sandbox-d0e1 (t3:7f3c main); next: lease get sandbox-d0e1, or mode=api
lease: conflict: pg exists with major=16; next: lease get pg major=17 --name pg17, or add --replace
lease: missing: pg needs major (14|15|16|17|18); next: lease get pg major=16
lease: unknown: no recipe "sandbx" in /Users/edo/.t3/worktrees/eve/t3-ab12/lease.toml (sandbox, practice, test-db) nor built in (pg, docker); next: lease get sandbox
lease: upgrade: lease.toml declares lease = 2, this lease reads up to 1; next: tell Edo to update lease
lease: toolchain: no Postgres 16 with vector on this machine (config pg.toolchains); next: lease get pg major=17 ext=vector, or tell Edo
lease: waiting: pg-7m2q still building its template after 110s; next: rerun the same command (it resumes the wait)
lease: waiting: quiet is held by a run of t3:91ab (a91c) for 6m12s; next: rerun with run_in_background
lease: failed: sandbox-q8rt: pnpm -s sandbox up exited 1 after 3.2s; next: lease logs sandbox-q8rt
| Error: Cannot find module '@amoreg/platform-shared'
lease: foreign: port 21512 (web) of dev-q2w3 answers from pid 4411 (node), not from the lease; next: lease why 21512
lease: capacity: port band 20000-29999 has 3 free ports, dev needs 4; next: lease ls --all
lease: daemon: no answer on /Users/edo/.local/state/lease/d.sock after 2s; next: lease doctor
WARN=lease.toml changed since sandbox-q8rt started; it still runs the old recipe; next: lease get sandbox --replace
```

### 4.5 Quiet

`lease run --quiet -- <cmd>` takes an exclusive grant. Shared holders are every in-flight `lease run` without `--quiet` and every lease in `Starting`. Writer preference: once a quiet request waits, new shared work waits behind it; a quiet request waits only for shared holders that already exist, all of which are bounded calls or starts. Long-running servers hold nothing. Outside load never gates anything; it is stamped on every result (A). The grant lives on the connection (I9).

### 4.6 Cost of each command

Latency targets are B's T1 to T6. They rest on a measured Go start of 3.6 ms and a unix-socket round trip of 6 µs (B, measured), plus my guesses for the rest.

| Command | Tokens in / out (guess, 4 chars per token) | Added latency (guess, on top of the resource's own time) |
|---|---|---|
| `get` (new) | 10 to 15 / 30 to 45 | ≤ 20 ms p50: parse `lease.toml` (≤ 1 ms), 2 fsyncs (1 to 5 ms on APFS), port holds (µs), spawn (1 to 15 ms), probe backoff from 10 ms. The resource's own time is unchanged: a Postgres clone of a template about 0.6 s on APFS (B, measured: 0.25 s clone plus 0.36 s start); eve's own `up` 11 to 45 s. |
| `get` (reused) | 10 / 30 | ≤ 10 ms: start, round trip, one TCP re-probe per port |
| `run` | 10 + the command / 15 | ≤ 10 ms before the command starts, ≤ 5 ms after it ends (the `TMPDIR` delete runs after the exit line) |
| `exec` | 10 + the command / the command's | ≤ 15 ms (the daemon spawns, then streams) |
| `restart` | 8 / 15 | 10 ms plus the step's start |
| `release` | 6 / 10 | stop time of the processes (Postgres fast shutdown ≤ 1 s, guess) |
| `ls` | 3 / 15 per lease | ≤ 10 ms |
| `logs`, `why` | 8 / as asked; ≤ 60 for `why` | ≤ 10 ms |
| The hook (`LEASE_OWNER` stamp and kill guard), per Bash call | 0 | ≤ 5 ms p50, the Go start plus string work; `lease who` only when the command contains a kill |

A builder's whole session: about 300 tokens of `lease` output plus a skill of at most 40 lines (about 1,200 tokens, guess), against 3,000 to 10,000 tokens of hand management today (v1 §1.7, estimate).

### 4.7 Three short sessions

```
# An eve builder: CI-exact test database, then its own sandbox
$ lease get test-db
LEASE=test-db-7m2q
PLUGIN_CONNECTION_TEST_DATABASE_URL=postgres://postgres:test@127.0.0.1:21433/plugin_connections_test
AMOREG_REPLICA_TEST_DATABASE_URL=postgres://postgres:test@127.0.0.1:21433/replica_test
READY=0.7s LOAD=0.81
$ lease run test-db -- pnpm --filter plugins test
…
lease: exit=0 48s load=0.81→0.95
$ lease get sandbox profile=pg,api,seed
LEASE=sandbox-q8rt
WEB=http://127.0.0.1:21046
API=http://127.0.0.1:21045
READY=13.1s LOAD=0.92
$ lease exec sandbox -- pnpm -s sandbox scenario findings-open --instance 1   # runs in the step's cwd, with the lease's XDG_STATE_HOME
…
# It never releases. Its thread's settle sheds both; the thread's archive deletes them.

# A gtm verifier helper beside its parent's dev sandbox, in the same checkout
$ lease get sandbox mode=api --name proof
LEASE=sandbox-p7q2
API=http://127.0.0.1:21110
READY=16.8s LOAD=1.04
$ lease get sandbox mode=web --name proof-web
lease: refused: port 5173 (workos) is held by sandbox-d0e1 (t3:7f3c main); next: lease get sandbox-d0e1, or mode=api

# A benchmark
$ lease run --quiet -- node bench/compose.mjs --runs 5      # with run_in_background
lease: waiting: quiet: 2 runs and 1 start ahead
…
lease: exit=0 7m40s load=0.41→0.38
```

---

## 5. The three plug-in contracts

### 5.1 Providers: Docker/VM and Postgres

**Where they run: compiled into the binary, in-process, behind a Go interface.** A provider is the only code that knows how to destroy a kind of object the core primitives do not cover, and I2 has to hold *inside* that code. There are two providers and one author, so an out-of-process protocol would buy nothing but a second failure mode (Laziness Protocol). The core package imports no provider. Providers register themselves in `main`.

```go
package provider

const ContractMajor = 1 // bumped only by a breaking change to these interfaces

type Kind interface {
	Name() string                                    // "pg", "docker"
	Params() Schema                                  // typed params; unknown keys refused
	// Lower turns params + machine config into plan steps. Pure: no side effects.
	// It runs once, at `get`; its output is frozen, so teardown never calls it again.
	Lower(p Params, m Machine) ([]core.Step, []core.EnvVar, error)
}

type Driver interface { // only for objects that are not processes, ports or dirs
	Name() string
	Version() int                                    // stored in every DriverHandle it makes
	Create(ctx Ctx, mark core.Mark, spec []byte) (core.DriverHandle, error)   // idempotent by (mark, step)
	Observe(ctx Ctx, h core.DriverHandle) (Observed, error)                   // exists, running, still marked
	Stop(ctx Ctx, h core.DriverHandle) error
	Destroy(ctx Ctx, h core.DriverHandle) error      // re-reads the object, checks the mark, then removes; missing = nil
	List(ctx Ctx) ([]core.DriverHandle, error)       // every object carrying any lease mark, for adoption (I11)
	PortOwner(ctx Ctx, port uint16) (core.Mark, bool) // for I6 when a VM forwarder owns the host socket
}
```

**Versioning.** `ContractMajor` versions the Go interface. Each `DriverHandle` carries the driver version that made it, and a driver must keep reading every older handle version it ever wrote (Nomad's `RecoverTask`, B), so a newer binary can still destroy what an older one made.

**Postgres (`pg`): a `Kind` with no `Driver`.** A cluster is a process, a port, a data dir and a short socket dir, all core primitives (A, B). The kind's knowledge lives in `Lower`, about 250 lines (guess):

- `major` is required. `ext`, `user`, `password`, `databases`, `max_connections` (default 100), `comment`, `class` (`data` or `scratch`) and `template` are optional.
- The toolchain comes from machine config, by absolute path, never `PATH`: `[pg.toolchains."17"] bin = "/opt/homebrew/opt/postgresql@17/bin", ext = ["vector"]`. On OVH it is `bin = "/usr/lib/postgresql/17/bin"`, `ext = ["vector"]` (OVH measured: 17.12 with pgvector 0.8.7). A (major, ext) pair with no native toolchain lowers to the docker kind with an image from the same table: `[pg.toolchains."16"] image = "pgvector/pgvector:pg16"`. So eve CI's PG16 with vector is exact on both machines, at the cost of a container. `Lower` checks the binary's `--version` major and each `share/extension/<ext>.control` at freeze time, and refuses with `toolchain:` when one is missing.
- Steps: a `job` running `initdb` (skipped when `PG_VERSION` exists), or a clone of the template; a `proc` running `postgres -D … -p ${port.pg} -k ${lease.sock} -c listen_addresses=127.0.0.1 -c max_connections=N` directly, so the postmaster is the step's leader, with `StopSignal = SIGINT`; a `job` creating roles, databases, extensions and the comment marker; a `PGProbe`. A `scratch` cluster adds `fsync=off`, `synchronous_commit=off` and `full_page_writes=off`.
- Templates: key = sha256(toolchain identity, extensions, build argv, the bytes of every input file). They live in `tpl/pg/<key>/`, are built once per key (the key is a claim, so concurrent requests wait on one build) and are cloned by `Platform.Clone`. GC is a constant, not a ranking: keep every referenced template plus the newest three per (recipe, toolchain). That is the only eviction in `lease`.
- SysV semaphores after a SIGKILL: no cleanup code. PostgreSQL derives semaphore keys from the port and reclaims sets whose creator is dead at its next start (inferred from PostgreSQL's `sysv_sema.c` behaviour, to verify in U5). Since ports are sticky per lease, leaks are bounded by the band.

**Docker (`docker`): a `Kind` plus a `Driver`.**

- Objects: `container`, `compose` project, `image` (built by a lease), `volume`, and on macOS the `vm`.
- Marks: label `lease.mark=<id>.<gen>`, container name `lease-<id>-<step>`, compose project `lease-<id>`, image tag `lease/<id>/<name>`.
- Destroy: `docker rm -fv` (A: 63 `rm -f`, none with `-v`), `compose -p lease-<id> down -v --remove-orphans` followed by a label sweep, `rmi` only of images this lease built, and never `prune` or `rmi` of a base image.
- **macOS:** one shared VM, the Colima profile `lease` (never `default`), started with `--activate=false --save-config=false`, so `~/.docker/config.json`'s `currentContext` is never touched (F5). Its size comes from config (6 CPU, 16 GiB), and it is never resized on request. It is a lease owned by the built-in owner `machine:docker`, which is always dormant. Every running lease that uses Docker holds it with a `LeaseHolder`, so it runs while one is held, stops when the last holder sheds, and is never deleted (the image cache survives). A request with a size (`lease get docker cpu=8 mem=16`) gets a private profile `lease-<id>` of exactly that size, deleted with `colima delete --data -f`, and then the driver checks that its disk is gone (F6: 137 GB of leaked disks).
- **Linux:** native `dockerd` (OVH measured: 29.10, `edo` in the `docker` group, systemd cgroup driver). There is no VM. A size becomes `--cpus` and `--memory` on each container the lease creates, which the kernel enforces.
- `lease get docker` with no image returns `DOCKER_HOST` and `COMPOSE_PROJECT_NAME=lease-<id>`, so a raw `docker compose up` inside `lease run docker -- …` is owned by project label. A raw `docker run` is not owned (section 8).

### 5.2 Project recipes

**Where they run: nowhere. They are data.** The daemon reads `lease.toml` from the caller's checkout (the git top level of the CLI's cwd, working tree included, so an agent can edit a recipe and use it at once), lowers it into the same plan IR as the providers, and writes `plan.json` before anything starts. From then on the lease never reads the repo again (I7). A recipe can run repo code only through its own steps (`job`, `proc`, `launch`), which run marked and supervised. Teardown runs repo code only as the courtesy `stop` of a `launch` step, after which the core kills whatever still carries the mark.

**Format, major 1:**

```toml
lease = 1                                   # the contract major; required

[recipe.<name>]
summary = "one line for ls"
params.<p> = { default = …, choices = […], required = true }
needs.<alias> = { recipe = "<repo recipe | pg | docker>", with = { … }, if = "<param>:<value>[,<value>]" }
ports = ["web", "api"]                      # named claims from the band → LEASE_PORT_WEB
fixed_ports = { workos = { port = 5173, if = "mode:web,dev" } }   # machine-wide singleton claims
dirs = { state = "data", cache = "scratch" }                       # → LEASE_DIR_STATE
use = "pg"                                  # alternatively: this recipe is a configured provider kind
with = { … }                                #   …with these params

[[recipe.<name>.step]]                      # run in order; each waits for its ready
kind = "job" | "proc" | "launch"            # container/compose steps: kind = "container" | "compose"
name, argv, cwd, env, timeout, ready, stop_signal, skip_if       # job and proc
up, stop, out                                                    # launch

[recipe.<name>.env]                         # env for every step
[recipe.<name>.out]                         # ≤ 4 headline lines
```

**Templates** (closed set): `${port.<n>}`, `${dir.<n>}`, `${param.<p>}`, `${each:<p>:<fmt>}` (one argv word per list element), `${needs.<alias>.<KEY>}`, `${url:<db>}` (pg only), `${json:<pointer>}` (a launch step's stdout JSON), `${tool:<name>}` (resolved on `PATH` at freeze and frozen as an absolute path), `${lease.id}`, `${lease.tmp}`, `${lease.sock}`, `${checkout}`.

**What every step receives (the grant):** a child env built from nothing (`PATH`, `HOME`, `LANG`, `LC_ALL`, `USER`, `SHELL`, `TERM`, then the plan's), plus `LEASE_ID`, `LEASE_MARK`, `LEASE_PORT_<NAME>`, `LEASE_DIR_<NAME>`, `LEASE_SOCK`, `TMPDIR` and, on Linux, `LEASE_SLICE`. Agents' shell variables never leak in.

**Versioning.** `lease = N` is the major. Minor additions are additive: a newer minor adds optional keys, and an older core refuses a key it does not know with `upgrade:` rather than ignore it, because a recipe may depend on it. The core keeps a parser for every major it ever shipped, each lowering into the one plan IR. So a commit from a year ago with `lease = 1` still runs, and its frozen plan is never re-lowered. The plan IR is internal and versioned with the binary; `plan.json` carries the IR version, and the core reads every IR version still on disk (one upgrade function per bump, run at daemon start).

### 5.3 Owner sources

**Where they run: out of process, as long-lived children of the daemon, over stdio JSON-RPC.** A phase must come from a durable record that another system owns (T3's database, its CLI). Reading that system can hang, crash or change schema. Out of process, every such failure becomes `unknown`, which keeps leases (I3), and never blocks the reducer. The plug-in also owns its own polling or watching, so the core keeps zero idle wakeups.

**Protocol `lease-owner/1`** (MCP-style negotiation, B):

```
→ {"id":1,"method":"initialize","params":{"protocol":"lease-owner/1","scheme":"t3"}}
← {"id":1,"result":{"protocol":"lease-owner/1","scheme":"t3","watch":true}}
→ {"id":2,"method":"phase","params":{"owners":["t3:7f3c","t3:7f3c/a91c"]}}
← {"id":2,"result":[{"owner":"t3:7f3c","phase":"active","parent":null,"why":"thread open"},
                    {"owner":"t3:7f3c/a91c","phase":"ended","parent":"t3:7f3c","why":"helper finished"}]}
→ {"id":3,"method":"resolve","params":{"owner":"t3:7f3c/a91c","to":"root"}}
← {"id":3,"result":{"owner":"t3:7f3c"}}
← {"method":"changed","params":{"owners":["t3:7f3c"]}}          (a hint only; the core re-asks)
```

**Rules a source must follow:** `ended` is irreversible for that id (I4). Errors, timeouts and doubts answer `unknown`, never `ended`. `parent` is used only for rights (who may release) and for `--for root`. A tree (root settled, so its helpers are dormant) is folded into the effective phase by the source, so the core stays tree-agnostic (B). The core restarts a dead source with backoff; while it is down, its scheme reads `unknown`.

**Built-in sources (in the core, no process):**

| Scheme | Phase | Use |
|---|---|---|
| `proc:<pid>@<startUs>` | active while that exact process lives (kqueue `NOTE_EXIT` or a pidfd), then ended | Any non-T3 agent or script: `LEASE_OWNER=proc:$PPID@…`, which `lease owner-of-parent` prints |
| `call:<conn>` | active while the connection is open | The implicit owner of `lease run <recipe> -- cmd` when there is no `LEASE_OWNER` |
| `machine:<name>` | always dormant | Shared infrastructure that sheds when unheld but is never deleted: the macOS Docker VM |

**The T3 source (`lease-t3`, out of core):**

- Ids are `t3:<threadId>` for a thread's main agent and `t3:<threadId>/<agentId>` for a helper, with thread ids treated as opaque (C: six shapes).
- Phases come from T3's durable records, read from its state database or its CLI, cached as levels and refreshed when the WAL changes:
  - an open thread, paused on a usage limit or not, is active;
  - a settled thread is dormant;
  - an archived or deleted thread, or a settled one whose worktree T3 has removed, is ended;
  - a helper is active while its parent's `pendingBackgroundTasks` lists it, and ended once it leaves (C, measured);
  - a delegated task follows its own thread;
  - T3 down, or a schema the source doesn't know, is unknown.
- **The hook.** `lease-t3 hook` is a Claude PreToolUse hook on Bash. It rewrites the command to start with `export LEASE_OWNER=t3:<T3CODE_THREAD_ID>/<agent_id or main>;`, since the helper id exists only in hook input (C). It also runs the kill guard: for a `kill`, `pkill`, `killall` or `lsof … | xargs kill`, it resolves the target pids, asks `lease who`, and refuses only when a target belongs to a lease of another owner, naming that owner and `lease release`. Every other command passes untouched. This is the only place a harness name appears, and it is outside the core.
- **Cross-machine.** Each machine's source reads only its own T3. An OVH builder launched from a Mac thread has no parent on OVH (C, measured), so it is a root there.

---

## 6. The platform interface

### 6.1 The operations

```go
package platform

type Platform interface {
	// Processes
	Spawn(m core.Mark, s Spawn) (core.ProcHandle, error) // argv, cwd, env (mark included), log file; never a shell
	Members(h core.ProcHandle) ([]core.ProcStamp, error) // the step's whole tree
	Signal(h core.ProcHandle, sig Signal) error           // the whole tree, each member re-verified (I2)
	KillAll(h core.ProcHandle) error                       // the whole tree, no survivors
	Watch(h core.ProcHandle) <-chan Exit                   // exit or OOM; the tree is empty
	MarkOf(pid int) (core.Mark, core.ProcStamp, bool)      // for `why`, `who` and I6
	// Ports
	HoldPort(p uint16) (Held, error)                       // bind v4 and v6, no reuse flags; closed just before Spawn
	ListenerOwner(p uint16) (pid int, ok bool)
	// Files
	Clone(src, dst string) (CloneMode, error)              // "cow" or "copy", always reported
	// Recovery and context
	Adopt() ([]Found, error)                               // every live process carrying any lease mark, with its unit
	PeerPid(conn net.Conn) (int, error)                    // LOCAL_PEERPID / SO_PEERCRED, for `why` and audit lines
	Load() core.LoadStamp                                  // 1-min load ÷ cores, available memory
}
```

Twelve operations, implemented once per OS. Everything above them is shared code.

| Operation | macOS (Edo's MacBook: macOS 27, 12 cores, 96 GiB, APFS; C measured) | Linux (OVH: Ubuntu 26.04, kernel 7.0, systemd 259, cgroup v2, 24 CPUs, 31 GB; OVH measured) |
|---|---|---|
| `Spawn` | `fork`, `setsid`, `exec` from the daemon, with `LEASE_MARK` in the env; `(pid, p_starttime)` from `kinfo_proc` (`x/sys/unix`, no cgo, inferred) | `StartTransientUnit` over D-Bus: `lease-<id>-<step>.service` in `lease-<id>.slice` ⊂ `lease.slice`, with `KillMode=control-group`, plus `LEASE_MARK` in the env |
| `Members` | the process group ∪ every same-uid process whose `KERN_PROCARGS2` env carries the mark, each stamped (Playwright's Chrome leads its own group, A) | `cgroup.procs` of the unit ∪ mark carriers anywhere (`/proc/*/environ`): this catches a runtime that moved a child into its own scope |
| `KillAll` | SIGTERM to the re-verified members, a 2 s grace (per-step `stop_signal` first), then SIGKILL; repeated until no member is left | `cgroup.kill` on the unit (atomic, no pid reuse race; kernel ≥ 5.14), then the same re-verified signal path for any escaped mark carrier |
| `Watch` | kqueue `EVFILT_PROC NOTE_EXIT` on the leader, re-stamped after registering, plus a member rescan when the leader exits | inotify on `cgroup.events` (`populated 0`), and `memory.events` for `oom_kill` |
| `HoldPort` | identical code: the band 20000 to 29999 sits below both ephemeral ranges (Mac 49152 to 65535, OVH 32768 to 60999; both measured) | same |
| `ListenerOwner` | `proc_pidfdinfo` socket scan (what `lsof` does; inferred) | `/proc/net/tcp{,6}` inode → `/proc/*/fd` |
| `Clone` | `clonefile(2)`: `cow` | `FICLONE` when the filesystem supports it, else a copy: `copy` on OVH's ext4, where `cp --reflink=always` fails (OVH measured) |
| `Adopt` | registry pids re-stamped, plus a mark scan | `systemctl --user list-units 'lease-*'` plus the cgroup tree |
| Daemon supervisor | LaunchAgent, socket-activated | `lease.socket` + `lease.service`, `KillMode=process`, so a daemon restart never touches `lease.slice` |

### 6.2 What T3's systemd scopes force on Linux (C, code-read; OVH measured)

1. **No leased process may be forked by anything inside an agent's scope.** T3 runs each agent in `t3code-claude-*.scope` inside `app-t3code-agents.slice`. It stops the scope when the session ends and stops the whole slice when T3 starts, and a cgroup catches every `setsid`, `nohup` and double fork. So the CLI never forks the daemon (socket activation starts it), and the daemon starts every leased process through `StartTransientUnit`, outside T3's slices.
2. **`lease run`'s command stays in the agent's scope, on purpose.** It is call-scoped, so dying with the agent is right, and it stays under T3's memory cap and CPU weight.
3. **What leaving the agents slice costs.** On OVH the agents slice has `MemoryHigh` of about 25.2 GiB and `MemoryMax` of about 27.2 GiB (OVH measured). A process inside it is throttled at the high mark and, at the max, OOM-killed *within the slice*. A leased process sits in `lease.slice` with no limit, so agents plus leases together can now reach the machine-wide OOM killer. That is the protection lost: the slice ceiling on what agents start. The design adds **no cap logic** (Edo's decision). A cap would be one line of config that systemd enforces, `[linux] slice_properties = { MemoryMax = "8G" }`, written into `lease.slice`'s drop-in: no `lease` code reads memory. **The cheapest proof of need** costs nothing to collect, because memory accounting is always on: `lease doctor` prints `lease.slice`'s `memory.peak`, and the kernel log names every OOM kill. If a machine-wide OOM kill happens while `lease.slice`'s usage exceeds the headroom the agents slice leaves (RAM minus about 25 GiB, so about 6 GiB), lease's stacks caused or worsened it, and the line goes in. Context Edo should weigh: OVH already had 33 machine-wide OOM kills between 22 and 25 Nov, 19 of them `claude` processes, while stacks were already being moved into their own units outside the slice (OVH measured; C).
4. **Delegated controllers are `cpu`, `memory` and `pids`, not `io` or `cpuset`** (OVH measured). So any future slice property is limited to those; `IOWeight` would be silently ignored.
5. **CPU weight.** `app-t3code.slice` has `CPUWeight=10` (OVH measured). `lease.slice` at the default 100 outranks agents ten to one under contention. That is probably right, since servers that tests hit should not starve behind their own agents (inferred), but it is one config key, `CPUWeight`.
6. **A runtime that makes its own units escapes the lease's cgroup.** eve's practice host runs copies through `systemd-run --user --scope` (C, measured). The mark still identifies them (`Members` unions mark carriers), and the grant gives `LEASE_SLICE`, so eve's seam passes `--slice=$LEASE_SLICE` when it is set. That is one line, so `cgroup.kill` covers the copies too.

### 6.3 OVH facts as configuration, not forks

| Fact (OVH measured) | Config key and OVH value | What changes in the core |
|---|---|---|
| ext4, no reflink | none: `Clone` probes `FICLONE` once per filesystem and reports `copy` | nothing |
| `/tmp` is a 16 GB RAM tmpfs, wiped at reboot | `scratch_root = "~/.cache/lease"` (on disk); Mac default `/private/tmp/lease` | nothing |
| sockets | `sock_root = "$XDG_RUNTIME_DIR/lease"` (a tmpfs that linger keeps, and the right lifetime for sockets) | nothing |
| Docker without sudo, native | `[docker] mode = "native"`; Mac `mode = "colima"`, `vm = { cpu = 6, mem = "16G" }` | the docker driver picks its VM path by mode |
| PG17 only, apt | `[pg.toolchains."17"] bin = "/usr/lib/postgresql/17/bin"`, `ext = ["vector"]`; `"16"` → image | nothing |
| no Go | release binaries (linux/amd64, static) built by the lease repo's CI and installed by a T3 thread on the box | nothing |
| ephemeral 32768 to 60999 | `port_band = [20000, 29999]`, shared by both machines | nothing |

---

## 7. Worked examples

The files are in `recipes/`. "Content lines" excludes blank and comment lines (counted by `grep -cvE '^\s*(#|$)'`, measured). None of the four needs a core change: each uses only `job`, `proc`, `launch`, `use = "pg"`, `needs` and the closed template set above.

| Recipe | Lines (total / content) | Repo changes it needs | Core changes |
|---|---|---|---|
| eve (`sandbox`, `practice`, `test-db`) | 40 / 32 | The grant seam, about 20 lines (9.2) | 0 |
| gtm (`sandbox`, `gate`) | 23 / 18 | The grant seam, about 15 lines (9.2) | 0 |
| pronta (`db`, `dev`; Edo's Next.js + Postgres 17 + Playwright app in `~/dev/pronta`) | 28 / 22 | **None** | 0 |
| Rails 8 + Postgres + Redis + Sidekiq (public, conventions only) | 39 / 30 | **None** | 0 |

**eve.** `sandbox` is a `launch` of `pnpm -s sandbox up <profile flags> --instance 1 --json` with `XDG_STATE_HOME` set to the lease's own data dir. Every lease gets its own eve home, so instance numbers stop mattering: every lease is instance 1 in its own home. The private practice host at the caller's commit (`practice`) falls out of the same mechanism, and so does running five sandboxes in one checkout. eve's seed store is machine-shared for non-default homes (v1, read in `seedCache.ts` `seedStoreFor`), so a new home still hits the seed cache (11 to 13 s, not 35 to 45 s). The courtesy `stop` runs eve's own `stop`, which writes eve's stop marker, so the next `up` resumes (43 s) instead of rebuilding (97 s; A F11). `test-db` is eve CI's `pgvector/pgvector:pg16` database, with CI's user, password and database names. Its `out` names the variables CI sets (read in `ci.yml`). Mirroring every staged database step of every CI job stays out: the variables are exact, and the per-stage steps are the test scripts' own business (section 12). Two details are guesses for the seam PR to confirm: `practice`'s port names, and the `doorUrl` key in `practice up --json`. Every lease uses instance 1 inside its own home, so verbs run through `lease exec` pass `--instance 1`. The seam could make that the default when `LEASE_ID` is set.

**gtm.** `sandbox` launches gtm's CLI. `fixed_ports.workos` claims 5173 for the `web` and `dev` modes, so a second `web` lease is refused with its holder named instead of colliding (v1 example 2). `gate` is the throwaway LinkedIn database `pnpm verify` asserts, on Postgres 18 as gtm CI runs (`postgres:18-alpine`, read in `ci.yml`). The JSON keys `web_url` (read in gtm's help text) and `api_url` (guess) are the seam PR's to confirm.

**pronta** (read: `scripts/db.sh` hard-codes port 54329 and a `.pgdata` in the checkout; the e2e suite uses port 3140 and `os.tmpdir()/pronta-e2e-storage`). With lease, `db` is Postgres 17 with its three databases, and `dev` is migrations, then `next dev` on a granted port. The e2e suite needs no recipe: `lease run db --ports e2e -- env E2E_PORT=$LEASE_PORT_E2E pnpm e2e`. `E2E_PORT` and `E2E_DATABASE_URL` are already overridable (read in `e2e/support/env.ts`), the `pronta_e2e` URL comes from `db`'s env, and `os.tmpdir()` becomes the run's private `TMPDIR`. Two agents running pronta's e2e at once stop sharing a port, a database and a storage folder, with zero pronta changes.

**Rails.** Redis needs no provider: it is a `proc` with a granted port and a data dir. `${tool:redis-server}` freezes the absolute path of the binary found on `PATH`. Rails and Sidekiq read `DATABASE_URL` and `REDIS_URL` by documented convention, and `/up` is Rails' default health route since 7.1 (documented, not read here). A Django + Celery stack would be the same shape: `proc` steps for `runserver ${port.web}` and `celery worker`, plus a Redis or RabbitMQ `proc`.

---

## 8. Mapping to evidence

Every IN failure class in lane A, and the mechanism that prevents it.

| Class (A) | Mechanism | Residue |
|---|---|---|
| F1 kills of another's processes | I2 and I8 (`lease` itself never kills by pattern or port). The kill guard in `lease-t3 hook` refuses raw kills whose targets carry another owner's mark. `lease release` and `why` replace the forensic `ps`/`lsof` hunts. | Processes that no lease started (Edo's review stack under its own launchd job, anything an agent ran by hand) are unprotected, as today. |
| F2 lifetime tied to shell, harness or T3 | Leased processes are daemon children (macOS) or units in `lease.slice` (Linux), never in the agent's tree or scope, so a T3 restart, an account switch or a Bash time limit cannot reach them. Public links are just a `proc`. | `lease run` commands still die with the caller, by design. |
| F3 orphans and leaks | Owner phases plus I10: a settle sheds, and an archive or worktree removal deletes, with zero agent calls. The Postgres provider stops what it started. | A lease whose owner is a never-archived scratch thread stays dormant: its data stays (11, Q2). |
| F4 port collisions, wrong server | Granted ports from a band outside both ephemeral ranges, held until spawn (I5), and I6 at ready. eve's and gtm's seams take granted ports instead of `listen(0)`. | Tools that hard-code a port and ignore the grant collide as before. The recipe is the fix, and the fixed-port claim refuses rather than collides. |
| F5 shared Docker VM stops, context switches, resizes | macOS: profile `lease`, `--activate=false`, sized by config only, held by its users, shed when unheld. Sizes go to private VMs. Linux: no VM. | Edo's own `colima` profile stays his. |
| F6 VM and container leaks | Driver `Destroy`: `delete --data` with a disk check, `rm -fv`, `compose down -v`, labelled images only. | **A raw `docker run` with no label is not owned** (no socket proxy: A ruled it out). Inside `lease run docker`, compose projects are owned by project label. |
| F7 wrong Postgres version or setup | `major` is required and the toolchain comes by absolute path from config. Extensions are checked at freeze. The socket goes in the short socket dir. `max_connections` is a parameter. CI's own image is used when no native toolchain matches (PG16 with vector). | Per-stage CI database steps are not mirrored (section 12). |
| F8 app stacks: identity and isolation | One state home per lease, so instance numbers and hand-made `XDG_STATE_HOME`s go away. A `PeerHolder` lets another owner use a stack it does not own. | Edo's review stack stays outside `lease` (Q3). |
| F9 overload | The quiet grant (4.5) and a load stamp on every result. | No admission and no queues, by evidence (A). |
| F9m runaway memory | **Not prevented.** Below A's bar, and Edo ruled out cap logic. On Linux, the slice line in 6.2 is the one-line answer if the proof fires. | As stated. |
| F10 disk leaks (scratch, state homes) | Per-lease and per-run `TMPDIR`, deleted at shed or at exit. Data dirs are deleted with the lease. Templates: newest three per family. | Tool caches and `timeline-proof` are out of scope (A). |
| F11 slow cold starts | Shed keeps data and ports (I12). A launch step's courtesy `stop` lets the runtime resume. | When a shed happens after the checkout is gone, the courtesy stop cannot run, and eve's next `up` rebuilds. Rare: T3 removes a worktree a day after settle, by which time the grade is usually delete. |
| F12 cleanup hit something in use | Holders (`LeaseHolder`, `CallHolder`, `PeerHolder`) and I3. | Playwright's browser GC is a setting (`PLAYWRIGHT_SKIP_BROWSER_GC=1`), not `lease` (A). |

---

## 9. Migration

### 9.1 From today to the end state

| Today | End state |
|---|---|
| eve's sandbox CLI with its own instance numbers, T3 owner readers (`owner.ts`, `--mine`, `--instance auto`), `inventory`, `strayInstalls`, `checkoutDrift`, `resume`, `startSlots`, `memory` | eve's CLI unchanged as a runtime, plus a grant seam. Its agent-only owner guards are deleted once lease is the only path agents use. `memory.ts` and `startSlots.ts` stay, because teammates' machines and the fixer run eve without lease (D). |
| gtm's sandbox CLI, one sandbox per checkout | gtm's CLI plus a seam: a granted root and ports. Any number of sandboxes per checkout, as `lease` gives each its own root. |
| The logbook's environments, `$L proc start`, its kill guard and release hooks | The logbook calls `lease get <recipe>` and `lease exec`. Its kill guard, release hooks and environment registry are deleted. |
| Hand-made Postgres clusters, containers, Colima profiles, state homes | Nothing is adopted silently. `lease doctor --inventory` lists them, read only. Edo says what goes. |
| amoreg-check's demo | A recipe in amoreg-check (fixed ports 3000, 5173 and 55439 as `fixed_ports`). |

### 9.2 What changes in eve and gtm, and why production and the fixer stay identical

**The eve seam, about 20 lines (guess), inert without `LEASE_*`:**

1. `allocatePorts` takes `LEASE_PORT_<NAME>` when it is set, and its current probe otherwise (about 8 lines).
2. `env.ts` adds the prefix `LEASE_` to `PARENT_PREFIXES` (1 line), so `LEASE_MARK` reaches every service, with the `ISOLATION_VERSION` comment amended, since the variables carry no app meaning.
3. The practice host's `systemd-run` adds `--slice=$LEASE_SLICE` when it is set (about 3 lines).
4. `up --json` already prints `webUrl` and `serverUrl` (read in `cli.ts` `summary`), so no change there.

**The gtm seam, about 15 lines (guess):** `sandboxRoot` honours `LEASE_DIR_ROOT` for the sandbox root only, while the seed cache stays at its shared default (it is a sibling of the root today, read in `seed-cache.ts`, so a moved root must not move it). Ports come from `LEASE_PORT_*` when set. `LEASE_` joins the env passthrough.

**Production:**

- Railway, the Academy and the academy-dev droplet never set `LEASE_*`, and they run eve at a pinned `EVE_SHA`. Every seam change is inert without the variables, and it reaches production only through a pin bump, which runs lane D's local parity harness first.
- The fixer is unpinned (D), so the eve seam PR must pass `bench.sh` on a locally built fixer box at base and at candidate before it merges. The proof is a test that a child's env and the chosen ports are byte-identical when no `LEASE_*` is set.
- `lease` never runs on Railway or the fixer, and eve's sandbox never requires it.

### 9.3 Order of units

Each unit is one PR in the lease repo unless a repo is named. Nothing is refused before its replacement exists.

| Unit | Content | Check that ends it |
|---|---|---|
| U1 | Core types, reducer, recipe parser (major 1) and plan IR, built-in owner sources, the DST harness with a fake world | 10,000 seeds with faults green; every invariant in section 3 asserted; I10 and I11 at quiescence |
| U2 | Platform darwin and linux, the daemon (socket activation, storage, adopt), `run`, `ls`, `why`, `logs` | A real-OS crash suite: SIGKILL the daemon mid-start 50 times and every leased process survives and is adopted; `run`'s `TMPDIR` is gone after exit, error or SIGKILL of the CLI. On OVH (a T3 thread there): a leased process survives the starting agent's scope stop and a T3 restart. |
| U3 | `get`, `exec`, `restart`, `release`, ports, probes, the `job`, `proc` and `launch` steps; the pronta and Rails recipes as fixtures | pronta's `dev` and e2e (`lease run db --ports e2e`) twice in parallel on the Mac with zero pronta changes; the Rails fixture app up and down with no marked object left |
| U4 | `lease-t3` (its own repo): `serve` and `hook` with the kill guard | Phase answers on 10 known threads (open, paused on a usage limit, settled, archived, helper running and ended, delegated task), each checked against T3's UI; hook p50 ≤ 5 ms; the kill guard refuses a `pkill -f vite` that would hit another thread's lease and allows one that hits only the caller's |
| U5 | The pg provider and templates | `select version()` and `pg_extension` exact for 16 with vector (container), 17 and 18 (native) on the Mac, and 17 native plus 16 container on OVH; clone timings on APFS (`cow`) and ext4 (`copy`); eve's plugins suite with CI's test count through `lease get test-db` |
| U6 | The docker provider | `~/.docker/config.json` byte-identical across 20 VM starts; a private VM's delete leaves no disk; a compose project in `lease run docker` cleaned by label; on OVH, `--memory` enforced as seen in the container's `memory.max` |
| U7 (eve PR) | The eve seam (9.2) | eve's suite; the byte-identical test without `LEASE_*`; `bench.sh` at base and candidate on a local fixer box |
| U8 (eve and gtm PRs) | Their `lease.toml` files and the gtm seam | Five eve sandboxes and five gtm sandboxes side by side in one checkout; a settle sheds through eve's `stop` and the next `get` resumes in about 43 s; the second `mode=web` gtm lease is refused naming the first |
| U9 | Quiet | The 25 Nov quiet-hold scenario replayed: a bench under `--quiet` starts only after in-flight runs end, and runs started during it wait |
| U10 (logbook, verify-eve) | The logbook's environments and procs on lease; verify-eve's `repro.mjs` gets its two sandboxes through `lease get` when `lease` is on `PATH` and keeps `--instance N` otherwise | The logbook's tests; v1's `release.log` replay (1,542 decisions), with each changed verdict reasoned; verify-eve once through lease and once without `lease` on `PATH` |
| U11 (eve, gtm) | Delete the agent-only owner readers: `owner.ts`'s T3 derivation, `--mine`, the thread logic in `--instance auto`, `inventory`, `strayInstalls`, `checkoutDrift`, `resume` | Both suites; `bench.sh`; a grep finds no reader of T3 env in either sandbox |
| Day one | `lease doctor --inventory`: a read-only report of hand-made clusters, containers, Colima profiles and state homes | Edo's explicit go on each line before anything is removed |

---

## 10. Size

**Core estimate (guess, Go, without tests):**

| Package | Lines |
|---|---|
| `core`: types, reducer, grades, claims, quiet | 1,100 |
| `recipe`: parser for major 1, templates, lowering, freeze | 700 |
| `daemon`: socket, connections, effect workers, storage, adopt | 800 |
| `cli`: verbs, output grammar | 450 |
| `platform/darwin` | 550 |
| `platform/linux` (D-Bus transient units, cgroups, pidfd) | 500 |
| `owners`: protocol client, `proc:`, `call:`, `machine:` | 300 |
| `probe` | 200 |
| **Core total** | **≈ 4,600** |
| `provider/pg` | 350 |
| `provider/docker` (Colima and native) | 650 |
| `lease-t3` (separate repo: serve, hook, kill guard) | 600 |
| DST harness and fake world | 1,800 |

**Concepts an implementer must hold (14):** lease, owner (opaque id plus phase), holder (3 kinds), grade (3), observed state (6), object (mark plus handle), claim, dir class (2), plan with steps (5 kinds), probe (5 kinds), grant, owner source, provider (kind plus driver), quiet grant. **An agent must hold 4:** `get`, `run`, `exec`, and "never release, never write a port".

**Against v1** (counted from v1 §0 to §8 headings and types; approximate):

| | v1 | candidate 3 |
|---|---|---|
| Runtime | Node daemon and CLI, a Swift helper, a hook dispatcher | One Go binary, plus `lease-t3` |
| Verbs | 9 plus 6 internal | 8 plus 3 internal |
| Owner and holder kinds | 4 owners (T3 threads, Claude sessions, a human, the system), 3 holders, pins, `--for root` clones | 1 opaque owner, 3 holders, 3 built-in schemes |
| Grades | keep, stop, shed, delete | run, shed, delete |
| Recipe mechanisms | TS plan generators, `node <script> plan` jobs, runtime manifests with verb maps and homes | One TOML format, plus compiled providers |
| Storage | data, cache, scratch, durable; content-keyed caches; a disk floor; physical accounting; reclaim | data, scratch; Postgres templates only |
| Admission | start, heavy and quiet slots, FIFO queues, memory-demand stops, per-process caps | quiet only |
| Kinds | pg, docker, vm, eve, gtm, practice host, dev, browser, link, scratch, view, cache, slot, check-demo | pg, docker (and every repo recipe) |
| Extra parts | router, Docker socket proxy, durable inbox, `pending` lists, a 14-row `decide` table | none |
| Size | not stated; its parts suggest well above 10 kLOC of TS plus 300 lines of Swift (guess) | ≈ 4,600 core plus 1,000 provider lines |

---

## 11. Risks and open questions

**Only Edo can answer these.** Each has my default.

- **Q1. A memory ceiling on OVH's `lease.slice`.** Default: off, as Edo ruled. The one-line property and the proof rule are in 6.2. The OOM history (33 machine-wide kills in three days, 19 of them `claude`) suggests the proof will fire.
- **Q2. Dormant leases of threads that are never archived** (scratch and main-checkout threads keep no worktree for T3 to remove). Their data stays, about 3 GB per eve sandbox (D, measured for RSS; disk is a guess). Default: accept it, since there has been no host `ENOSPC` (A) and `lease ls --all` shows them. The alternative is that the T3 source reports "settled for more than N days" as ended, which puts a clock in a plug-in, not in the core.
- **Q3. Edo's review stack** (instance 0, its own launchd heal job) stays outside `lease`, so the kill guard cannot protect it. Default: leave it as is. If agents kill it again, make it a lease owned by Edo's review thread.
- **Q4. Helper identity outside Claude.** Only the Claude hook knows a helper's id. A Codex thread gets thread-level ownership: its helpers' leases live until the thread settles. Default: accept.

**Risks:**

- **R1. eve's per-lease home misses a cache other than the seed store** (eve's web transform cache is per home, per v1's reading of `state.ts`). Cost unknown. U8 measures the first `up` in a fresh home. If it is slow, the seam points that cache at the default home, as eve already does for seeds.
- **R2. A pid reused between re-verification and signal on macOS.** The window is microseconds and the mark check narrows it further. Linux has no such window (`cgroup.kill`).
- **R3. The T3 source reading T3's private database.** A schema change answers `unknown`, which keeps everything and fails safe, but leaks until the source is updated. `lease doctor` reports a source answering `unknown` for more than an hour.
- **R4. Raw `docker run` stays unowned** (F6 residue). If it recurs above A's bar, a per-lease socket proxy can be added as a driver detail without changing any contract.
- **R5. The courtesy `stop` of a `launch` step hangs.** It is bounded by the step's timeout, after which the core kills by mark. The cost is a rebuild on the next `up` (F11), never a leak.
- **R6. A CLI-forked daemon by mistake on Linux** would die with the agent. `lease` never forks it: the socket unit is the only way the daemon starts, and `lease doctor` fails when the daemon's cgroup is not `lease.service`.

---

## 12. Rationale: alternatives considered and rejected

| Alternative | Why rejected |
|---|---|
| **A journal plus snapshot (B)** | Every decision touches one lease, so one rename-atomic file per lease gives the same atomicity with no fold, no compaction and no torn multi-record cases. The cross-lease facts (port claims, holder edges) are rebuilt from those files. B's own argument, "one record is one atomic decision", holds just as well when the record is the lease file. |
| **Wrapping each runtime with a verb-mapping manifest (v1)** | v1's manifest maps grades to verbs, picks instance numbers, adopts eve's pids, handles a legacy mode and needs eve to print a versioned machine schema. A grant plus a `launch` step plus `exec` covers the same ground. Per-lease state homes remove instance numbers, `--name` and the private-practice-host special case at once. The seam is about 35 lines across eve and gtm, against v1's machine interface. |
| **Out-of-process providers (Terraform, go-plugin)** | Only two, one author, and both destroy things. In process, the identity check sits where the deletion happens. Out-of-process stays right for owner sources, which read systems the core does not control. |
| **Postgres as a TOML recipe shipped with the core (B)** | Its engine choice (a native toolchain, or CI's image when none matches) and its toolchain checks are logic, not data. A `Lower` function of about 250 lines is clearer than conditionals in TOML. Repo recipes stay pure data. |
| **Mirroring each CI job's staged database steps with a parity check (v1 D42)** | A large surface (stages, per-stage variables, a CI checker script in each repo) for exactness the test scripts already own. `lease` guarantees what it can guarantee exactly: the image or major, the extensions, the user, password and database names, and every variable the job sets. Revisit if silent skips persist (F7, 18 transcripts). |
| **Per-process memory ceilings and a polling killer on macOS** | Below A's bar (two days of runaway memory) and against Edo's decision. On Linux, the kernel already offers a zero-code ceiling (6.2). |
| **Pins and `hold --for edo`** | Agents only. A lease that must outlive its creator is `--for root`, and the root thread's settle is the correct end of its life. |
| **Start and heavy queues, memory admission** | No measured benefit and a measured cost (A: a text cap of 3 cost a 46-minute wait). Quiet plus a load stamp covers what was measured. |
| **The hook inside the core (v1 `lease-sys hook`)** | A hook is harness-specific (Claude's PreToolUse). It belongs to the plug-in that knows the harness, so the core reads only `LEASE_OWNER`. |
| **A daemonless design (flock files plus systemd only)** | On macOS a leased process needs a parent outside every agent's tree, and owner sources need one long-lived reader. A socket-activated daemon costs nothing when idle. |
| **`lease run` spawned by the daemon** | It would escape the agent's scope, its memory cap and its stdin, and outlive a caller that is gone. A call is the caller's, so it runs where the caller is. |
| **Treating a T3 turn end, `CLAUDE_PID` or a heartbeat as liveness** | All three lie for paused or recycled agents (C). Only durable thread records are phases. |
| **A Docker socket proxy (v1 U13)** | A ruled it out on evidence: the leaks are of containers `lease` creates and labels itself. It is kept as R4's escape hatch. |
