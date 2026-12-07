# Lane B: the core model, the plugin boundary, speed and correctness

Goal: find the first-principles core for `lease`, a machine-level, project-agnostic tool through which agents get, use and release reserved computation on one machine (macOS and Linux). This lane covers the state model and its invariants, the plugin boundary, the owner abstraction below T3, speed, and how to prove it correct. It builds on `findings/prior-art.md` and does not repeat it. It reads the prior art at the source or spec level.

Labels: **read** means I read it in the source, spec, man page or SDK header named. **measured** means I ran it on this Mac today (load average 4.4 on 12 cores) or it was counted in `findings/`. **inferred** means my reasoning from read or measured facts. **guess** means a number or judgment that nobody has measured yet.

## 0. The answer on one page

1. **The state model is Kubernetes' owner references, not etcd's TTL.** A lease is a dependent with a set of references. Each reference points at an owner, a holding lease or a live call. The lease lives while any reference is alive. The owner's phase decides how far it winds down: active keeps it, dormant sheds it, ended deletes it, and unknown counts as active. That is the whole release rule. Holders, `createdBy`, `pending`, `reclaimable` and `checkoutMissing` from v1 become references or provider phases.
2. **Reconcile on levels, not edges.** Events only say which lease to look at again. Every decision reads current facts under the single writer, just before it acts, and checks again whether the facts changed. That is the Kubernetes GC's fresh lookup and UID precondition, and Ryuk's creation guard. It removes v1's durable inbox, `pending` lists and stale-event logic. Each object carries a mark that names its lease, on the object itself (a Docker label, a Linux cgroup, a macOS environment nonce, a path under the lease's folder). So the world can always be read back against the journal after a crash.
3. **Owners come from plug-ins.** The core sees an owner as an opaque URI, such as `t3:thread/<id>#agent/<id>`. A provider process for the scheme answers one question: `phase(owner) ∈ {active, dormant, ended, unknown}`. T3 is one provider, written outside the core. The core ships two of its own: `proc:` (an owner process, ended at exit, as with Ryuk and portserver) and `call:` (one `lease run` connection). A paused agent is handled the way Kubernetes handles any owner object: it is alive while its record exists and says so. It never has to send a heartbeat.
4. **Recipes are data.** Each repo keeps one versioned file, `lease.toml` with `lease = N`, which the core reads at the requester's commit and freezes into the lease. Teardown never runs recipe code. An optional `plan` command (one-shot JSON over stdio) covers computed plans. An `external` step covers a repo's own runtime CLI. Only six core primitives touch the machine: proc, port, dir, container, cached job and probe. Built-in kinds (pg, docker VM, browser) are recipes in the same format, shipped with the core.
5. **Use one compiled binary with a host adapter for each OS.** A Go binary took 3.6 ms to start and a unix-socket round trip took 6 µs; `node -e 0` took 28 ms (all measured). The macOS adapter uses launchd, kqueue and an environment nonce. The Linux adapter gives each leased process group its own systemd transient unit in `lease.slice`, so it gets a cgroup, `cgroup.kill` and pidfd.
6. **Prove it with deterministic simulation of the real reducer.** Write the core as `step(state, input) → (state, effects)` behind a fake world. Then a seeded random driver can inject Sieve's three perturbations (stale, unobserved and intermediate states), daemon crashes between any two effects, pid reuse and providers that answer `unknown`. It checks every invariant after every step, and liveness once the run goes quiet. That catches every failure class in REPORT §5 for about 1.5 to 2 kLOC of harness (guess). A small real-OS crash suite and the incident replays from v1 stay. TLA+ is optional and P is not needed.

## 1. Ownership and cleanup: what the prior art actually does

