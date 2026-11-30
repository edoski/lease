# `lease`, candidate 1: the lease is a directory, and everything carrying its path is the lease's

Goal: the long-term ideal architecture for `lease`, a machine-level, project-agnostic tool through which agents, and only agents, request, use and release reserved computation on Edo's MacBook and his Linux OVH box.

Labels: **measured** (I read or ran it this session, or a lane measured it and I cite the lane), **inferred** (reasoned from measured facts), **guess** (a number or judgment nobody has measured). Lane reports are `lane-A` to `lane-D`; OVH facts are `ovh-facts.md` (measured 30 Nov). The four example recipes are real files next to this one, in `recipes/`, parsed with Python's `tomllib` (measured: all four parse).

The smallest design that meets the goal, in one sentence: **one Go daemon owns a directory, a containment unit and some ports per lease, decides teardown only from owner phases reported by plug-ins, and runs each repo's own commands from a frozen data recipe, so eve and gtm need zero code changes.**

---

## 1. The shape on one page

```
 agent's Bash call (inside T3's agent scope on Linux, a child of claude on the Mac)
   │  lease up sandbox --pg --api          lease run sandbox -- pnpm test
   ▼
 ┌──────────────┐   unix socket, one JSON line each way (≈6 µs, lane B measured)
 │ lease (CLI)  │──────────────────────────────────────────────┐
 └──────────────┘   reads lease.toml at the caller's checkout,  │
                    builds the owner URI from env, freezes      ▼
                    the plan                         ┌────────────────────────────────┐
                                                     │ leased (same Go binary)        │
   owner sources (out of process,                    │  pure reducer + journal        │
   long-lived, stdio JSON-RPC)                       │  effects executor              │
 ┌──────────────────┐   phase(owners) / changed      │  ┌──────────┐ ┌─────────────┐  │
 │ lease-t3 owner   │◄──────────────────────────────►│  │providers │ │ platform    │  │
 └──────────────────┘                                │  │ pg docker│ │ darwin|linux│  │
   built in: pid:, call:, system:                    │  └──────────┘ └─────────────┘  │
                                                     └───────────┬────────────────────┘
                                                                 │ spawns, marks, kills
   macOS: LaunchAgent, socket-activated                          ▼
   Linux: lease.socket + lease.service (user manager)   per lease:
                                                        ~/.lease/<id>/        dir, TMPDIR, state homes
                                                        units                  Linux: lease-<id>-<step>.scope in lease.slice
                                                                               macOS: own session, child of leased
                                                        ports                  from the band 20000-32767, or a fixed claim
                                                        external objects       Docker label lease.id=<id>, Colima profile lease-<id>
```

**Components and where they run.**

| Component | What it is | Runs where | Why there |
|---|---|---|---|
| `lease` CLI | The only agent surface: 6 verbs | In the agent's Bash call | Reads the caller's checkout and env; must start in ~4 ms (Go, lane B measured 3.6 ms) |
| `leased` | Single writer: reducer, journal, effects, port holder, quiet grant | macOS user LaunchAgent; Linux systemd user service with linger (OVH has `Linger=yes`, measured) | Leased processes must be children of something T3 cannot stop (lane C, code) |
| Providers `pg`, `docker` | Go packages compiled into the binary; each expands a request into core steps and reaps its external objects by mark | In `leased` | Destruction must stay in the core's verified-identity path; only 2 providers pass lane A's bar |
| Recipes | `lease.toml` in each repo: data, frozen into the lease at start | Nowhere: parsed by the CLI; its commands run as leased processes | Old commits keep working, teardown never re-reads the repo |
| Owner sources | Out-of-process phase oracles; `lease-t3` is the first | Child processes of `leased`, restarted on exit | The platform's code, release cadence and schema stay out of the core; a crashed source means `unknown`, which keeps everything |
| Platform | ~11 OS operations, one file set per OS | In `leased` | Everything above it is the same pure code on both machines |

**What the core knows:** leases, owners as opaque URIs, four phases, four resource kinds (unit, port, dir, external object), steps (service or task), probes, one quiet grant. Nothing about T3, Claude, eve, gtm, Amoreg, Postgres flags or Docker flags.

**The three ideas that make it small.**

1. **The mark is the lease's directory path.** Every leased process gets `TMPDIR=~/.lease/<id>/tmp` and `LEASE_DIR=~/.lease/<id>`. On macOS a process belongs to lease *L* if any variable of its initial environment starts with *L*'s directory (read with `KERN_PROCARGS2`). eve's services already inherit `TMPDIR` (eve's `PARENT_KEYS` allowlist is `PATH, TMPDIR, LANG, TERM, USER, LOGNAME, SHELL`, measured), and eve's practice copies set `TMPDIR` to a folder under `XDG_STATE_HOME` (measured, `practice/copy.ts`), which the recipe points into the lease's directory. So no repo has to forward a nonce. On Linux the systemd scope is the primary mark, and the same path scan catches the processes eve moves into its own scopes (`systemd-run --user --scope` for practice copies, lane C measured).
2. **Containment replaces pid adoption.** A repo's `up` command is a *task* that starts daemons and exits (eve, gtm, `pg_ctl`). Everything it leaves behind stays in the lease's unit, so `lease` never needs eve or gtm to report pids, speak a machine interface, or have a legacy mode. v1 needed all three (its U11, U12 and legacy mode).
3. **Isolation by state home, not by instance number.** eve and gtm both derive all their state from `XDG_STATE_HOME` (eve `state.ts`, gtm `sandbox.ts` line 91, both measured). A lease gives each sandbox its own state home inside its directory. Instance numbers, per-checkout singletons and cross-agent locks disappear for agents, and both runtimes stay byte-identical for production, the fixer and teammates.

---

## 2. Core data model (Go)

Named before any logic. Branded types have one constructor each; the reducer only ever sees parsed values.