| System | Mechanism (read at source or spec) | What `lease` takes |
|---|---|---|
| **Kubernetes GC** (`pkg/controller/garbagecollector/garbagecollector.go`) | `attemptToDeleteItem` first fetches the dependent live, because "the graph could lag behind the real status". A UID mismatch means the dependent is gone, and nothing is deleted. Each owner reference is sorted as *solid*, *dangling* or *waitingForDependentsDeletion*. Dangling means a live GET returned NotFound or `owner.GetUID() != reference.UID`, and the result goes into an absent-owner cache. `case len(solid) != 0`: the item is kept and only the dangling references are removed. Only with no solid owner does it delete, with the propagation policy taken from the item's own finalizers (orphan, foreground, background). The docs say a dependent is deleted "once all owners are verified absent" (read). | (a) The ownership edge is stored **on the dependent**. (b) **One solid reference keeps it.** (c) Absence is **verified fresh** before a delete, never taken from a cache of presence. (d) Identity is a **UID, never a name**: an owner recreated under the same name is a different owner. |
| **etcd lessor** (`server/lease/lessor.go`) | `Revoke` deletes every attached key in one transaction ("needs to be in the same backend transaction with the kv deletion"). On a leader change, `Promote(extend)` renews "the TTL of all lease to extend + previous TTL". A demoted lessor sets expiry to forever. `Renew` on an expiring lease waits on `revokec`, so a revoke cannot be undone (read). | **Uncertainty only ever extends a lease, it never shortens it.** When the authority changes or is unsure, etcd pushes every expiry out. So `unknown` counts as active. Attach-and-revoke-all is the right *shape*, but etcd's TTL heartbeat is the wrong *liveness signal* for agents that pause. |
| **Testcontainers Ryuk** (`moby-ryuk/reaper.go`) | Clients register label filters over TCP and the reaper ACKs each. It prunes only after the last connection has been gone for a reconnection timeout. It skips any matching resource created after `now + RetryOffset`, because it is "not safe to remove a container which was created after" the prune began. Removal runs in the order containers, networks, volumes, images, with `RemoveVolumes: true`, and "not found" counts as removed (read). | Label filters as the mark. The **creation guard**. Ordered, idempotent removal. Ryuk's liveness (one socket plus a timer) fits only `call:` owners. |
| **Nomad task drivers** (plugin docs) | `StartTask` returns a `TaskHandle`, which holds "the required information for the task driver to reattach". Its opaque `DriverState` and `Version` let "a newer driver recover tasks created by an older version". On restart the client calls `RecoverTask(handle)`, and an error marks the task "lost". The client and driver "can restart without affecting running tasks" (read). | The core keeps a per-resource **handle** (identity plus mark) that a new daemon version can re-adopt. Its version field is migrated forward. |
| **Nomad `disconnect`** | With `lost_after`, a client that misses heartbeats becomes "disconnected", and its allocations become `"unknown"` rather than `"lost"`, "a holding state while Nomad waits for the client to return". `reconcile` then picks a winner when the client comes back (read). | A **first-class `unknown` state that holds rather than kills**. `lease` has no replacement allocation, so `unknown` simply keeps the lease. |
| **systemd** (`systemd.scope(5)`, `systemd.kill(5)`) | A scope manages "externally created processes" and has no main process: "all processes in the scope are equivalent". `KillMode=` "Defaults to control-group": "all remaining processes in the control group of this unit will be killed on unit stop" (read). Since Linux 5.14, `cgroup.kill` SIGKILLs a whole cgroup tree and handles concurrent forks (read, kernel patch series). | On Linux, **the containment unit is the cgroup**. A process can leave a process group but not its cgroup, so the escaped-process problem and nonce scanning go away. It also explains the T3-restart kills: a service's stop kills its whole cgroup, so leased processes must sit in **their own units**, never in the cgroup of T3 or of the daemon (inferred). |
| **macOS kqueue** (SDK `sys/event.h`, `man kqueue`) | `NOTE_EXIT` and `NOTE_FORK` exist. "NOTE_TRACK, NOTE_TRACKERR, and NOTE_CHILD are no longer supported as of 10.5" (read). | macOS cannot follow a process tree in the kernel. Containment there stays **an inherited environment nonce, read through `KERN_PROCARGS2`, plus a (pid, start-µs) stamp**, as v1 has it. The host adapter hides the difference. |

### 1.1 The minimal state model

```
OwnerURI  = "<scheme>:<opaque>"         // t3:thread/…#agent/…, proc:<pid>@<startUs>, call:<conn>
Phase     = active | dormant | ended | unknown
Ref       = { to: OwnerURI | lease:<id>; role: owner | hold }   // exactly one role=owner per lease
Lease     = { id, refs: Set<Ref>, spec: FrozenPlan, desired: run | stopped,   // desired=stopped only by pressure
              resources: Resource[], epoch: u64 }                             // epoch bumps on any refs/use change
Resource  = { kind: proc|port|dir|container|job|external, handle: Handle, mark: Mark }
Handle    = proc (pid, startUs, cgroupId?) | port n | dir realpath+dev+ino | container id | external {status argv, json}
Mark      = lease id, written on the object at birth: cgroup lease-<id>.* | env LEASE_MARK | label lease.id | path <root>/l/<id>/
```

The phase of a reference: an owner reference takes `provider.phase(o)`, with `unknown` mapped to `active`. A lease reference is `active` while that lease runs, `dormant` while it is stopped or shed, and `ended` once it is deleted. A `call:` reference is `active` while its connection is open and `ended` after that.

`want(l) = max over refs(l)` in the order `active > dormant > ended`. That gives the grade: **active** means run (or stay stopped when memory pressure asked for it), **dormant** means shed, **ended** means delete. Rights are separate from liveness. Only the owner reference's own principal, or one above it in the provider-declared tree, may remove the owner reference or ask for a grade. A holder may only drop its own hold.

### 1.2 Invariants, stated precisely

Safety (must hold in every reachable state, crash states included):