```go
package core

// ---------- identity ----------

type LeaseID string   // 6 base32 chars; only ids.New() makes one (checked unique against the table)
type Name string      // [a-z][a-z0-9-]{0,23}; only ParseName() makes one
type OwnerURI string  // "<scheme>:<opaque>"; only ParseOwner() makes one; the core never parses <opaque>
type CallID uint64    // one CLI connection; dies with the socket
type Seq uint64       // journal sequence number; the reducer's only clock

type Phase uint8
const (
	Active Phase = iota + 1 // in use: keep running
	Dormant                 // finished for now: shed (stop processes, keep data)
	Ended                   // gone for good, irreversible for this URI: delete
	Unknown                 // no answer: treated exactly as Active
)

// ---------- what keeps a lease alive ----------

// Exactly one owner, by construction: it is a field, not a member of a set.
type OwnerRef struct {
	URI OwnerURI
	Cap Phase // Active normally; Dormant after `lease down`; Ended after `lease down --delete`.
	          // The effective phase is min(source phase, Cap) in the order Active > Dormant > Ended.
}

type HoldTarget interface{ isHold() }      // sealed
type HoldByOwner struct{ URI OwnerURI }    // another owner's `lease up <id>`: use and restart, never delete
type HoldByCall struct{ Call CallID }      // a running `lease run <id> -- …`
type HoldByLease struct{ ID LeaseID }      // a lease whose containers need the shared VM lease

type HoldKey string // canonical form of a HoldTarget

// ---------- the lease ----------

type Lease struct {
	ID    LeaseID
	Name  Name               // unique among live leases of Owner.URI
	Owner OwnerRef
	Holds map[HoldKey]HoldTarget
	Plan  FrozenPlan         // immutable after creation; --replace makes a new lease
	State LeaseState         // sealed sum below
	Res   Resources          // what exists in the world, by verified identity
	Epoch uint64             // bumped on every ref change and every use; destructive effects are conditional on it
}

// LeaseState: a sealed interface, so each state carries only the fields that make sense in it.
type LeaseState interface{ isState() }
type Admitting struct{ Behind CallID }                     // waiting while another owner holds quiet
type Starting  struct{ Step int; Since Seq }               // steps run in order; Step indexes Plan.Steps
type Ready     struct{ At Seq; Load LoadStamp }
type Degraded  struct{ Lost StepName; Exit ExitInfo }      // a service unit emptied by itself; never auto-restarted
type Stopping  struct{ To Grade; Stage TeardownStage }     // hook first, then the core's floor
type Shed      struct{ By Cause }                          // no processes; dirs, ports, names kept
type Failed    struct{ Step StepName; Exit ExitInfo }      // units killed, dirs and logs kept
type Deleting  struct{ By Cause; Left []ResourceKey }      // reaping; a deleted lease leaves the table, a tombstone stays in the journal

type Grade uint8
const ( Keep Grade = iota; ShedGrade; DeleteGrade )

type TeardownStage uint8
const ( RunningHook TeardownStage = iota; KillingUnits; ReapingExternal; RemovingDir )

// ---------- resources: four kinds, each destroyable only by its own verified identity ----------

type Resources struct {
	Units []Unit
	Ports map[PortName]Port
	Dirs  map[DirName]LeasePath
	Ext   []ExtObject
}

type Unit struct {
	Step  StepName
	Mode  StepMode          // Service or Task
	H     platform.Handle   // identity, see §6
	State UnitState         // Spawning | Running | Exited{Code} | Gone
}

type Port uint16            // only ports.Take() (band) or ports.Claim(fixed) returns one
type LeasePath struct{ p string }   // only layout.Dir(id).Join(name): always under ~/.lease/<id>/
type SocketDir struct{ p string }   // only layout.Sockets(id, tail): refuses when dir + tail > sun_path - 1
type ExtObject struct {
	Provider ProviderID     // "docker"
	Kind     string         // "container" | "volume" | "network" | "compose" | "vm"
	Ref      string         // provider's id (container id, profile name)
	Mark     LeaseID        // written on the object at creation: label lease.id, or profile name lease-<id>
}

// ---------- the frozen plan ----------

type FrozenPlan struct {
	Source   PlanSource      // {Checkout AbsPath, Commit string, Recipe RecipeRef{Path, Stack, Major, Hash}} or {Provider, ParamsHash}
	Scope    Scope           // Owner (default) or Call (`scope = "call"`: lives for one `lease run`)
	Args     []string        // the pass-through flags, part of the identity
	Ports    []PortSpec      // {Name, Fixed *uint16}
	Dirs     []DirSpec       // {Name, Keep bool, SocketTail int}; Links []LinkSpec{At RelPath, To AbsPath}
	Uses     []UseSpec       // {Name, Provider, Params}: expanded by the provider at freeze time into Steps/Dirs/Ports/Ext
	Steps    []Step          // in order; each waits for the previous one's readiness
	Env      []EnvTpl        // resolved once ports, dirs and captures exist
	Print    []PrintTpl      // the KEY=VALUE lines `up` prints
	OnStop   *Hook           // optional repo command run before the floor at shed
	OnDelete *Hook           // optional repo command run before the floor at delete
}

type Step struct {
	Name     StepName
	Mode     StepMode        // Service: must stay up; Task: must exit 0, may leave processes behind
	Argv     []Tpl
	Cwd      RelPath         // relative to Source.Checkout
	Ready    *Probe          // http | tcp | log | pg  (services only)
	Capture  Capture         // None | StdoutJSON | File(path): exposes ${out.<step>.<path>}
	Deadline Seconds         // default 120 s for services, 600 s for tasks
	Stop     StopSpec        // signal and grace; default TERM, 5 s, then KILL
}
```

**Illegal states that cannot be written down.** A lease with no owner or two owners (a field, not a set). A `Ready` lease without a readiness time. A deletion target outside the lease directory (`LeasePath` has one constructor). A socket path over the limit (`SocketDir` has one constructor). A port outside the band that is not a declared fixed claim. A teardown that re-reads the repo (`FrozenPlan` is immutable, and hooks are frozen argv). A pid without its start time (`platform.Handle` holds `PidStamp{Pid, StartMicros}` only).

**The owner as the core sees it.** An opaque URI and its phase. Built-in schemes: `pid:<pid>@<startµs>` (ended when that exact process exits; kqueue `NOTE_EXIT` or pidfd), `call:<CallID>` (ended when the CLI's socket closes), `system:<name>` (always Dormant: lives while held, never deleted; used for the shared Docker VM and Postgres templates). Every other scheme comes from an owner source (§5.3).

**The release rule, in full.**

```go
// want is the most alive phase among the owner (capped) and every hold. Unknown counts as Active.
func Want(l Lease, phase func(OwnerURI) Phase, call func(CallID) bool, lease func(LeaseID) Phase) Grade {
	best := Ended
	consider := func(p Phase) { if p == Unknown { p = Active }; if p < best { best = p } } // Active < Dormant < Ended
	consider(minPhase(phase(l.Owner.URI), l.Owner.Cap))
	for _, h := range l.Holds { consider(phaseOfHold(h, phase, call, lease)) }
	switch best { case Active: return Keep; case Dormant: return ShedGrade; default: return DeleteGrade }
}
```

A held lease's phase as a hold target: Active while Ready or Starting, Dormant while Shed, Ended once deleted. The reducer acts only *downward*: Keep never restarts a shed lease; only an agent's `lease up` or `lease run` does.

**The state machine.**

| From | Event | To | Effects |
|---|---|---|---|
| (none) | `up` accepted, quiet held by another owner | Admitting | none |
| (none), Admitting, Shed, Failed | `up` (or quiet released) | Starting{0} | take ports (held sockets), make dirs (clone templates), spawn step 0 |
| Starting{i} | step i ready (service probe passed and listener is a member; task exited 0) | Starting{i+1} or Ready | spawn next step; resolve `${out.*}` |
| Starting{i} | task exit ≠ 0, probe deadline, service unit emptied | Failed | kill all units; keep dirs and logs |
| Ready | a service unit emptied by itself | Degraded | journal the exit; nothing restarts it |
| Ready, Degraded, Starting | Want = Shed (fresh facts, epoch unchanged) | Stopping{Shed, RunningHook} | run OnStop (bounded 60 s) inside a unit of the lease |
| any but Deleting | Want = Delete (fresh facts, epoch unchanged) | Stopping{Delete, RunningHook} | run OnDelete (bounded 120 s) |
| Stopping | hook done, failed, timed out, or its checkout is gone | Stopping{_, KillingUnits} | kill every unit and every path-mark carrier |
| Stopping{Shed} | no member left | Shed | delete `tmp/`; keep dirs, ports, name |
| Stopping{Delete} | no member left | Deleting | provider `Reap(mark)`; then remove `~/.lease/<id>`; release ports and name |
| Deleting | reaped and removed | (gone) | tombstone |
| Shed, Failed | `up` by owner or holder | Starting{0} | resume on the same ports and dirs |

**The journal.** One append-only file of JSON lines, one record per reducer decision, plus a snapshot every 1,000 records. The in-memory table is a fold over it; the CLI's read-only verbs read the snapshot when the daemon is down. Records that precede a destructive effect are fsynced; others are not, because every object carries its mark from birth and can be read back from the world (lane B's argument, kept).

---

## 3. Invariants

Each says what must hold, how the design guarantees it, and how the deterministic simulation (DST) checks it. The DST runs the real reducer `Step(State, Input) → (State, []Effect)` against a fake world (processes with pids and start times, listeners, files, Docker objects, owner sources), driven by a seed. It injects Sieve's three perturbations (stale, unobserved and intermediate owner answers), a daemon crash between any two effects, pid reuse, `unknown` storms, foreign listeners, and slow or dead hooks. Every invariant is asserted after every step; liveness at quiescence.