- **S1 Mark before effect.** Every object the core creates carries its lease's mark from its first instant: the label in the create call, the cgroup or nonce at `exec`, the path under `<root>/l/<id>/`. The journal records the intent before the syscall that creates the object. So every marked object in the world has a lease in the journal, or a lease dir holding an `owner` file (that covers power loss, where the journal tail may be lost).
- **S2 Destroy only by verified identity.** Every destructive effect targets one object by kernel identity. In the same single-writer step, just before acting, the core checks again that the object still has that identity and still carries `mark(l)`: start time plus cgroup or nonce, the label, or realpath, `st_dev` and the prefix. No API anywhere takes a name, pattern or port as a destruction target.
- **S3 Nothing is destroyed while in use.** `delete(l)` runs only if, in a set of facts read *after* the last change to `epoch(l)`, every reference of `l` has phase `ended`. `shed(l)` runs only if no reference is `active`. In both, an `unknown` answer counts as `active`. If the epoch changed between the read and the act, the core does nothing and looks again (Kubernetes fresh lookup plus UID precondition, Ryuk's creation guard).
- **S4 An ended owner stays ended.** A provider may report `ended` only when that is irreversible for that URI. A thread that comes back is a new URI, or else it was only ever `dormant`. Errors, timeouts, version mismatches and ambiguous answers report `unknown`, never `ended` (etcd `Promote`, Nomad `unknown`).
- **S5 Unique claims.** Each port number in the band, each singleton key and each `(owner, name)` belongs to at most one lease that is not yet deleted.
- **S6 Ready means mine.** `ready` is reported only if every probed listener belongs to an object carrying `mark(l)` (v1 I4, kept).

Liveness (each must eventually hold, with no clock):

- **L1 No leak once the owner is gone.** If every reference of `l` is `ended` and the providers answer, then by the end of the next reconcile pass that touches `l`, no object marked `l` exists and the journal records `l` as deleted. That is eventually stable reconciliation, the property Anvil verifies for Kubernetes controllers. An owner that never ends is not a leak by definition. Pressure handles it, by stopping, never deleting.
- **L2 Crash convergence.** After a crash at any point, the first reconcile pass makes the journal and the world agree. A marked object with no live lease record is destroyed only if the owner recorded in its mark has `ended`. Otherwise it is adopted.
- **L3 No wait on the dead.** Every acquire returns ready, or a cause, within its deadline. A queue ticket or slot is tied to a live connection or a kernel lock, never to a process that has already died.

These nine replace v1's I1 to I15. Each v1 invariant is either one of them, a type rule (v1 I10's socket paths, I13's "no pid in an agent owner") or a Mac or work-repo detail that moves into a recipe or provider (inferred, checked row by row in §6).

## 2. The plugin boundary

### 2.1 What the prior art teaches

- **Terraform** (`resource-instance-change-lifecycle.md`, plugin protocol page): versioned gRPC, where "minor versions of the protocol are additive" and major versions are the break. `UpgradeResourceState` lets a new provider read state an old one wrote, because "Terraform Core has no access to older schema versions". Strict consistency rules apply between plan and apply (read). Its flaw for us: **the provider performs its own deletes**, so destroying anything needs the plugin code that made it. That is exactly the failure v1 calls sandbox-F10, where lifecycle code lives in app branches.
- **go-plugin**: the host launches the binary, which prints one handshake line `CORE|APP-VERSION|unix|/path|grpc` to stdout (read). Simple, but gRPC plus a codegen toolchain is too heavy for repo authors (inferred).
- **CSI**: CreateVolume "MUST be idempotent", and the CO-generated `name` is the idempotency key. DeleteVolume of a missing volume replies OK. `ABORTED` means "an operation pending for the specified volume". There is an Identity service with `GetPluginInfo`, `GetPluginCapabilities` and `Probe` (read). → Idempotency keys, delete-of-missing as success, and an explicit in-flight conflict code.
- **Nomad drivers**: a persisted opaque handle with a version, and `RecoverTask` (read). → Re-adoption across daemon upgrades.
- **MCP / LSP**: JSON-RPC over stdio, with an `initialize` exchange of protocol version and capabilities. "If the server supports the requested protocol version, it MUST respond with the same version. Otherwise … another protocol version it supports". Shutdown closes stdin, then SIGTERM, then SIGKILL (read). → The right weight for long-lived plug-ins that anyone can write in any language.

### 2.2 Recommendation: four contracts, each where it belongs

| Contract | Who writes it | Runs where | Shape | Versioning |
|---|---|---|---|---|
| **Primitives** (proc, port, dir, container, job with content-keyed cache, probe) | core | in-process | Go code behind the host adapter | internal |
| **Recipes** (built-in pg, docker-vm, browser; each repo's own) | core, and each repo in `lease.toml` | **declarative file**, read by the core at the requester's commit; optional `plan = ["cmd", …]` run **out-of-process, one-shot**, JSON in and a Plan out | a DAG of primitive steps, env templates, probes and content-key inputs | `lease = N` in the file. Minors are additive, and the core reads every major it ever shipped, upgrading old ones *inside the core* (Terraform's `UpgradeResourceState` turned around, since recipes are data). A file that needs a newer core fails closed with `next: upgrade lease`. The plan is frozen into the lease, and **teardown never reads the recipe**. |
| **External runtime step** (a repo's own sandbox CLI) | repo | out-of-process verbs (`up`, `stop`, `purge`, `status`) with a JSON machine output | one step kind inside a recipe | a `machine: N` field in its JSON. The core still owns the mark (nonce or cgroup). If the verbs fail from every checkout, deletion falls back to destroying by mark (S2). |
| **Owner providers** (T3, others) | the agent platform | **out-of-process, long-lived, stdio JSON-RPC**, supervised by the daemon | `initialize{protocol:"lease-owner/1", schemes}`; `phase(owners[]) → [{owner, phase, parent?, why}]`; notification `changed(owners[])`, which is a hint only | MCP-style negotiation. A dead provider means `unknown` for its scheme. |

Why recipes are not Terraform-style providers: S2 must live in the core. A plug-in that can destroy things can destroy someone else's. Every destructive action is therefore a core primitive working on marked identities (inferred). Six primitives cover what REPORT §3 asks for. Postgres is dir-from-template plus proc plus pg probe. A Docker stack is container or compose by label. The VM is an external step holding the shared `system` lease. A browser is a proc from a pinned cache dir. The evidence-gated kinds lane decides the exact list.

An illustrative recipe (all names invented):

```toml
lease = 1
[recipe.db]
use = "pg"                          # built-in recipe, shipped with the core in this same format
major = 16
extensions = ["vector"]
template = { inputs = ["db/migrations/**", "db/seed.sql"], build = ["./scripts/db-migrate"] }
[recipe.web]
needs = ["db"]
proc = ["pnpm", "dev", "--port", "$PORT"]
ready = { http = "/health" }
env = { DATABASE_URL = "${db.url}" }
```

## 3. The owner abstraction below T3

### 3.1 How comparable systems tie a resource's life to a client

| System | Liveness signal | Paused client for hours | Verdict for agents |
|---|---|---|---|
| etcd | keepalive stream against a TTL (read) | lease expires and its keys are deleted | wrong: it reaps paused agents (inferred) |
| Nomad | client heartbeats; `lost_after` gives `unknown` (read) | `unknown`, and allocs keep running until `lost_after` runs out | the `unknown` state is right; the timer is not |
| Ryuk / portserver | a TCP connection plus a timeout; owner pid death (read) | the socket dies with the shell, so it is reaped | right only for `call:` and `proc:` owners |
| **Kubernetes** | **the owner object exists with that UID** (read) | the owner object still exists, so the dependent is kept | **right**: no heartbeat, liveness is a durable record |

### 3.2 The interface

- **Identity comes from the environment, with no RPC on the hot path.** Whatever launches an agent sets `LEASE_OWNER=<scheme>:<opaque>`. Under T3 that is T3 itself, or the per-Bash-call hook that v1 already has, which adds the helper agent id. The CLI passes the string through unparsed. With no `LEASE_OWNER`, only `call:` leases (scope = one command) and explicit `--owner proc:<pid>` leases are allowed. A wrong guess about ownership is the failure this tool exists to prevent, so the core never guesses (inferred).
- **The provider answers phases from durable facts.** `phase` must come from the platform's durable record, never from a process. The T3 provider reads T3's state: an open thread, paused or not, is `active`; a settled thread is `dormant`; an archived or deleted one is `ended`; T3 down or a changed schema is `unknown`. A paused agent with no process and no turn is still `active`, because its thread record is open. Nothing has to check in.
- **The provider turns edges into levels.** Some facts are only events, such as a helper ending (a SubagentStop hook). The provider persists them and from then on answers `ended` for `t3:…#agent/<id>`. The core never needs a durable inbox.
- **Trees live in the provider.** The provider returns the *effective* phase, already combined with the root's (a root's settle makes its builders `dormant`, its archive makes them `ended`). It may also fold in "this owner's checkout is gone". The core stays tree-agnostic. `parent` is returned for one purpose only: deciding who may alter a lease.
- **Built-in providers:** `proc:` (kqueue `NOTE_EXIT` or a Linux pidfd, plus a start-time stamp) and `call:`. That makes `lease` useful for any non-T3 agent from day one, with Ryuk semantics (inferred).

## 4. Lightweight and fast

### 4.1 Baselines that `lease` must beat (from `findings/`, measured)

| What agents do today | Cost |
|---|---|
| Time to a usable test DB | median 5 DB tool calls and 1.2 min (p75 4.0 min), a lower bound (postgres.md) |
| eve `sandbox up --pg` / `--pg --seed` | median 27 s / 89 s. An APFS clone of a seeded pgdata took 0.25 s plus a 0.36 s start (postgres.md) |
| Readiness waits | 1,191 waits, 523 min. Median 6.7 s, p90 65 s per wait. 559 starts with a fixed sleep, median 2 s (procs_ports-2.md) |
| Process management per server-starting session | median 6 Bash calls, p90 22 (procs_ports-2.md) |
| `colima start` | median 17 s, max 69 s, 75 starts (docker.md) |
| A hook on every Bash call with no shell prefilter | 0.24 to 0.34 s (REPORT §9) |

Runtime costs measured today on this Mac (python `perf_counter`, 15 to 20 runs, load 4.4): `node -e 0` median 28.4 ms, `python3 -I -S -c pass` 23.9 ms, a Go binary 3.6 ms, `/bin/sh -c true` 3.7 ms, and a unix-socket JSON-line round trip of 5.7 to 6.3 µs between Go processes. The Node and Go numbers are startup only, so a real CLI adds its own work on top (guess: 1 to 3 ms in Go).

### 4.2 Shape

- **Daemon, single writer.** I agree with v1 §12.1. The event sources (kqueue or pidfd, provider streams), FIFO queues and kernel-held sockets need one long-lived process anyway. File locks give neither order nor holder names. Make it **crash-only**: a restart *is* recovery (reconcile everything), so the recovery path runs on every upgrade and does not rot. Use **socket activation** (launchd `Sockets`, a systemd `.socket`) so a CLI never races the daemon's start.
- **The journal is the truth and the in-memory state is a fold over it.** Use one append-only file, where one record is one atomic decision, plus a periodic snapshot. That removes v1's torn two-record cases, such as "between the two records of a hold". Most entries need no fsync: a daemon crash keeps the page cache, and a power loss also kills every process, so S1's marks rebuild the rest (inferred). Use fsync only for entries that come before a delete. The CLI and the hook read the snapshot for read-only questions while the daemon is down.
- **One static binary** for the CLI, the daemon, the hook and the OS helper, cross-compiled for `darwin/arm64` and `linux/amd64`. Go is on this Mac (`/opt/homebrew/bin/go`), and so is Rust. A Swift helper does not run on Linux, so it is ruled out.

### 4.3 Targets (each to be checked against `benchmark-checklist` once built)

| ID | Metric | Target | Baseline it beats |
|---|---|---|---|
| T1 | `lease` overhead on an acquire: wall time minus the resource's own time-to-first-successful-probe | p50 ≤ 20 ms, p99 ≤ 150 ms at load ≤ 2× cores | 2 s fixed sleeps, 6.7 s median waits |
| T2 | Repeat `get` of a ready lease (idempotent hit, re-probe included) | p50 ≤ 10 ms | 5 to 6 calls per session |
| T3 | Read-only calls (`ls`, `env`, `why`) | p50 ≤ 10 ms; ≤ 50 ms with the daemon down | `ps`/`lsof` ownership audits |
| T4 | Hook per Bash call | p50 ≤ 5 ms, p99 ≤ 20 ms | 240 to 340 ms |
| T5 | Postgres from a warm template | 1 call, p50 ≤ 1 s | 5 calls, 1.2 min |
| T6 | Detecting readiness | ≤ 100 ms after the service is ready (probe backoff 10 ms rising to 100 ms, or a listen or log event) | polling loops |
| T7 | Idle cost | 0 timer wakeups when nothing changes (the cap sampler runs only while a capped process lives); RSS ≤ 50 MB (guess) | none |
| T8 | Agent calls to clean up | 0 (owner phases do it) | 52 of 73 Postgres sessions stopped by hand, 21 leaked |
| T9 | Daemon restart or upgrade | 0 leased processes restarted; reconcile of 200 leases ≤ 1 s (guess) | T3 restart killed everything (19 Nov) |

## 5. Proving correctness

The failure classes in REPORT §5, and what catches each:

| Class (REPORT) | Caught by |
|---|---|
| Kills by name or port, pid reuse (5.1) | **Structure**: no API takes a name (S2), so there is nothing to test beyond the identity check. Plus a property test that forces pid reuse in the fake world |
| Tests against someone else's server (5.2) | S6 in simulation, with foreign listeners injected |
| Cleanup of something paused or in use: turn end, unknown T3, settle then reuse, release while held (5.1, 5.4) | **DST with Sieve perturbations**: stale provider answers, missed `changed` hints, phases reordered, `unknown` storms. S3 is checked after every step |
| Leaks after the owner is gone (5.3) | **L1 at quiescence** in DST: end every owner, run until quiet, assert no marked object remains in the fake world |
| Crash halfway through a transition, records that lie (5.3) | DST crash injection between any two effects, then L2. Plus the real-OS SIGKILL fault points from v1 §11 (a Jepsen-style suite, kept small) |
| Global state mutations (shared VM stop, Docker context) (5.1) | Structure: no primitive mutates global state. The VM is a shared `system` lease with holds |

**Method:** write the core as a pure `step(state, input) → (state, effects)` reducer, with every OS and provider call behind an interface (the functional core and imperative shell, which is what TigerBeetle's VOPR relies on). TigerBeetle stubs "the clock, network, and disk operations", runs from "a seed number and the Git commit" to "perfectly reproduce any bugs", and keeps assertions on in production (read). Sieve found 46 bugs in 10 Kubernetes controllers with exactly the stale, unobserved and intermediate-state perturbations above (read, OSDI '22). Anvil verified eventually stable reconciliation in Verus (read, OSDI '24), but that needs Rust plus proofs, which costs too much here (inferred). A TLA+ or Quint model of the reference and phase protocol (about 150 lines, guess) is optional. The DST harness already checks the real code, so write the model only if the protocol grows past §1.2. The v1 incident replays and the `release.log` replay stay as regression tests. A literal journal replay through the reducer is free under this design.

## 6. Against the current v1 design (§2 to §5, §12)

**Already right, keep it:** the thread is the owner, never a process or account (I13), and a turn end decides nothing. No TTL and no grace timer. `unknown` keeps. The (pid, start time) stamp plus a nonce, with one `signal()` path (I2). A single-writer daemon under the OS supervisor, with processes in their own sessions (5.1). Plans as frozen data, with teardown never running recipe code. Writing the intent before acting, and idempotent per-kind actions (4.2, 4.3). The creation guard (3.4). A port band outside the ephemeral range, with sockets held until spawn. The `socketDir()` type. The mine check (I4). Property tests, fault injection and incident replays (11).

**Change:**

1. **Coupling.** `Owner` hardcodes T3 threads, Claude sessions and `human "edo"`. `decide` rows 7 to 13 name T3 states. `runtime.kind` is `"eve" | "gtm" | "check-demo"`. Then there are `com.example.lease`, `pins.toml`, `who: "edo"` and the work repos' reserved ports. That breaks the brief's project-agnostic and below-T3 rules. → Use opaque owner URIs and provider phases (§3), a generic `external` step, and reserved ports and pins as config or a `pin:` provider.
2. **Mac only.** launchd, a Swift `lease-sys`, kqueue and `KERN_PROCARGS2` are the whole plumbing, and Linux is now required. → Add a host adapter. On Linux, cgroups per transient unit remove nonce scanning and make stops exact (`cgroup.kill`). They also answer the U0-f question, because leased units are never in T3's cgroup (inferred).
3. **Runtime.** A Node CLI (28 ms cold, measured) plus a Swift helper → one Go or Rust binary (3.6 ms, measured). §12.1's reasons against option E (porting the TS logic, a shell guard that can't read SQLite, a Go hook edge) no longer hold once the core shrinks, the hook is the same binary and Linux matters.
4. **Edge-triggered machinery.** The durable inbox, `pending` lists, `intent` re-decision and stale-event journaling → level-triggered reconcile with the epoch check of S3. Events become hints.
5. **Too many concepts.** `Owner` (4 kinds), `Holder` (3), `Hold`, `heldBy`/`uses`, `createdBy`, `reclaimable`, `checkoutMissing` and a 14-row `decide` → one `refs` set, four phases and `want = max`. `--for root` becomes an owner reference to the root plus a hold by the creator.
6. **Three recipe mechanisms** (built-in TS modules, `node <script> plan` jobs, runtime manifests) → one versioned data format plus an optional `plan` command plus an `external` step.
7. **Storage:** JSON per lease plus a symlink index → a journal plus a snapshot, with one record per decision.

## For the architects

1. Model ownership as Kubernetes owner references: refs stored on the lease, one live ref keeps it, and owner absence is verified fresh by identity (UID), never by name.
2. Owner liveness is a durable record's phase (active, dormant, ended, unknown), never a heartbeat. `unknown` counts as active, and `ended` must never be undone for the same URI.
3. The core sees owners only as opaque URIs from `LEASE_OWNER`. T3 is an out-of-process stdio JSON-RPC provider, and the core ships `proc:` and `call:`. With no owner, only per-command leases.
4. Every object carries its lease mark from birth (label, cgroup or nonce, path), and destruction happens only by kernel identity re-verified in the same writer step. No name, pattern or port API exists.
5. Decisions are level-triggered. Events are hints, and the journal is a fold the world can be checked against after any crash.
6. Recipes are versioned data in each repo (`lease = N`, minors additive, every major readable forever), frozen into the lease. Teardown never runs repo code, and only core primitives destroy.
7. On Linux each leased process group gets its own systemd transient unit (cgroup, `cgroup.kill`, pidfd). On macOS it gets an env nonce plus a µs stamp plus kqueue, behind one host adapter.
8. Ship one compiled binary for the CLI, daemon and hook, targeting ≤ 20 ms of overhead per acquire, ≤ 5 ms per hook call and zero idle wakeups (Go measured at 3.6 ms startup, Node at 28 ms).
9. Write the core as a pure reducer so seeded deterministic simulation (stale, unobserved and intermediate states, crashes between effects) checks S1 to S6 at every step and L1 to L3 once a run goes quiet.

## Sources

- Kubernetes GC source: https://github.com/kubernetes/kubernetes/blob/master/pkg/controller/garbagecollector/garbagecollector.go ; docs: https://kubernetes.io/docs/concepts/architecture/garbage-collection/
- etcd lessor: https://github.com/etcd-io/etcd/blob/main/server/lease/lessor.go
- Ryuk: https://github.com/testcontainers/moby-ryuk/blob/main/reaper.go
- Nomad drivers: https://developer.hashicorp.com/nomad/docs/concepts/plugins/task-drivers ; disconnect: https://developer.hashicorp.com/nomad/docs/job-specification/disconnect
- Terraform: https://developer.hashicorp.com/terraform/plugin/terraform-plugin-protocol ; https://github.com/hashicorp/terraform/blob/main/docs/resource-instance-change-lifecycle.md ; go-plugin: https://github.com/hashicorp/go-plugin/blob/main/docs/internals.md
- CSI spec: https://github.com/container-storage-interface/spec/blob/master/spec.md
- MCP lifecycle: https://modelcontextprotocol.io/specification/2025-06-18/basic/lifecycle
- systemd: https://www.freedesktop.org/software/systemd/man/latest/systemd.scope.html ; https://www.freedesktop.org/software/systemd/man/latest/systemd.kill.html ; cgroup.kill: https://lore.kernel.org/all/20210429120113.2238065-1-brauner@kernel.org/T/
- macOS: local `man kqueue` and SDK `sys/event.h`
- TigerBeetle VOPR: `docs/internals/vopr.md` (GitHub API) ; Sieve: https://www.usenix.org/conference/osdi22/presentation/sun ; Anvil: https://www.usenix.org/conference/osdi24/presentation/sun-xudong
- The benchmark source is in the session scratchpad `laneB-bench/main.go`. It was built and run locally, and its server process was stopped afterwards.