| # | Invariant | Guaranteed by | DST check |
|---|---|---|---|
| I1 | **Mark before effect.** Every object the core creates carries its lease's mark from its first instant: the scope or the env path at `exec`, the label in the create call, the path under `~/.lease/<id>/`. The journal records the intent before the syscall. | The executor's only spawn path sets env and scope before `exec` (Linux: child blocks on a pipe until the scope holds it); the provider's only create path takes a `Mark` argument. | After every step: every fake object with any lease-like attribute carries a mark that names a lease in the journal or a lease directory on disk. |
| I2 | **Destroy only by re-verified identity.** A signal goes to a pid only if, in the same writer step, its start time still matches and it is in the lease's scope or carries its path mark. A directory is removed only through a `LeasePath`. An external object is removed only through the provider's `Reap(mark)`, which filters by label. No API takes a name pattern or a port as a destruction target. | One `kill(Handle)` function, one `removeAll(LeasePath)`, one `Reap(LeaseID)`. | Inject pid reuse between stamp and kill; assert no foreign fake process ever receives a signal and no path outside a lease directory is ever removed. |
| I3 | **Nothing is destroyed while wanted.** Shed runs only if no ref is Active; delete only if every ref is Ended; Unknown counts as Active. The decision reads phases after the last epoch bump and is dropped if the epoch moved before the effect is issued. | `Want` plus the epoch precondition on every `Stopping` transition. | Stale and reordered phase answers, an `up` racing a settle; assert no Shed or Delete effect is issued against a lease whose fresh facts say Keep. |
| I4 | **Ended is absorbing.** Once an owner source reports Ended for a URI, the core never treats that URI as alive again; a source must report Unknown, never Ended, on errors. | The core caches Ended per URI in the journal; a later Active for the same URI is a protocol error, logged and ignored. | A source that flips Ended→Active; assert the lease stays on its delete path and the source is flagged. |
| I5 | **Unique claims.** Each band port, each fixed port and each (owner, name) belongs to at most one lease that is not deleted. | The allocator and the name index live only in the reducer's state. | After every step, count claims per key. |
| I6 | **Ready means mine.** `READY` is printed only if every probed listener's socket belongs to a member of the lease's units (or, for a container port, a container carrying the lease's label). | The readiness gate looks the listener up by port and checks membership before reporting. | Inject a foreign listener on a probed port; assert the result is `foreign`, never `READY`. |
| I7 | **Leased processes outlive their caller.** An owner-scoped lease's processes are never descendants of, or in the cgroup of, the agent's call, T3 or the daemon's own unit. | Linux: one scope per step in `lease.slice`; macOS: `setsid` children of a LaunchAgent with `AbandonProcessGroup=true`. | Real-OS suite (not DST): stop the caller's scope, restart the daemon, kill the CLI; assert members survive. On OVH: stop a throwaway `app-t3code-agents`-shaped slice. |
| I8 | **The plan is frozen.** Restart, shed and delete use only `Plan` and the core's floor; editing or deleting `lease.toml`, or the checkout, changes nothing for an existing lease. A hook that fails, hangs or cannot run never blocks the floor. | `Plan` is immutable; hooks have a deadline; the floor (kill members, reap, remove dir) runs after them unconditionally. | Delete the fake checkout mid-lease; make hooks hang and fail; assert the lease still reaches Shed or gone. |
| I9 | **Bounded waits.** Every call returns within its `--max` (default 110 s, under the Bash tool's 120 s) with a result or a rerunnable handle; a start continues in the daemon and a rerun joins it. A quiet grant belongs to a live connection. | Calls are joins on reducer state, not owners of it; quiet is a `HoldByCall`. | Kill CLIs mid-wait; assert no grant is held by a closed call and every lease still converges. |
| I10 | **Socket paths fit.** Every socket directory and every state home with a declared `socket_tail` fits `sun_path` (104 on macOS, 108 on Linux). | `SocketDir` and `DirSpec.SocketTail` are checked at freeze time; an over-long recipe is refused before anything starts. | Property test over generated ids and tails. |
| I11 | **One quiet holder.** At most one quiet grant exists; while it is held, no other owner's start or run begins. | One field in the reducer. | Count grants after every step. |
| I12 | **No global mutation.** The core and its providers never change state they do not own: no `docker context use`, no change to Colima's `default` profile, no `rmi` of an image they did not build, no `prune`. | The docker provider's command table has no such verb; its VM is the profile `lease`, started with `--activate=false`. | The fake Docker world records every verb; assert none outside the provider's own objects. |
| L1 | **No leak once the owner is gone.** If every ref of a lease is Ended and the providers answer, the next pass that touches it leaves no marked object and a tombstone. | Level-triggered reconcile: every owner answer, unit event and daemon start re-evaluates `Want` for the affected leases. | End every owner, run to quiescence, assert the fake world has no marked object. |
| L2 | **Crash convergence.** After a crash at any point, the first pass makes journal and world agree: a marked object with no live lease record is destroyed only if the owner named in the lease directory's `owner` file is Ended; otherwise the lease is re-adopted. | `Adopt()` lists scopes, path-mark carriers, labelled objects and lease directories; each is matched to the journal. | Crash between every pair of effects; assert agreement at the next quiescent point and no destruction of an un-Ended owner's object. |

These twelve plus two replace v1's I1 to I15. Dropped from v1: cache and durable-store rules (no stores, lane A), human pins (agents only), the proxy label rule (no proxy).

---

## 4. The agent interface

Six verbs. Identity, ports, paths, instance numbers and socket folders are never inputs.

**Output grammar.** Success: `KEY=VALUE` lines on stdout, the first `LEASE=<id>`, the last `READY=…`. Failure: one stderr line `lease: <code>: <cause>; next: <command>`, then at most 8 log lines prefixed `| ` when a process failed. `--json` gives the same content as one object.

### 4.1 Commands

| Command | What it does | Exact success output |
|---|---|---|
| `lease up <stack\|provider\|id> [flags…] [--name N] [--for parent\|root] [--replace] [--recipe <ref>] [--max S]` | Get to ready. A stack comes from `lease.toml` at the caller's checkout; a provider kind (`pg`, `docker`) takes its own flags; an id attaches as a holder. Same owner and name returns the same lease. Flags after the stack name pass through (`args = "pass"`). | `LEASE=k3p9qz` / recipe `print` lines / `READY=13.1s LOAD=11.2/12` (or `READY=reused`, `READY=resumed 9.8s`) |
| `lease run [<lease>…] [--stack S] [--ports a,b] [--quiet] [--max S] -- <cmd…>` | Run one command with the named leases' env merged (each held for the call), its own `TMPDIR`, `PORT_<NAME>` for `--ports`, an optional call-scoped stack; kills everything the command left behind when it ends. | the command's own output, then on stderr `lease: exit=0 48s load=11.2→13.0/12` |
| `lease ls [--all]` | Own leases (`--all`: every lease with its owner's title) | one line each: `k3p9qz sandbox ready 2h WEB=http://127.0.0.1:52114` |
| `lease logs <lease> [step] [-n N] [--grep RE]` | Read a step's log | log lines |
| `lease down <lease> [--delete]` | Shed (stop processes, keep data and ports) or delete. While another owner holds it, the owner's part is recorded and the lease follows the holders. | `DOWN=k3p9qz shed` / `DOWN=k3p9qz deleted freed=1.2G` / `DOWN=k3p9qz pending held by "Findings review"` |
| `lease why <pid\|port\|path\|lease>` | Who owns it and the last 3 journal lines about it | `pid 4411 is lease k3p9qz (sandbox/up) of t3:thread/… "Findings review", started 12:03:10 by up` |

Internal, never taught: `lease daemon`, `lease doctor`, `lease scan` (the day-one report, §9).

**`--for parent|root`** makes the owner source's ancestor the owner, so what a builder hands up outlives its settle. The caller becomes a holder until it ends. The source's `ancestors` answer is the only authority; with no ancestor known it is refused.

**`--recipe <ref>`** reads `lease.toml` from another commit (`origin/dev`) for an old checkout that has none, for bisects and base-commit baselines. The recipe is still frozen into the lease.

### 4.2 Exit codes

| Code | Class | Example |
|---|---|---|
| 0 | ok | |
| 2 | refused, usage, conflict, missing | not yours; args differ from the existing lease; no major |
| 3 | still waiting at `--max` | starting, or behind quiet; rerun joins |
| 4 | start failed | task exited 1, probe deadline |
| 5 | foreign | a probed listener is not the lease's |
| 6 | capacity | the port band is exhausted |
| 7 | daemon unavailable | |
| `run` | the command's own code; 125 if the lease failed before the command ran | |

### 4.3 Error lines, exactly

```
lease: refused: sandbox (k3p9qz) belongs to "Findings review"; you hold it, so you may use and restart it, not delete it; next: lease up k3p9qz
lease: conflict: sandbox exists with --pg --api, you asked --pg --api --seed; next: lease up sandbox --replace --pg --api --seed, or --name sandbox2
lease: conflict: sandbox runs from ~/.t3/worktrees/eve/t3-ab12 at a1b2c3d, you are in ~/.t3/worktrees/eve/t3-cd34; next: lease up sandbox --name sandbox2
lease: missing: pg needs --major; next: lease up pg --major 16|17|18
lease: missing: tool postgres-18 is not set on this machine (~/.config/lease/machine.toml); next: tell Edo, the recipe needs PostgreSQL 18
lease: no-recipe: ~/.t3/worktrees/eve/t3-ab12 has no lease.toml with stack "sandbox"; next: lease up sandbox --recipe origin/dev
lease: start-failed: sandbox/up exited 1 after 3.2s; next: lease logs sandbox up
| Error: Cannot find module '@amoreg/platform-shared'
lease: not-ready: dev/web gave no answer at http://localhost:21003/api/health in 120s; next: lease logs dev web
lease: foreign: port 21003 answers from pid 4411 (node), not from lease k3p9qz; next: lease why 21003
lease: refused: port 5173 is held by lease m2x8ra (sandbox, "Iris verify"); next: lease up m2x8ra, or drop --web
lease: waiting: quiet is held by "Bench compose" for 6m12s; next: rerun the same command (it joins its place)
lease: waiting: sandbox still starting (up, 110s so far); next: rerun the same command with run_in_background
lease: no-owner: nothing in this environment names an owner; next: lease run -- <cmd>, or set LEASE_OWNER
lease: refused: stack practice would put a socket at 108 bytes (max 103); next: report it to the repo that owns lease.toml
lease: daemon: no answer on ~/.lease/d.sock after 2s; next: lease doctor
```

A once-only warning on the `READY` line: `WARN=k3p9qz runs a1b2c3d, you are at d4e5f6a` (lane A's `serves` field: a PASS against another branch's stack).

### 4.4 Cost of each command

Tokens at about 4 characters each (estimate). Latency is `lease`'s own overhead on top of the resource's own start, as targets (lane B T1 to T4), each to be measured with the benchmark checklist once built.

| Command | Input tokens | Output tokens | Overhead (target) | Today's baseline it replaces (lane B, measured) |
|---|---|---|---|---|
| `up` (new or resumed) | 8 to 15 | 25 to 60 | p50 ≤ 20 ms + the start | 5 Bash calls and 1.2 min for a test DB; 6.7 s median readiness waits |
| `up` (already ready) | 8 to 15 | 25 to 60 | p50 ≤ 10 ms (one re-probe) | 5 to 6 calls of `ps`/`lsof` per session |
| `run` | 10 + the command | 15 | p50 ≤ 8 ms before exec, ≤ 5 ms after exit | hand `TMPDIR`, ports and `pkill` cleanup |
| `ls` | 3 | 10 per lease | ≤ 10 ms, ≤ 50 ms with the daemon down | ownership audits, 1 to 6 calls per turn end |
| `logs` | 8 | the log | ≤ 10 ms | finding the log file |
| `down` | 6 | 8 | ≤ 10 ms + the stop | rarely needed: phases do it |
| `why` | 5 | 25 | ≤ 10 ms | `ps`, `lsof`, guessing |
| Skill read, once | 1,000 to 1,300 | | | |

A typical builder session: one skill read, three `up`, four `run`, one `ls`: about 1,500 tokens in, 250 out (estimate), against 3,000 to 10,000 tokens of hand management today (v1's estimate, same basis).

### 4.5 How agents learn it

A skill of at most 35 lines: the six verbs, two examples, and five rules. Never write a port number. Never start Postgres, Colima, a container or a repo's sandbox by hand; use `lease up`. Use `lease run` for anything that needs a lease's env or is a test run. Give a call that may wait past 110 s `run_in_background: true`. Never release at the end; your thread's settle does it.

---

## 5. The three plug-in contracts

### 5.1 Providers: `lease-provider/1`

**Where they run: inside `leased`, compiled in.** A provider never destroys anything by name: it expands a request into core steps, and it reaps its external objects only by mark. That keeps I2 in one binary. A newer binary reaps objects an older one made, because the mark (label `lease.id`, profile `lease-<id>`) never changes format. Only two providers pass lane A's bar, so a wire protocol would be pure cost (inferred).

```go
type Provider interface {
	ID() ProviderID                        // "pg", "docker"
	Major() int                            // params schema major; minors add fields only
	// Expand is pure: params and the machine's config in, a plan fragment out, or Missing/Refused.
	Expand(p Params, m MachineConfig) (Fragment, error)
	// Reap destroys every external object carrying mark. Idempotent; not-found is success.
	Reap(ctx context.Context, mark LeaseID) error
	// List returns every external object it can see with any lease mark, for crash reconcile (L2).
	List(ctx context.Context) ([]ExtObject, error)
}
type Fragment struct { Ports []PortSpec; Dirs []DirSpec; Steps []Step; Ext []ExtSpec; Exports map[string]Tpl; Holds []HoldOnSystem }
```

A frozen lease records `{provider, major, params}`. The core keeps every provider major it ever shipped able to `Reap`; `Expand` of an old major is needed only for `up` of an old lease, which replays its frozen fragment instead.

**`pg`** (params: `major` required, `extensions`, `databases`, `max_connections` default 100, `engine` `auto|native|docker`):

- **Toolchain by absolute path, never `PATH`.** `machine.toml` maps `postgres-16`, `postgres-17`… to bin directories, and `pg-image-16-vector`… to images. `auto` picks native when the bin dir exists *and* every requested extension's `.control` file is in that toolchain's `sharedir`; else Docker when the image is configured; else `missing`. Never a different major. On OVH that resolves as: 17 native (`/usr/lib/postgresql/17/bin`, pgvector 0.8.7, measured), 16 and 18 Docker or missing. On the Mac, 16 with `vector` resolves to Docker, because Homebrew's 16 has no pgvector (v1, measured), unless Edo builds the copy toolchain v1 designed (U0-b).
- **Templates, always.** One template per key `sha256(toolchain id and version, extensions, databases, roles)`, built once by a task (`initdb --no-locale -E UTF8`, create databases and extensions, clean stop) into a `system:pg-templates` lease's directory. A newer template for the same key family replaces the older one once nothing is building it. Each lease clones it: `clonefile` on APFS, a plain copy on OVH's ext4 (no reflink, measured). Then `postgres -D <dir> -p <port> -k <SocketDir> -c listen_addresses=127.0.0.1 -c max_connections=N -c fsync=off` as a service, run directly so the postmaster is the unit leader, stopped by SIGINT.
- **Exports:** `url` (first database), `url.<db>`, `host`, `port`, `socket`, `bin`. Ready: connect and `select 1`.
- **Reap:** nothing external for native (the floor kills the unit and removes the dir); after a SIGKILL, it removes only the SysV semaphore sets keyed from that port (v1 incidents-F6). Docker engine: a container through the docker provider.

**`docker`** (params: `compose` files, or `vm = {cpu, memory, disk, arch}` for a private VM):

- **Linux:** native `dockerd` (OVH: Docker 29.10, `edo` in the `docker` group, measured). Every container, volume and network a lease creates is labelled `lease.id=<id>`; compose runs as project `lease-<id>`. Reap: `docker rm -fv` and `volume rm` by label filter, `compose -p lease-<id> down -v --remove-orphans`.
- **macOS:** one lease-owned Colima profile, `lease`, never `default`, sized only from `machine.toml` (default Edo's 6 CPU and 16 GiB, lane A), started with `--activate=false --save-config=false`, so Docker's current context never changes. It is a `system:docker-vm` lease: each lease with containers holds it; with no holder it is shed (the VM stops at once, no timer). The profile is a containment unit: when it has no holder, containers and anonymous volumes inside it with no live lease's label are removed, because nothing outside `lease` ever uses that profile (inferred: I12 and the agents-only rule). Images and the build cache stay (BuildKit GC by size in the profile's config).
- **A private VM** for a size request is profile `lease-<id>`, deleted with `colima delete -p lease-<id> --data -f` and a check that its disk folder is gone.
- `DOCKER_HOST` is exported to the lease's env and to `lease run`.

### 5.2 Project recipes: `lease.toml`, `lease = 1`

**Where it runs: nowhere.** The CLI reads `lease.toml` at the caller's checkout (`git rev-parse --show-toplevel`, working tree as it is), validates it, expands `uses` through providers, and sends the daemon a `FrozenPlan`. The repo's commands then run as leased processes in the lease's units, with the lease's env. Teardown uses the frozen hooks and the core's floor, never the file.

**Versioning.** `lease = N` is the contract major. Minors only add optional keys. The core parses every major it ever shipped, forever, upgrading old ones in the parser. A file whose major is newer than the core fails with `next: upgrade lease`. An old commit keeps working because its own file is read at that commit, and the core still parses its major.

**The schema, complete.**

| Key | Meaning |
|---|---|
| `lease = 1` | contract major, required |
| `[stack.<name>]` | something an agent can `lease up <name>` |
| `extends = "<stack>"` | copy another stack, then override (parse time only) |
| `scope = "call"` | lives for one `lease run --stack <name>` (default `owner`) |
| `cwd` | relative to the repo root |
| `args = "pass"` | flags after the stack name become `${args}`; they are part of the lease's identity |
| `ports.<n> = {}` / `{ fixed = N }` | a band port, or an exclusive claim on a fixed number |
| `dirs.<n> = { keep, socket_tail }` | a folder under the lease directory; `keep = false` folders go at shed |
| `links = { "<rel>" = "<abs>" }` | a symlink inside the lease directory to a machine-wide folder the repo already shares (a seed cache). Delete removes the link, never its target. |
| `uses.<n> = { provider = "pg", … }` | a provider fragment, exported as `${uses.<n>.<key>}` |
| `env.<KEY> = "<tpl>"` | env for every step and every `lease run` of this lease |
| `[[stack.<n>.step]]` | `name`, and `service = [argv]` or `task = [argv]`, `ready = { http \| tcp \| log }`, `capture = "stdout-json" \| { file = … }`, `deadline` |
| `on.stop`, `on.delete` | the repo's own stop and delete commands, run before the floor, bounded |
| `print = { KEY = "<tpl>" }` | the lines `up` prints |

Templates: `${port.<n>}`, `${dir.<n>}`, `${uses.<n>.<key>}`, `${out.<step>.<json.path>}`, `${args}`, `${tool.<name>}` (from `machine.toml`), `${lease.id}`, `${lease.dir}`, `${lease.tmp}`, `${checkout}`. A template that names something missing fails at freeze time, before anything starts.

**What a recipe cannot do,** by construction: destroy anything (hooks run inside the lease's own units and the floor follows), choose a port number in the band, write outside its lease directory through `lease`, outlive its frozen plan.

### 5.3 Owner sources: `lease-owner/1`

**Where they run: out of process, long-lived, one child of `leased` per source, JSON-RPC 2.0 over stdio** (the MCP and LSP shape, lane B). The platform's code and schema change on its own cadence; a source that crashes, hangs or meets an unknown schema makes its scheme `Unknown`, which keeps every lease. The daemon restarts it with backoff.

**Manifest** (`~/.config/lease/owners.d/<name>.toml`), read by the CLI with no RPC on the hot path:

```toml
protocol = "lease-owner/1"
command  = ["lease-t3", "owner"]
scheme   = "t3"
# Identity from env: the first manifest whose `when` variable is set builds the URI.
when     = "T3CODE_THREAD_ID"
uri      = "t3:thread/${T3CODE_THREAD_ID}"
refine   = { when = "LEASE_AGENT", uri = "t3:thread/${T3CODE_THREAD_ID}/agent/${LEASE_AGENT}" }
```

Precedence: `LEASE_OWNER` set explicitly, then the manifests, then none (only `lease run` is allowed; `up` gives `no-owner`).

**Methods.**

```
→ initialize {protocol:"lease-owner/1"}                       ← {protocol:"lease-owner/1", schemes:["t3"], capabilities:{ancestors:true, changed:true}}
→ phase {owners:["t3:thread/abc", …]}                          ← [{owner, phase:"active|dormant|ended|unknown", title, why}]
→ ancestors {owner:"t3:thread/abc/agent/a91c"}                 ← ["t3:thread/abc", "t3:thread/root1"]   (nearest first)
← changed {owners:[…]}   (notification; a hint to ask again, never a fact)
```

Rules every source must follow: `ended` only when irreversible for that URI; errors and timeouts are `unknown`; a paused agent with an open record is `active`. No heartbeats.

**`lease-t3`** (its own small repo, Go, two subcommands):

- `owner`: reads T3's thread records (`t3 thread show --json`, 0.28 s, lane C measured, batched, or its state database read-only). Phases: an open thread, paused or waiting on a usage limit, is active; a settled thread is dormant; a settled thread whose worktree is gone, an archived thread, or a thread T3 no longer has is ended; T3 down or an unknown schema is unknown. A helper URI is active until its SubagentStop is recorded, then ended for good. `changed` fires when T3's state file changes (fsnotify), so no polling while nothing happens.
- `hook`: Claude Code hooks. PreToolUse on Bash prefixes `LEASE_AGENT=<agent_id>` for helpers, and refuses a kill (`kill`, `pkill`, `lsof … | xargs kill`) whose targets include another owner's leased process, asking `lease why --json` (it reads the snapshot, ≤ 10 ms). SubagentStop records the helper's end. The hook refines granularity and adds the kill guard; correctness never depends on it: without it a helper's leases simply belong to its thread.

**Built-in sources:** `pid:` and `call:` and `system:`, in the core.

---

## 6. The platform interface

```go
package platform

type PidStamp struct{ Pid int; StartMicros int64 }
type Handle struct {
	Leader PidStamp
	Mark   string   // the lease directory path; carriers are found by it on both OSes
	Unit   string   // Linux: "lease-k3p9qz-up.scope"; macOS: ""
	Cgroup uint64   // Linux: cgroup id of that scope
}

type Platform interface {
	Spawn(p ProcSpec) (Handle, error)                // in its own containment, env and mark set before exec
	Members(h Handle) ([]PidStamp, error)            // Linux: cgroup.procs ∪ path-mark carriers; macOS: session ∪ path-mark carriers
	Kill(h Handle, s StopSpec) error                 // TERM, grace, KILL; each pid re-stamped first; Linux: cgroup.kill
	Watch(h Handle) (<-chan UnitEvent, error)        // empty | oom; Linux: cgroup.events, memory.events; macOS: kqueue NOTE_EXIT + rescan
	ListenerOf(port uint16) (PidStamp, bool, error)  // who listens on a port (v4 and v6)
	HoldPort(n uint16) (Held, error)                 // bind v4+v6 with no reuse flags; released just before the spawn that uses it
	Clone(src, dst string) (CloneMode, error)        // macOS: clonefile → Cow; Linux: FICLONE if supported → Cow, else copy → Copy (reported)
	Layout() Layout                                  // state root, socket root, sun_path limit
	Adopt() ([]Handle, error)                        // after a restart: Linux lists lease-*.scope; macOS scans path-mark carriers
	Load() LoadStamp                                 // 1-min load and cores; Linux adds PSI memory some avg10
	Peer(conn) (PidStamp, error)                     // LOCAL_PEERPID / SO_PEERCRED, for `why` and the journal only
}
```

| Operation | macOS | Linux |
|---|---|---|
| Supervisor | `~/Library/LaunchAgents/lease.plist`, socket-activated (`Sockets`), `KeepAlive`, `ProcessType=Interactive`, `AbandonProcessGroup=true` | `lease.socket` + `lease.service` in the user manager (linger on) |
| Spawn | fork, `setsid`, env with the mark, exec; child of `leased` | fork; child blocks on a pipe; `StartTransientUnit("lease-<id>-<step>.scope", PIDs=[pid], Slice=lease.slice)` over D-Bus; release the pipe; exec |
| Members | session id ∪ processes whose env holds the mark (`KERN_PROCARGS2`, same uid) | `cgroup.procs` ∪ `/proc/*/environ` carriers (for processes a repo moved to its own scope) |
| Kill | per-pid TERM then KILL, each re-stamped | `cgroup.kill` on the scope, then the stamped carriers |
| Empty event | `NOTE_EXIT` on the leader, then a rescan | inotify on `cgroup.events` (`populated 0`), `memory.events` for OOM |
| Clone | `clonefile` (cow) | ext4 on OVH: copy, reported as `CLONE=copy` once (measured: `cp --reflink=always` fails) |
| Sockets | `/tmp/l/<id>/` (sun_path 104) | `$XDG_RUNTIME_DIR/lease/<id>/` (108) |
| Scratch (`TMPDIR`) | `~/.lease/<id>/tmp` on APFS | `~/.lease/<id>/tmp` on disk, never the 16 GB RAM-backed `/tmp` (measured) |

**What T3's systemd scopes force on Linux** (lane C, code; OVH facts, measured):

1. T3 stops an agent's `t3code-claude-*.scope` when its session ends and the whole `app-t3code-agents.slice` when the server starts. So every owner-scoped process is spawned by `leased`, never forked by the CLI, and lives in `lease.slice`, never under any `app-t3code*` slice.
2. Each leased step gets its own scope, not a child cgroup of `lease.service`, so restarting or upgrading the daemon never stops a lease.
3. `lease.slice` sets `CPUWeight=10` to match `app-t3code.slice` (measured), so leased servers do not outrank agents ten to one. `IOWeight` would do nothing: the `io` controller is not delegated (measured).
4. **Call-scoped work stays in the agent's scope.** `lease run`'s command is the CLI's child in T3's agent scope, marked by path and process group; it should die with the agent, and it stays under T3's memory cap.

**The memory protection that moves out, exactly.** Owner-scoped leased processes leave `app-t3code-agents.slice` (`MemoryHigh` ≈ 25.2 GiB, `MemoryMax` ≈ 27.2 GiB, measured). They lose (a) throttling at `MemoryHigh` and (b) a cgroup-local OOM that picks a victim inside the agents' tree. Their memory now meets only the machine's 31 GB. An overload then ends in a machine-wide OOM kill, whose victim can be an agent's `claude` process. Nothing else is lost: CPU weight is kept by point 3, and `lease run` work keeps the cap by point 4. The council's stacks already ran outside the slice in their own user units (lane C, measured), so this matches today's practice. It is still weaker than everything sitting inside the slice.

**The cheapest proof of need, read-only, on the box:** for each of the 38 OOM kills (33 machine-wide, measured), read the kernel's `oom-kill:constraint=…,task_memcg=…` line and the task dump that follows it, and sum RSS by top-level cgroup. If the largest consumers sat outside `app-t3code-agents.slice`, the need is proven. The fix is then one static line, `MemoryMax=` on `lease.slice`, in `machine.toml`: configuration, not logic, sized so it plus the agents slice fits in RAM. No default, per Edo.

---

## 7. Worked examples

All four are real files in `recipes/`; each parses (measured). Lines are counted with `wc -l` and without comments and blank lines (measured). Core changes for each: zero. Every key they use is in §5.2.

| Recipe | Lines (all / meaningful) | Repo code changes | What it replaces |
|---|---|---|---|
| `eve.lease.toml`: sandbox, practice host, CI-parity test DBs | 45 / 34 | none | hand `--instance N`, hand `XDG_STATE_HOME` homes, `postgres:16` containers on 55434 |
| `gtm.lease.toml`: sandbox, WorkOS variant | 24 / 17 | none | one sandbox per checkout, `sandbox db` deleting the previous cluster |
| `pronta.lease.toml` (Edo's `~/dev/pronta`, Next.js + PostgreSQL 17) | 34 / 28 | none | `scripts/db.sh` on the fixed port 54329, PostgreSQL from `PATH`, sockets in `/tmp`, e2e on fixed port 3140 |
| `rails.lease.toml` (a stock Rails 8 app with PostgreSQL, Redis and Sidekiq) | 29 / 23 | none | `bin/dev` on 3000, Redis on 6379, a shared `tmp/pids/server.pid` |

### 7.1 eve

```toml
[stack.sandbox]
cwd = "apps/server"
args = "pass"
dirs.state = { keep = true, socket_tail = 67 }
env.XDG_STATE_HOME = "${dir.state}"
print = { WEB = "${out.up.webUrl}", SERVER = "${out.up.serverUrl}" }
on.stop = ["pnpm", "-s", "sandbox", "stop", "--instance", "1"]
on.delete = ["pnpm", "-s", "sandbox", "down", "--wipe", "--instance", "1"]

[[stack.sandbox.step]]
name = "up"
task = ["pnpm", "-s", "sandbox", "up", "--instance", "1", "--json", "${args}"]
capture = "stdout-json"
deadline = "600s"
```

- `lease up sandbox --pg --api --seed` runs eve's own `up` in a state home that is the lease's. eve's registry, `ports.lock`, start slots and roots are per home (v1, measured), so every lease is alone in its home: `--instance 1` always, no number for an agent to choose. eve's shared seed store is machine-wide already (`seedStoreFor`, measured), so seeded starts stay warm.
- `webUrl` and `serverUrl` are top-level fields of eve's `up --json` summary (measured, `cli.ts` 687-688).
- The socket path: `/Users/edo/.lease/k3p9qz/state` is 30 bytes, plus eve's 67-byte tail is 97, under macOS's 103 (computed). On OVH `/home/edo/…` is 29 + 67 = 96.
- Shed runs eve's own `stop`, which writes eve's stopped marker, so the next `up` resumes (43 s) instead of rebuilding (97 s; lane A F11, measured). If the checkout is gone, the floor kills the members and keeps the home; eve's next `up` then starts fresh, the honest cost of a vanished checkout.
- The practice stack starts a host at the caller's commit; its door port is read from eve's `host.json` (`ports.door`, lane D measured). eve's copies set `TMPDIR` under the home, so they carry the lease's mark on both OSes.
- `testdb` gives the CI database variables eve's suites read, on PostgreSQL 16 with pgvector, so a suite cannot skip silently for a missing URL (lane A F7).

### 7.2 gtm

gtm honours `XDG_STATE_HOME` (measured, `sandbox.ts` 89-92), and keeps its seed cache at `dirname(root)/seed-cache` (measured, `seed-cache.ts` 76). The recipe links that folder to the machine's existing one, so a lease's sandbox stays warm (lane A F11: 357 s cold). gtm starts PostgreSQL 18 (`POSTGRES_MAJOR = "18"`, measured) from `--pg-bin`, which the recipe fills with `${tool.postgres-18}`. On OVH, which has only 17 (measured), `lease up sandbox` refuses with `missing: tool postgres-18` instead of running the wrong major. The `workos` stack claims port 5173, the one WorkOS redirect, so a second claim names its holder.

### 7.3 pronta (a non-Amoreg project in `~/dev`)

pronta runs PostgreSQL 17 by hand on port 54329 with `initdb` from `PATH` and its socket in `/tmp` (measured, `scripts/db.sh`), and its e2e suite on port 3140 (measured, `e2e/support/env.ts`). It already reads `DATABASE_URL`, `TEST_DATABASE_URL`, `E2E_DATABASE_URL`, `E2E_PORT`, `STORAGE_DIR` and `APP_URL` from env (measured). So the recipe needs no code change: `lease up dev` gives a Next dev server and a database; `lease run --stack e2e -- pnpm e2e` gives one call its own port and database. Its e2e storage folder sits in `os.tmpdir()` (measured), which is the call's own `TMPDIR`, so two e2e runs no longer share it.

### 7.4 A Rails app with PostgreSQL, Redis and Sidekiq (not designed for)

Redis is a plain service on a band port with its data in a lease folder; Rails gets `DATABASE_URL` and `REDIS_URL`; `bin/rails db:prepare` is a task; `-P ${lease.tmp}/server.pid` keeps two servers of one checkout from fighting over `tmp/pids/server.pid`. Nothing in the core knows Rails or Redis.

---

## 8. Mapping to evidence (lane A)

| Class | Mechanism that prevents it | Left unprevented |
|---|---|---|
| F1 kills of another's processes | Leased work needs no hand kill (`down`, phases, `run`'s cleanup). `lease-t3`'s hook refuses kills whose targets are another owner's leased pids. I2 for `lease` itself | Kills by an agent tool with no hook (Codex); kills of processes started outside `lease` |
| F2 lifetime tied to shell, harness or T3 | I7: daemon-spawned units outside T3's scopes and the agent's tree; owner is the thread, not a process | A reboot stops everything; leases come back Shed and resume on the next `up` |
| F3 orphans and leaks | Every process is in a unit and carries the mark; L1 deletes when the owner ends; `run` kills what its command left (Playwright's Chrome, which leads its own group, carries the env mark) | Processes started by hand outside `lease` |
| F4 port collisions, wrong server | Band ports outside both ephemeral ranges (Mac 49152+, OVH 32768-60999, measured), held until spawn; fixed claims; I6 ready-means-mine | eve and gtm still pick their own ports with `listen(0)`, which the OS keeps unique among live listeners; a resumed sandbox may move a port, and `up` prints the new one |
| F5 shared Docker VM stopped, switched, resized | The VM is the profile `lease`, never `default`; no context change; size only from config; a size request gets a private VM; Linux has no VM | An agent running raw `colima` (the skill and guard say no) |
| F6 VM and container leaks | Labels at create, reap by label with volumes, `delete --data`, the idle `lease` profile sweep | Raw `docker run` inside `lease run` on Linux, where the shared daemon is not a containment unit |
| F7 wrong Postgres version or setup | `major` required, toolchain by absolute path, extensions verified, short socket dir, `max_connections`, CI variable names in the recipe | Suites that skip for reasons other than a missing URL |
| F8 app-stack identity and isolation | A state home per lease; no instance numbers; any number of sandboxes per checkout; hand-made homes become lease directories | Edo's own review stack, which is not a lease |
| F9 overload | One quiet grant; `LOAD=` on every result | Contention itself; no queues, by lane A's evidence |
| F9m runaway memory | Out (below the bar). Call-scoped work keeps T3's cap on Linux | Owner-scoped services on both OSes |
| F10 disk leaks | Per-lease `TMPDIR` on disk, deleted at shed; lease directories deleted with the lease | Data of leases whose owner never ends (settled scratch threads that are never archived; §11) |
| F11 slow cold starts | Shed keeps data and runs the repo's stop; Postgres templates; links to shared seed caches | A gone checkout forces eve's fresh start |
| F12 cleanup hitting something in use | Holds; Unknown keeps; per-lease homes (gtm's `db` can only replace its own lease's cluster); `lease` never touches a tool's cache | Playwright's own GC (outside `lease`: `PLAYWRIGHT_SKIP_BROWSER_GC=1`, lane A) |

---

## 9. Migration

### 9.1 From today to the end state

| Today | End state | How |
|---|---|---|
| eve's sandbox via `pnpm -s sandbox up --instance N` (61 hand-picked numbers, lane A) | `lease up sandbox --pg --api` | eve adds `lease.toml`; the skill changes; eve's CLI is unchanged |
| gtm's sandbox, one per checkout | `lease up sandbox --web` | gtm adds `lease.toml` |
| The logbook's environments (its proc runner, release pipeline, kill guard, `LOGBOOK_AGENT`) | The logbook calls `lease up <stack>` with the repo's recipe and keeps only review pages, stories and sharing | Logbook PR after the `release.log` replay through `Want` (1,542 decisions, v1) shows every changed verdict with a reason |
| verify-eve's base and fix sandboxes | `lease up sandbox --name base` and `--name fix` in two homes | verify-eve keeps its `--instance N` path for the fixer |
| Hand-made resources (state homes, `.pgdata`s, Colima profiles, stray servers) | Untouched by `lease`: no mark, no destruction | `lease scan` lists them once, read-only; Edo decides; an agent removes what he approves |
| Throwaway `postgres:16` containers on 55434 | `lease up testdb` | the pull-request skill's eve line changes |

### 9.2 What changes in eve and gtm, and why production and the fixer stay identical

- **eve:** one new file, `lease.toml`. No TypeScript changes. **gtm:** one new file, `lease.toml`.
- **Production** (Railway, the Academy, the academy-dev droplet) runs eve from a pinned `EVE_SHA` and never reads `lease.toml`. **The cloud fixer** runs eve unpinned, two sandboxes at once, without `lease` (lane D, measured), and never reads it either. So production and the fixer execute byte-identical code at every eve commit. The check for each repo PR: `git diff --stat` shows only `lease.toml`, and the repo's CI passes.
- **What lane D's grant seam would add, and why it is not needed:** eve already takes its state root from its caller (`XDG_STATE_HOME`). A port grant and a memory budget fix no measured failure once each lease has its own home. They remain a possible later eve improvement, not part of `lease`.
- **Optional follow-ups, outside this plan, each with its own proof:** eve deleting its agent-only guards (`startSlots`, `memory`, `owner`, `inventory`, `strayInstalls`, `checkoutDrift`, `resume`: 637 lines, lane D) once teammates' machines are checked and the fixer's `bench.sh` passes locally; production skipping instance 0 (lane D).

### 9.3 Order of units, each with its check

| Unit | Content | Check that ends it |
|---|---|---|
| U0 | Prototypes, each a go or no-go: **P1** the env path mark is visible through `KERN_PROCARGS2` on eve's services, its practice copies, Postgres and Playwright's Chrome on the Mac; **P2** a scope made by `leased` survives stopping a throwaway slice shaped like T3's agents slice and a daemon restart on OVH; **P3** eve `up`, `stop`, `up` in a lease home resumes warm, socket path 97 bytes; **P4** gtm with the seed-cache link hits the cache; **P5** `git worktree lock` against T3's worktree cleanup, for `--for`; **P6** eve's Linux practice copies in their own scopes are found by the path scan | Each prototype's evidence file; a no-go changes the unit that needs it before it lands |
| U1 | Types, reducer, journal, snapshot; the DST harness and fake world | 10,000 seeds with every invariant asserted at every step; a seed reproduces a failure exactly |
| U2 | Platform darwin and linux, daemon, socket activation, `lease run` (call scope only), `ls`, `logs`, `why` | Real-OS crash suite (SIGKILL at each effect); P2 rerun against the real daemon; `run` leaves no member after a `kill -9` of the CLI |
| U3 | Owners: built-ins, `lease-owner/1`, `lease-t3 owner`; `up`, `down`, holds, `--for` | `release.log` replay through `Want`, with a reason for each changed verdict; a T3 thread settle sheds and an archive deletes, on both machines |
| U4 | Recipes, ports, dirs, links, captures, probes, quiet | The pronta and Rails recipes run end to end on the Mac and OVH; two quiet calls serialise |
| U5 | `pg` provider and `machine.toml` toolchains | eve's DB suites pass under `lease run testdb` with CI's test counts; a template clone timed on APFS and on ext4 |
| U6 | `docker` provider | 20 Mac starts leave Docker's current context unchanged; a private VM's delete leaves no disk; Linux reap by label leaves no container or volume |
| U7 | eve and gtm `lease.toml` (one PR each, data only) | Two eve sandboxes and a practice host from one checkout at once; a settle sheds and the next `up` resumes warm; `git diff --stat` shows one file |
| U8 | `lease-t3 hook`: helper identity, kill guard, SubagentStop; the skill | Replays of 14 Nov (5 environments down) and 26 Nov (Edo's site down) refused; hook p50 ≤ 5 ms |
| U9 | The logbook onto `lease`; its environment machinery deleted | Logbook tests pass with `lease` as its only environment backend |
| U10 | `lease scan` report | Edo has the list; nothing is removed without his go |

The binary is cross-compiled on the Mac (`GOOS=linux GOARCH=amd64`, static); OVH needs no Go (it has none, measured).

---

## 10. Size

| Part | Estimated Go lines (guess) |
|---|---|
| Types, reducer, `Want`, state machine | 1,100 |
| Journal, snapshot, adopt and reconcile | 500 |
| Daemon: socket server, effects executor, probes, quiet, load stamp | 1,000 |
| CLI: six verbs, output grammar, owner identity from manifests | 600 |
| Recipe parser, templates, freeze, `machine.toml` | 700 |
| Ports and layout (`LeasePath`, `SocketDir`) | 300 |
| Owner-source host (JSON-RPC client, built-ins) | 400 |
| Platform darwin (cgo for libproc, kqueue, sysctl) / linux (D-Bus, cgroup files, pidfd) | 700 + 600 |
| **Core total** | **about 5,900** |
| Providers: `pg` / `docker` | 600 / 700 |
| `lease-t3` (owner and hook), separate repo | 900 |
| DST harness and fake world | 2,000 |

**Concepts an implementer must hold: 10.** Lease, owner URI and phase, hold, resource (unit, port, dir, external object), step (service or task), frozen plan, recipe, provider, owner source, quiet. **Agent verbs: 6.**

**Against v1.** v1 never totalled its size. From its components (a TypeScript daemon and CLI, a Swift helper, a router, a Docker proxy, recipes for pg, docker, vm, browser, link, scratch, view, cache, slot and dev, storage classes with reclaim, three admission queues, a runtime adapter with legacy mode) I estimate 15,000 to 20,000 lines (guess). Its data model has about 25 named concepts (4 owner kinds, 3 holder kinds, 4 grades, 10 lease states, 13 event kinds, 14 resource variants, stores, cache entries, slots, tickets) and 9 agent verbs plus 5 internal ones. It also needed eve and gtm interface PRs (about 80 lines plus contract tests, its U11) and a later deletion PR in each (U14). This design needs none.

---

## 11. Risks and open questions

**Risks.**

1. **A process that scrubs its environment escapes the mark on macOS** (`env -i`, a launcher that rebuilds env). It also escapes the session if it calls `setsid`. Then it leaks until a human finds it. P1 tests eve, gtm, Postgres and Playwright; a recipe that hits this can wrap its step in a launcher that keeps `TMPDIR`. On Linux the scope still holds it.
2. **Reading T3's state is reading a nightly's private schema.** A schema change makes `lease-t3` answer `unknown`, which keeps everything: safe, but nothing is cleaned until it is fixed. `lease ls --all` shows `owner=unknown` so it is visible.
3. **Per-lease homes lose eve's per-root web transform cache,** so a `--web dev` start is cold in a new lease (v1, measured). A resumed lease keeps it. Measure in P3.
4. **`--for` and a vanished worktree.** A lease handed to the root runs from the builder's checkout, which T3 removes after the builder settles. P5 tests `git worktree lock`; if T3 removes locked worktrees anyway, `--for` keeps the lease and its data but cannot restart it, and `up` says so.
5. **Linux memory.** §6 states what moves out and the one-line fix, gated on the proof.

**Questions only Edo can answer.**

1. **When does a settled thread with no worktree end?** Scratch and main-checkout threads keep their leases' data (shed) until archived. Default: until archived. The alternative is `lease-t3` reporting `ended` some days after a settle, which is a timer in the plug-in, not the core.
2. **PostgreSQL 18 on OVH for gtm** (from the PostgreSQL apt repo), or gtm sandboxes stay Mac-only. Default: refuse with the `missing` line until he decides.
3. **PostgreSQL 16 with pgvector on the Mac:** Docker (a cold `lease` VM start, about 17 s, lane A) or v1's lease-built copy toolchain. Default: Docker.
4. **The `MemoryMax` on `lease.slice`**, once the OOM proof is read.
5. **Whether Edo archives threads at all,** which decides how much shed data waits (question 1).

---

## 12. Rationale: alternatives considered and rejected

| Alternative | Why rejected |
|---|---|
| **v1's wrap with a machine interface** (eve and gtm report pids in a versioned JSON, add a nonce to `PARENT_KEYS`, gain `--name`, `down --purge`, a legacy mode) | Containment by unit and path makes pid reporting unnecessary, and per-lease state homes make `--name` and instance choice unnecessary. Result: zero repo code against two interface PRs, two deletion PRs and a legacy mode |
| **Lane D's full grant seam** (eve takes ports, a state root and a memory budget from its caller) | Adopted for the state root, which eve and gtm already accept. Ports and memory budgets would change production code for no measured failure that remains |
| **Out-of-process providers** (Terraform, go-plugin) | A plug-in that can destroy can destroy someone else's; I2 must stay in one binary. Two providers do not pay for a protocol |
| **Recipes as code** (a `plan` command per repo) | Frozen data plus `args` pass-through and templates covered all four examples, including a stack nobody designed for. Code would make old commits' teardown depend on old code |
| **Teardown only by the core** (never running repo code) | eve's resume needs eve's own `stop` (its marker, F11). So hooks run first, bounded, inside the lease's own units, and the core's floor always follows. Repo code can make teardown nicer, never block it or widen it |
| **Heartbeats or TTLs for owners** (etcd, Ryuk) | They reap paused agents (usage limits, long reviews). A durable record's phase, with `unknown` as keep, does not |
| **Helper-level ownership by default** | Needs a hook in every agent tool. Correctness must not depend on a hook, so the thread is the owner and the hook only narrows it |
| **A router with stable `*.localhost` names** | Band ports stay with a lease through shed and resume, so URLs are stable; eve's own ports are printed again on resume. No measured failure needs it |
| **Per-process memory caps (`mem`), heavy and start queues, disk reclaim, browser, link, cache and view kinds** | Below lane A's bar or out by its evidence. `mem` was borderline in lane A; I cut it, because on the Mac it needs a sampling killer (idle wakeups) for a failure seen on 2 days |
| **Human pins** (v1's `pins.toml`) | Agents only. Edo's own stacks carry no mark, so `lease` never touches them |
| **No daemon** (CLI plus one launchd job or systemd unit per lease) | Readiness, quiet, call holds and owner-source subscriptions need one long-lived process; systemd alone would cover only Linux |
| **`lease run` in `lease.slice` on Linux** | It would move test runs out of T3's memory cap for nothing: a call should die with its agent |
| **A SQLite registry** | The journal is the reducer's input, so a replay is a DST run for free; a few hundred leases need no queries |
| **The Academy split** | Not in the plan (Edo). Nothing here needs it: production never reads `lease.toml` |
