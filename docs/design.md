# `lease`, the ideal design

Goal: the final, buildable architecture of `lease`, a machine-level, project-agnostic tool through which agents, and the sandboxes they drive, request, use and release reserved computation on Edo's MacBook and his Linux OVH box. Production and the cloud fixer never run it (§9.3).

Labels: **measured** means run, read in code or in a report in this folder (`experiments/E1` to `E6`, `proofs/P1` to `P5`, `runtime-measurements.md`, `ovh-facts.md`, lanes A to D, `review-1.md`), or counted. **documented** means a primary source says so. **inferred** means reasoned from measured facts. **guess** means nobody has measured it. The 29 Nov design is v1. This revision fixes every finding of review 1 (§13 maps each to its fix), folds in proofs P1 to P5 (`proofs/RESULTS.md`) and Edo's rulings of 30 Nov, and ends with the build plan (§14).

The one idea: **`lease` grants, it does not wrap.** A lease is a folder, some ports, a mark and a containment unit, owned by one opaque owner. A project's runtime runs inside that grant and keeps all its state in the lease's folder. So deleting a lease never needs the project's code: the core stops its unit and removes its own folder.

**On agent machines, all resource management lives in `lease`; none of a project's code decides anything there.** eve's and gtm's dev sandboxes pick no ports, take no locks, keep no registry, spawn nothing themselves, gate on no slots or memory, tag no owners, sweep no strays and run no Postgres lifecycle. They are thin clients: a recipe that launches them inside a grant, and a five-method runtime API through which they take every port, process and cluster (§5.4). Coupling runs one way. The core holds no eve, gtm or company name.

**eve has two officially supported paths; gtm has one.** On agent machines eve's dev sandbox takes every resource from `lease`. Production, the cloud fixer and lease-less laptops run eve's own mechanism, which moves as is behind one seam in eve and stays documented and tested, with the parity and fixer gates on every change to it (§5.4, §9). Neither production nor the fixer runs `lease`. gtm's sandbox is agent-only, so its own mechanism is deleted and gtm is a pure client. Agents use eight verbs (§4); the sandboxes use the client API (§5.4).

The lifecycle is on demand, with no lifecycle timer. Nothing runs before something asks. Everything stops when no owner or holder needs it: leased processes, containers, the Mac's container services and builder, Postgres clusters, and the daemon itself. Every stop is triggered by an event. The only clocks bound one operation: a step's `ready_within`, a hook's `stop_within`, a command's `--max`, the queue head's window on new light calls (`LightWaitMax`, 30 s), a quiet call's hold (`QuietHoldMax`, 30 min), and the queue head's wait before the machine drains for it and the drain itself (`QuietDrainAfter` and `QuietDrainMax`, each `QuietHoldMax`) (§4.4). One OS floor sits beside them: on the Mac the daemon lives at least 1 s after its launch, because launchd delays the relaunch of a job that exits sooner (P5). One sampler runs while any call is open, and only then: no OS event says what a call used, so it reads the machine's CPU and each running call's once a second and records them (§4.4). A quiet hold's reserve admits by the CPU each run recorded, and every new run from outside running calls by the memory it recorded (§4.4).

**Owners no source can answer: the one idle bound (§5.3; Edo, 11 Dec).** An owner whose scheme no configured source serves, such as `builder:x`, `agent:x` or a bare `thread:…` an agent set by hand, or whose source reads its record and finds no such owner (`lease-t3`: no such thread in T3's record, or not a `t3:thread/` form), is never read ended, so its leases would live until removed by hand: on 11 Dec the Mac held 13 such leases and OVH, among others, 4 Daedalus leases of 65 GiB. So a `get` as such an owner is refused, `refused: owner builder:x: no owner source serves "builder", so nothing would end its lease with it; next: LEASE_OWNER=t3:thread/$T3CODE_THREAD_ID, …`, naming the first `[owner] from` form a source serves, once every source is up to say so; `call:` owners, which end with their call, are never refused. `lease doctor` lists each existing such lease as a `fix`, with its owner, why and how long it has sat unused. And where `[owner] acting` names a scheme, the daemon reads such an owner ended, in an owner batch, once every lease it owns has sat unused `UnansweredIdle` (72 h), none is held by a call or another owner, and no call of its is open: the core sheds its leases, and deletes them at a second read in a later batch (I5), as for any ended owner. It is the one bound on a lease's life that is not an operation's, recorded here as the exception to the rule above, and it runs only in batches other events start, so no timer wakes for it. A source's `absent` (`PhaseAnswer.Absent`, within `lease-owner/1`) says the record was read and has no such owner; a record it could not read never sets it.

The bound, from the history of both machines, 5 Dec 14:14 to 11 Dec 15:28 (Mac 22,239 lines over 347 owners, OVH 28,061 over 146). History has no lease id on a use (it logs a run's and an exec's owner, and only refused gets), so each gap is an owner's: the time from the end of one of its calls to the start of its next, which bounds how long any of its leases sat unused before that use from below.

| Gaps, from one call to the owner's next | ≤ 1 h | 1–6 h | 6–12 h | 12–24 h | 24–48 h | 48–72 h | 72–96 h | > 96 h | longest |
|---|---|---|---|---|---|---|---|---|---|
| Mac, `t3` owners (9,842) | 9,755 | 66 | 12 | 7 | 1 | 0 | 0 | 1 | 144.6 h |
| OVH, `t3` owners (677) | 670 | 3 | 2 | 1 | 1 | 0 | 0 | 0 | 26.0 h |
| Mac, owners no source answers (55) | 52 | 3 | 0 | 0 | 0 | 0 | 0 | 0 | 3.5 h |
| OVH, owners no source answers (1,055) | 1,043 | 12 | 0 | 0 | 0 | 0 | 0 | 0 | 3.8 h |

Between one exec and the same owner's next, the longest gaps were 49.1 h (Mac, `t3`), 26.4 h (OVH, `t3`), 0.9 h (Mac, no source) and 9.3 h (OVH, no source). The one gap past 96 h, 144.6 h, is a thread whose five leases, unused 145 to 186 h on 11 Dec, it never used again: it made new ones. The leases of owners no source answers had sat unused 6.0 to 59.3 h on the Mac and 4.5 to 67.5 h on OVH on 11 Dec. 72 h is 1.5 times the longest gap after which any owner came back to its leases, 49.1 h, and 7.7 times the longest of an owner no source answers, 9.3 h: no lease in this history that was used again would have been removed. The refusal also means an owner no source answers makes no new lease, so after this release such a lease is one made before it, or by a `t3` owner whose thread T3 never recorded.

The example recipes are real files in `recipes/`. Each parses with Python's `tomllib` (measured).

---

## 0. What changed from v1, and why

| v1 (29 Nov) | This design | Why |
|---|---|---|
| Wraps eve and gtm through a machine interface, nonces and a legacy mode; their own arbitration stays | On agent machines the dev sandboxes take every resource from `lease`. eve keeps its own mechanism behind one seam as a second supported path for production, the fixer and lease-less laptops; gtm's is deleted | One arbiter on agent machines (lane D); production and the fixer unchanged; gtm's sandbox is agent-only (Edo's rulings) |
| 13 resource kinds, a router, a Docker socket proxy, cache stores, disk reclaim, pins | Three primitives (process tree, port, folder), two kinds (`pg`, `container`), recipes and a 5-method client API | Lane A's bar: nothing else has a recurring, harmful failure behind it |
| One shared Docker VM on the Mac (Colima), stopped after a grace | Apple `container` on the Mac, one small VM per container; native Docker on Linux | 18 MiB idle against 1,145 MiB, memory and disk back at removal, 0.28 s start (measured) |
| Postgres from Docker images where no native toolchain fits | Packaged Postgres with pgvector only; one cluster per lease from a content-keyed template cluster | Edo's ruling; eve's tests drop and create fixed-name databases and roles |
| An inherited `LEASE_MARK` variable | A `TMPDIR` path under the lease's folder, plus a closure over parents and process groups | `LEASE_MARK` reached 0 of 35 eve processes; `TMPDIR` plus closure 46 of 46 (E1) |
| A plain run waits on a held quiet call at most 30 s, then runs beside it | A hold keeps new plain runs from outside its tree out for its whole length, at most `QuietHoldMax`; those it kept back run as it ends, before the next quiet call is held | Quiet batches on OVH were disturbed by 2 and 9 plain calls, each let in after 30 s, and another builder's film takes ran beside timed takes (6 Dec) |
| A quiet hold keeps the whole machine | A hold keeps the cores its run's recorded work needs, its 90th percentile in `work.json` rounded up plus one core; runs from outside its tree start beside it while their recorded use fits what that leaves. It keeps the whole machine when its work has no record, when the machine's cores are unknown, or with `--alone` | Between 5 and 11 Dec plain runs waited 36 agent-hours on quiet calls, 20.5 h on the Mac over 385 calls and 15.5 h on OVH over 187, behind timing runs that used one or two of 12 and 24 cores |
| A quiet call waits until the machine empties by itself | The machine drains for a quiet head that has waited `QuietHoldMax`: new plain runs from outside its tree wait until it is held and its hold ends, or until it is refused `QuietHoldMax` later | A timing run waited hours behind long plain runs while new plain runs kept arriving, so the machine never emptied (4 Dec) |
| The memory floor is one check per open: a run is let in while the reading is above the floor, whatever the runs let in just before it will take | Each new run from outside running calls is let in while its recorded peak (`memory.json`) fits in what is available above the floor once the running calls take the rest of their own recorded peaks; a run with no record is let in by the floor alone | On 9 Dec OVH let in about 25 heavy runs, each into a reading taken before the runs ahead of it had grown, and one job was OOM-killed |
| Start, heavy and quiet slots, memory-demand stops, default caps | One opt-in quiet grant; agent-named slots for a unit only the agent knows (I23); a memory floor on admission (I21); each run's CPU use recorded by command; a load stamp; no memory caps | No measured benefit from start slots. On 4 Dec OVH froze for about an hour from memory exhaustion while new runs kept being admitted, so new work from outside running calls now waits below a floor (Edo, 4 Dec, replacing his rule of no memory logic); nothing running is capped or stopped. A CPU-fit queue for heavy work was built and removed on 3 Dec: CPU is shared without loss, so a busy CPU is never a reason to wait (Edo, 3 Dec). Its sampler and record stay for the learning to come |
| A Node daemon, a Swift helper, always running | One static Go binary, socket-activated, exiting when it supervises nothing | Edo's decision (Go); zero processes when nothing is leased |
| Delete runs the repo's teardown | Delete never runs repo code; a recipe's bounded graceful stop runs before every shed and restart | eve's resume marker needs its own `stop` (E5) |
| An owner's `ended` deletes at once | Shed first; delete only on a second fresh `ended` in a later batch; a T3 thread ends when settled | One wrong answer from a plug-in must not wipe data |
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
| Postgres stops by `INT` before any kill; recorded IPC ids reclaimed | review 1, P2 (Mac) | `kern.sysv.shmmni` 32; 13 segments, 8 with `NATTCH 0`, against 5 live postmasters: leaks of killed clusters |
| The listener check reads the members' own sockets | review 1 (Mac) | A libproc scan of every socket (1,526 pids, 1,325 sockets) took 7.6 to 9.0 ms in Python at load 3.6 |
| I8 runs on every reuse; Linux `ListenerOf` reads a netlink `sock_diag` dump of listening sockets | P1 (Mac, Linux VM) | Mac 0.117 ms p50 over 31 members and 70 sockets. Linux `/proc/net/tcp` 4.6 ms p50 at 5,105 machine rows, up to 29.5 ms at 12,389; `sock_diag` 0.26 to 0.34 ms at any row count; 0 errors in 15,000 calls |
| After a kill, delete reclaims the segment and, on the Mac, the semaphore sets keyed inode+1 to inode+7 | P2 (Mac, Linux VM) | Mac 17.11 leaves 1 segment keyed by the data folder's inode (named in `postmaster.pid`) and 7 sets keyed inode+1 to inode+7 (not named there); Linux 17.12 leaves 1 segment. `INT` with 22 clients: 0.12 to 0.23 s, 0 ids left |
| eve's launcher declares `converges = false`; gtm's converges | P3 | eve's rerun over a degraded root wiped home and sign-ins 5/5 in 29 to 43 s; `stop` then `up` kept them 3/3 in 8.4 s. gtm by code: "an up over a running sandbox changes nothing" (ADR 0167) |
| `ready_within` defaults to 600 s | P4 (Mac) | eve's cold start with a seed miss 44.1 to 51.9 s; gtm's documented miss 123.6 s; twice the slowest is 247 s. G1 measured gtm's cold dev seed at 284 to 594 s under load 63 to 220, so pg's `ready_within` param raises its template's bound, up to 3600 s |
| launchd `ThrottleInterval` 1 and a 1 s daemon floor; systemd `StartLimitIntervalSec=0` and `TriggerLimitIntervalSec=0`; an idle check at activation | P5 (Mac, Linux VM) | Defaults: each Mac relaunch waited 10 s; the Linux socket failed at the 6th quick exit. With the settings: Mac 420/420 calls, p50 ≤ 0.7 ms; Linux 480/480, p50 11 to 13 ms. launchd starts the job at bootstrap with no client |
| A T3 restart leaves lease's processes alone | P5, T3's kills emulated from its shipped code | 3/3 per OS: lease child and daemon untouched; a daemon `SIGKILL` leaves the child, adopted at the next call in 10 to 29 ms |
| Databases inside a cluster come from `CREATE DATABASE … TEMPLATE` | E6 | 0.151 s on APFS, 38.5 ms on ext4, against 1.90 s and 0.74 s for CI's fresh build |
| One cluster per lease, cloned from a template cluster | E6-mac, eve's tests | `cp -c` of a 321 MB cluster 2.20 s (2.36 s to ready); eve's `*.postgres.test.ts` run `DROP DATABASE IF EXISTS <fixed> WITH (FORCE)` and `CREATE ROLE <fixed>` (`origin/dev`) |
| Postgres from packages | E6, `ovh-facts.md` | Mac Homebrew 17.11 + pgvector 0.8.7; OVH apt 17.12 + 0.8.7; Homebrew's pgvector exists for 17 and 18 only |
| Apple `container` on the Mac | `runtime-measurements.md` | Idle 18 MiB (OrbStack 645, Colima 1,145); after a 4 GiB job 20 MiB at +0 s (Colima 5.2 GiB at +180 s); start 0.28 s; disk back at +0 s |
| Always pass `--platform` | same | 33.8 GiB for three images with every platform unpacked, 5.3 GiB with `linux/arm64` |
| Stop the builder when the last build ends | same | 671 MiB held after a build, 38 MiB after `builder stop` |
| Probe the published port once, fall back to the container IP | same | Localhost publishing failed with `No route to host`, then worked 7/7; the container IP always worked |
| Separate eve's mechanism behind one seam before anything is deleted | lane D, review 1 | The practice host calls `allocatePorts`, `spawnService`, `startPostgres` and `seedStoreFor` (≈1.8k lines); `academy up` also runs dev `up` on instances 0 and 98 (≈3.9k lines) and executes `owner`, `inventory`, `resume`, `startSlots`, `memory`, `strayInstalls`, `checkoutDrift`; the fixer runs dev's head unpinned, two sandboxes as two users |
| No memory caps; a floor on admission (Edo, 4 Dec) | Edo's rulings, `ovh-facts.md`, the 4 Dec freeze | 33 of 38 OOM kills on OVH were machine-wide; 19 victims were `claude`; on 4 Dec the box froze for about an hour with no OOM kill while runs were admitted however full it was |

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
| `lease` | One static Go binary: CLI, daemon, installer (`lease setup`), spawn shim | Socket-activated: launchd `Sockets` with `ThrottleInterval` 1 on the Mac; `lease.socket` (`TriggerLimitIntervalSec=0`) and `lease.service` (`StartLimitIntervalSec=0`) with linger on Linux (P5) |
| Core | A pure reducer over leases, owners, holds, calls and steps, with no I/O | Inside the daemon |
| Kinds and drivers | `pg`, `container`; the container driver is chosen by platform | Compiled in. The `core` package imports none |
| Platform | Fifteen OS operations, one backend per platform, plus a fake | Inside the daemon |
| Owner sources | "What phase is this owner in?" `lease-t3` for T3 | Children of the daemon, stdio JSON-RPC |
| Recipes and clients | `lease.toml` for a repo's static stack; `lease-client/1` for its dynamic needs | Read at `get`, frozen; called by members of a lease |

Six rules carry the design:

1. **A lease owns a folder, ports, a mark and a unit.** Everything it starts lives in its unit and carries its mark. Everything it writes lives in `~/.lease/<key>/`.
2. **The owner's phase decides the grade.** Active runs. Ended deletes, but only after a shed (processes stopped, data kept) and a second, fresh `ended` read in a later batch. Unknown counts as active. No timers, no heartbeats.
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
const ( Ended Phase = iota; Active ) // no owner source needs a third phase (§5.3)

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
type Starting struct{ Next int }                 // Runs[:Next] are up; step Next starts
type Checking struct{}                           // every step is up; the URL check (I8) runs
type Ready    struct{ At Instant; Load LoadStamp }
type Degraded struct{ Step string; Cause Cause } // a step or added proc died, a probe or a URL check failed
type Failed   struct{ Step string; Cause Cause; Tail []string }
type Shedding struct{ Next int; Resume bool }    // Resume: a user arrived; finish step Next, then start
type SheddingAdded struct{ Resume bool }         // the added procs stop, before any step
type Shed     struct{ EndedSeen uint64 }         // 0, or the batch whose Ended read was journaled
type Deleting struct{ Next int }                 // committed: no use can stop it now
type Removing struct{}                           // committed, every step deleted: the folder goes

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
	StopGrace   Seconds  // StopSignal's wait before KILL; 0 is 10 s; pg's postmaster carries 60
}
type Job struct {
	Name        string
	Exe         AbsPath
	Argv        []Word
	Cwd         RelPath
	Env         []EnvVar
	Inputs      []Glob     // the job reruns at use when their content hash changed and nobody else uses the lease
	Leaves      bool       // a launcher: what it starts stays in its unit (§5.2)
	Converges   bool       // launchers only: a rerun over a live root keeps what runs; false: run Stop first (P3)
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
type Lost        struct{}                                 // may run, no handle names it: a start a crash cut

type ProcHandle   struct{ Pid int; StartUs int64; Unit string } // Unit: a scope with systemd, else ""
type DriverHandle struct{ Driver string; Version int; Ref []byte }
type SysVID       struct{ Kind byte; Key int64; ID int64 }       // 'm' segment or 's' semaphore set

// ---------- calls, admission, the whole state ----------

type Call struct {
	ID       CallID
	CLI      ProcHandle // the call lives exactly as long as this process (I12)
	Owner    OwnerURI
	Admitted CallID     // the call whose TMPDIR the caller carried; "" if none (§4.4)
	Exec     LeaseID    // exec only: the lease whose unit runs the command, as step "exec-<call>"
	Uses     []LeaseID  // each held by HeldByCall{ID}
	Ports    []uint16
	Admission Admission // Light{Lapsed *QuietHeld} | QuietWaiting{Urgent; Head} | QuietHeld{Since; Urgent; Disturbed}
	Opened    Instant   // a light call opened before the head got there is not held back by its window (I17)
}

type State struct {
	Leases    map[LeaseID]*Lease
	Calls     map[CallID]*Call      // journaled at open and at end, like leases
	Answers   map[OwnerURI]Answer
	Ports     map[uint16]Claim      // lease or call
	Templates map[Hash]TplState     // Building{By LeaseID} | Stored{Family; At}
	Queue     []CallID              // quiet calls waiting, urgent first, then by Opened; rebuilt at a restart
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

`GradeRun` keeps what exists. It never starts a shed lease by itself. A shed lease starts again only when something uses it: `get`, `run`, `exec`, or a dependent lease starting. An ended owner's lease stays while any holder lives, and keeps running while an active owner holds it.

### 2.2 The lease state machine

| From | Input | To | Effects |
|---|---|---|---|
| (none) | `get` with a new (owner, name) | `Starting{0}` | journal the lease, write `plan.json`, make step 0 |
| `Starting{i}` | step i up | `Starting{i+1}`, after the last step `Checking` | at `Checking`: URL check (I8) |
| `Checking` | every port answers from the lease | `Ready` | print exports |
| `Starting{i}` | step i failed, or not ready within its `ReadyWithin` | `Failed` | stop started steps in reverse (hooks first), keep logs |
| `Ready` | a step's or added proc's exit (not one a client's pending release stopped), a failed re-probe or URL check | `Degraded` | none; the next use converges |
| `Degraded`, `Failed`, `Shed` | use by owner or holder | `Starting{first not up}` | resume, same folder and claims. A launcher (`Leaves`) that converges reruns over what it left running; only if the rerun fails are its leftovers stopped, hook first, and it runs once more. A launcher with `Converges` false has its `stop` hook run first, then reruns (eve: 8.4 s, data kept, P3). A proc step's leftovers are stopped, hook first, before it restarts. A restart whose stop of the leftovers fails starts nothing: `Failed{stop-failed}` (exit 4), the step kept as one that may still run, so the cleanup stops it again and it never runs twice |
| `Starting`, `Checking`, `Ready`, `Degraded`, `Failed` | want ≤ Shed, or `lease stop` | `SheddingAdded` while an added proc runs, then `Shedding{i}` from the highest step that runs | stop added procs; per step in reverse its `stop` hook (the step is journaled down the moment the hook returns), then its procs and objects; remove scratch; release needs |
| `Shedding{i}`, `SheddingAdded` | use by owner or holder | the same with `Resume` | none: step i's effect, or the added procs' stops, are in flight |
| `Shedding{i, Resume}`, `SheddingAdded{Resume}` | that effect returns | `Starting{first not up}` | remaining shed steps dropped |
| `Shedding{i}`, `SheddingAdded`, `Failed` | step i's or an added proc's stop fails: a signal the platform refuses, processes that survive `KILL`, a stop hook's leftovers, a container the engine does not stop | `Degraded{i, stop-failed}` | the step reads as one that may still run (a proc `ProcDown` with `ByLease` false), so the next stop names it again; the walk stops; a use waiting to resume and the `lease stop` waiting on the shed get `stop-failed` (exit 4). The release rule never re-sheds it on its own: `lease stop`, a use, or an owner batch an outside event triggered while want ≤ Shed retries |
| `Shedding{0}` | done | `Shed{0}`, or `Shed{batch}` if want = Delete | for `Shed{batch}`: journal `ended-seen` |
| `Shed{0}` | an Ended read, want = Delete | `Shed{batch}` | the same |
| `Shed{b}` | a fresh Ended read from a batch after `b` that an outside event triggered (§5.3), `Epoch` unchanged | `Deleting{n-1}` | journal and fsync the commit; the (owner, name) pair is free from here (I7); each need's child nothing else holds is deleted with it |
| `Shed{b}` | any other answer, or the epoch moved | `Shed{0}` | none |
| any but `Deleting`, `Removing` | `lease rm` by owner, no other holder | `Deleting{n-1}` | stop every step by its stop signal and grace, then `KILL`; no hooks; each need's child nothing else holds is deleted with it |
| `Deleting{i}`, `Removing` | use of its id | the same | refuse: `gone` (exit 2) |
| `Deleting{i}`, `Removing` | step i's delete, or the folder's removal, fails | `Deleting{i, Stuck}`, `Removing{Stuck}` | nothing after it runs: the folder, `plan.json` and the port claims stay, no tombstone; `lease rm` gets `stop-failed` (exit 4). The next daemon start, the owner's `lease rm`, or an owner batch an outside event triggered retries it. A stuck delete does not keep the daemon up |
| `Deleting{0}` | done | `Removing` | remove the lease's folder |
| `Removing` | done | removed | reclaim recorded SysV ids (§5.1); on Linux stop `lease-<key>.slice`, which stays active while empty (P5); free ports and fixed claims; tombstone |
| `Starting`, `Ready` | a job's `Inputs` hash changed, seen at use, no other call or holder live | `Starting{that job}` | rerun it and every later step. With another user live: serve as is, `WARN=<job> inputs changed; rerun when free` |

**Teardown racing a new user.** During `Shedding`, the current step's effect finishes, bounded by its hook's `Within`; the rest is dropped and the lease resumes, inside the caller's `--max`. A graceful stop is never cut short, because a half-run `stop` can leave a runtime's state inconsistent (inferred). During `Shed` with a pending confirm, every use bumps the epoch, so the confirm is dropped. During `Deleting`, the delete is committed and `get <id>` answers `gone`; `get <recipe>` from a live owner makes a new lease with a fresh key under the same name, while the old one finishes deleting.

**Why a graceful stop before every shed and restart.** A shed keeps data, and only a runtime's own stop knows how to leave data it can resume from. After a kill of its whole process set, eve's `up` was faster (9.3 s against 11.9 s) but started clean, deleting threads, sign-ins and blobs, because only its `stop` writes the marker its resume reads (E5). A restart that killed a launcher's processes would wipe the same data, so a converging launcher reruns over its live processes, a launcher that does not converge is stopped by its hook and then rerun, and any stop of a step, at shed or at restart, runs its hook first. The hook is generic. Delete never runs it.

**The two-step delete.** An `ended` answer never deletes on its own. It sheds, which is reversible, and journals `ended-seen` with its batch. The delete needs a second, fresh read in a later batch that an outside event triggered (a CLI connection or a `changed` hint), never the batch the shed itself caused, with no epoch change between. So the two reads are separated by real activity on the machine, not by milliseconds, and on a quiet machine the confirm simply waits. The two reads guard against a misread that one read gets wrong. A persistent misread passes both; three things guard against it: `lease-t3` answers `ended` only for settled or deleted threads, it answers `unknown` on a schema it does not pin, and shadow mode must show zero Ended answers for open threads before grades act (§5.3).

There is no restart policy: a dead proc makes the lease `Degraded`, and the next use brings it back. An automatic restart hides crashes from the agent, and no failure class needs one (inferred).

### 2.3 Owners in the core

| Scheme | Phase | Use |
|---|---|---|
| `call:<CallID>` | Active while that CLI process lives, then Ended. A lost connection is no end: the call is journaled and its CLI re-attaches | A lease that lives for one command |
| `pid:<pid>@<startUs>` | Not built. No source answers the scheme, so it reads Unknown and never ends | A harness with no owner source |
| any other | Asked of the source registered for the scheme; Unknown if none answers | `t3:` and the rest |

When a call's CLI exits, however it dies, the daemon stops everything that carries the call's mark (its `TMPDIR`, or its `exec-<call>` step), then drops its holds, ports and quiet grant, then its per-call leases follow the release rule. A stop that fails keeps the call's record, marked `Stuck`, so an owner batch an outside event triggered, or the next daemon start, stops it again.

No resource is owned by the machine. The pieces that serve many leases (the Mac's container services and builder, the template store) belong to the driver or store that uses them and stop when their last user does.

The CLI finds the caller's owner from machine config: `[owner] from = ["$LEASE_OWNER", "t3:thread/$T3CODE_THREAD_ID"]`, first non-empty wins. The `lease-t3` installer adds the second entry. With neither set, `lease get` refuses and names `lease run`. A `lease run` with neither owns its targets as its call and hands its command `LEASE_OWNER=call:<id>`, as a placed run does, so what it and its command get is the run's and is deleted after it ends (I5). Evidence: on 9 to 11 Dec agents sending commands to another machine over plain ssh, where no thread id reaches, made up owners (`builder:<name>`, `agent:<name>`, `thread:<id>`) to get past the refusal; no source answers those schemes, so 20 of their leases, browsers and sandboxes, were still up two days later.

---

## 3. Invariants

The deterministic simulation (DST) drives the real reducer with a seeded schedule against a fake platform, fake drivers, fake clients and fake owner sources. Its faults: a daemon crash between any two effects, including during a live `lease run` or `exec`; a CLI killed mid-call; an idle exit with leases shed; pid reuse; a process escaping its unit; stale and reordered answers; sources that die or answer Unknown; an Ended misread that corrects itself; foreign listeners on leased ports, URLs and container addresses; half-done effects; a kill that fails, once or for a while, leaving its processes alive; a container engine that refuses an object's stop or destroy, once or for a while, leaving the object; look-alike objects without the label; a client acting on another lease; an input change under another holder; a start that never readies; a `get` at every teardown stage; and quiet, urgent quiet and light calls, nested and not, with quiet calls that outlive `LightWaitMax` and `QuietHoldMax`, light calls a hold keeps back while more quiet calls queue, and long light calls that outlive a quiet head's drain while new light calls from outside them keep arriving; and memory readings that move above, between and below the floor and its resume level, before each open and within a second of each change; and runs with no owner, from a hook outside every thread, some asking `--quiet`; and runs naming one of two slots, of size 1 and 2, nested in their holders' trees and not, whose owners settle while they hold or wait. It checks I1 to I23 after every step, and L1 and L2 once a run goes quiet.

| # | Invariant | How the design holds it |
|---|---|---|
| I1 | **Single writer.** Only the daemon changes lease state; the journal record of an intent precedes its effect. | The executor appends the record, fsyncs it before any destructive effect or new driver object, then acts. |
| I2 | **Mark before effect.** Every process, object and folder the core makes carries its mark from its first instant. | Every spawn sets `TMPDIR` to the step's folder before exec; with systemd the shim is also in its scope before exec. `Driver.Create` takes the mark as a required argument. Folders live under `~/.lease/<key>/`. |
| I3 | **Destroy only by verified identity.** No destructive input is a name, pattern or port. | Each `destroy` rereads identity in the same step: start time and membership for a pid, dev and inode for a folder, the label for an object, key, `NATTCH` 0 and creator for a SysV id, the cluster's own membership for a database. Folder removal refuses any path outside the lease folder after `realpath` and never follows symlinks. |
| I4 | **Nothing is destroyed while wanted, nor restarted under another user.** | Destructive transitions carry the epoch; the executor drops one whose epoch moved. Unknown is Active. An input rerun waits until no other call or holder is live. |
| I5 | **Delete needs two Ended reads in separate batches around a completed shed.** | No other edge into `Deleting`, apart from an explicit `rm` by the owner, and a need's child going with its parent's delete when nothing else holds it. |
| I6 | **A delete is final, a read is not.** A deleted lease is never revived; an owner read Ended and later Active makes new leases as usual. | Only the delete commit is journaled as final. |
| I7 | **Unique claims.** A port belongs to at most one live lease or call; an (owner, name) pair to at most one lease not yet committed to delete. | One port map in the reducer. The name frees at the delete commit; ports and the folder stay claimed until the delete ends. |
| I8 | **Ready means mine.** Every probed port, and every exported loopback URL or container address, is served by a member of the lease or a lease it needs, or by an object carrying its mark. | At `Ready` and on every reuse: `ListenerOf` over the members' own sockets, `Driver.Owner` for a published port or container IP. |
| I9 | **Exact or refused.** `major`, `extensions`, `image`, `platform`, `cpus`, `memory`, `max_connections` each equal their `Resolved` value, or `mismatch`. | The kind's `Lower` returns `Resolved`; the core compares before creating anything. |
| I10 | **Frozen plan and toolchain.** Start, resume, shed and delete read only the frozen plan, with the caller's `PATH` and `Exe`s from `get`. | A missing `Exe` at resume fails with `toolchain`. |
| I11 | **Short sockets.** Every socket folder plus `SocketMax` fits 100 bytes. | Lease folders are `~/.lease/<key>`, 23 bytes on the Mac; `newSocketDir` refuses longer at freeze. |
| I12 | **No wait on the dead.** Every CLI call returns within `--max`; a call, its holds, ports and admission live exactly as long as its CLI process. | The daemon watches each call's `CLI` handle. A lost connection ends nothing; the CLI's exit ends the call (§2.3). |
| I13 | **Daemon restarts and exits touch nothing.** | Steps live in units apart from the daemon's own (scopes on Linux, `setsid` sessions on macOS). Leases and calls are journaled. At start the daemon re-adopts both and verifies each handle; a CLI whose socket hit EOF reconnects, through activation, and re-attaches by its `CallID`. |
| I14 | **The core deletes only what it made.** Tool caches, image caches and runtime seed stores are never touched. | No API takes an arbitrary path or id; a recipe cannot name a `Dir` outside its lease folder. |
| I15 | **No self-deadlock on admission.** Work started inside a running call's tree never waits on admission, whatever it asks. | Admission is per call tree (§4.4): such a call is admitted at once as its tree's work. |
| I16 | **Bounded starts.** No lease stays `Starting` past the `ReadyWithin` of its current step. | Expiry gives `Failed{not-ready}`, which ends its share of quiet, frees template waiters (the next one builds) and lets the daemon idle. |
| I17 | **Light work waits on the queue's head briefly.** Outside a drain (I20) and a hold (I18), a light run waits only on the queue's head, during the window, `LightWaitMax` from when it reached the head, that it opened in. | The head's window is a deadline the daemon wakes at (§4.4). |
| I18 | **Quiet alone, and bounded.** A quiet is held only once the work from outside its tree fits beside its reserve (§4.4), or, for a hold that keeps the whole machine, once no run from outside its tree runs and no lease starts, and no light run a hold kept back waits; the head waits only while such work runs; no light run from outside a running tree is let in beside a hold unless it fits beside the hold's reserve; a light run that fits waits on no hold; and no hold outlives `QuietHoldMax`. | A hold past its bound lapses to light work; its CLI warns at exit. A light run a hold kept back is let in as the hold ends, before the next quiet is held, which then waits for it as for any run: a queue of quiet calls keeps a plain run back for one hold, never for each. |
| I19 | **Quiet in order, never preempted.** Quiet is held urgent first, then in the order calls opened; a hold ends only with its call or at `QuietHoldMax`. | The queue is kept in that order, and rebuilt in it at a restart from the journaled `Opened` and `Urgent`. |
| I20 | **A quiet wait is bounded too.** The queue's head, its clocks started once nothing holds quiet, waits there at most `QuietDrainAfter` + `QuietDrainMax` (60 min) while its CLI waits on the answer. From `QuietDrainAfter` on it drains the machine: no light run from outside a running call's tree is let in until the head is refused or held, nor during that drained hold, so a light run held back waits at most the rest of the drain plus the hold, and no light run waits past `QuietDrainMax` + `QuietHoldMax` from its open. I15 holds throughout. | The head's drain end is a deadline the daemon wakes at; a head the machine has not drained for by then is refused with what still runs, its call ends and the queue moves on. A hold that began in a drain carries `Drained` in its journaled record. |
| I21 | **No new work into a full machine.** While the machine's available memory is below its floor, and until a reading reaches the floor's resume level, no call from outside every running call's tree is let in: no open answered, no quiet held, no new exec's use of its lease. Above the floor, such a call is also let in only while its recorded peak fits: the available memory, less what the running calls from outside every tree are still expected to take (each one's recorded peak less what it holds), less its own peak, stays at or above the floor. A call with no recorded peak fits, and so does any while nothing running is expected to take more. Running work is never stopped, an exec re-attaching after a restart is not held (I13), and I15 holds throughout. | Each reading is an input to the core, like the clock: the daemon's before every open, and its sampler's once a second while a call is open, with what each running call's tree holds (§4.4). A wait on memory is bounded by the call's `--max` (I12), and a wait on a peak also by the running calls' ends. |
| I22 | **Quiet is an agent's.** A `--quiet` open with no owner from outside every running call's tree is refused: it is never queued or held. A call a release before I22 queued is left as it was. Inside a running tree it is that tree's work, as I15 says. | Quiet drains and holds the machine for a timing an agent waits on, and a caller no agent owns has none: on 5 Dec a hook outside every thread asked `--quiet` for each sandbox teardown, and seven of them took the queue's head in turn in 26 minutes (`docs/research/quiet-5-dec.md`). |
| I23 | **A named slot holds at most its size, and frees with its holder.** At most `Size` call trees hold a slot at once, the least size any holder was told; a run is let in only holding the slot it names; a run takes it through a holder only from inside that holder's tree, and otherwise only when no run that opened before it still waits for it, unless it is work inside a running tree and that run is not; no call holds a slot once its owner was read Ended fresh, nor waits for one once its owner was read Ended. | A call's `Slot` records its grant, journaled; a run inside a holder's tree records the tree's first holder as `Via` and counts with it. Owner batches ask slot owners fresh. The batch that reads a holder's owner Ended fresh ends the call, and its `StopCall` stops the call's CLI by its handle too (`StopCLI` in its ending record, so a retried or restarted stop keeps it): the CLI lives on and could still start the command. A waiting run of that owner is refused. |

Each invariant has a DST seed that fails when its guard is removed. Liveness, checked once a run goes quiet, and at each stop's, delete's and failed start's completion (nothing the core records as stopped, removed or never started still runs): **L1**, if every reference of a lease is Ended, the lease ends with no marked process, object, port, folder or SysV id; the daemon re-asks owners in batches (§5.3), so this holds while the daemon runs, not only at activation. **L2**, after a crash or idle exit, one reconcile pass at the next start makes journal and world agree: a marked thing of a live lease or call is adopted, one of a deleting lease destroyed, one of a call whose CLI is gone stopped, and one with no record is matched to its folder's `plan.json` and destroyed only after the two-step rule says its owner ended.

**Storage.** An append-only redo log: each record is the whole resulting state of one lease or call after a transition, checksummed, and replay keeps the last valid record per id and stops at the first bad one. A newer release reads an older release's records without running the old reducer; a release that changes a record's shape converts the log once at start, through a converter keyed by the header's major, and drops the converter in the next release (`lease-journal/2` gave the first major's sentinels, such as `Starting{len(Steps)}` for the listener check, states and runs of their own). A record naming a field the reading release lacks is refused, never zero-filled, so a new field is omitted when unused and an older release still reads the records that do not use it. One `plan.json` per lease folder, written at create and shed: the journal's header, then the lease's record; one with no header is the first major's. Each start rewrites a lease's `plan.json` of an older major in this one, as it reads, so after one start the next release's reader, which drops the converter, reads every one. A plain `get` pays zero fsyncs; a destructive effect or a new driver object pays one (5 ms p50, 12 ms p99 on APFS, E4-mac). A call's records pay none: a daemon crash loses nothing in the page cache, and a machine crash takes the call's processes with it. On OVH's NVMe one journal append plus fsync costs 4.2 ms p50 and 5.3 to 8.3 ms p99, and on APFS through the real journal 4.2 ms p50 and 8.3 to 11.4 ms p99 (unit L2, `docs/world.md`).

**History.** The journal keeps only live records, so a finished call's wait leaves it within hours. `<root>/history.jsonl` keeps it: the daemon appends one JSON line for every call that ends, whether it ran, was refused, timed out waiting or was stopped, and for every refused `get`, on the loop once the call's last reply has gone out. A line carries `at` (local RFC 3339), `op` (`run`, `exec` or `get`), `call`, `owner`, `work` (a run's command head, a get's target), `quiet`, `outcome` (`ran`; `stopped`, its CLI ended before it was let in; `refused`, a drain's end included; `timeout`, refused at its `--max`), the refusal's `class` and `cause`, `waited` (seconds from its open to its answer), `on` (what held it, each for how many seconds: `memory` below the floor, `quiet` work, or an exec's `lease` not yet ready; weighed after every reduction), `ran` (seconds from its answer to its end) and `leftovers` (processes still carrying its mark, stopped at its end). At 8 MiB the file moves to `history.jsonl.1`, replacing the one before, so the two never pass 16 MiB. A line that cannot be written is logged and dropped; it never fails or holds a request. A call re-attached after a daemon restart counts its wait from its re-attach, and one that never re-attaches has no line. Tests: `go test ./daemon -run TestTheHistory`.

**Daemon lifetime.** The daemon is socket-activated and exits when it supervises nothing: no lease has a live process or object, no call is open, nothing is starting, shedding, deleting or building, and no work is in hand (a connection, an effect, an owner batch, a request being planned or read; each holds one busy token until it ends). A delete stuck on a failed kill does not count: the next start retries it. Shed leases need no supervisor; their owners are asked at the next activation. Two OS facts shape the exit (P5). launchd starts the job at bootstrap with no client waiting, so every activation begins with an idle check: one non-blocking `accept` (through `SyscallConn().Control` and `syscall.Accept`, since Go's `SetDeadline` returns without calling `accept`), and an exit if nothing is pending and nothing is supervised. On the Mac a daemon that started also never exits sooner than 1 s after its launch, the floor `ThrottleInterval` 1 needs. So with nothing leased, `lease` runs zero processes. An activation that cannot start (a journal a newer release wrote, a config that does not parse) answers every client waiting on the socket with `unavailable: the daemon cannot start: <why>; next: <fix>`, then exits non-zero at once; the next client starts it again and hears why from that start. Without that answer a client waits on a socket no one accepts, while systemd (with `StartLimitIntervalSec=0`) and launchd start the daemon again and again (4 Dec 2026, OVH). The cost: a shed lease whose owner ended keeps its folder until the next `lease` call, hours on a machine used daily (inferred).

---

## 4. The agent interface

Eight verbs. A skill of at most 40 lines teaches them. Agents never supply ports, paths, instance numbers or their own identity.

**The skill teaches `lease run` first.** Anything needed for one command (test databases, a gate database, a stack for one e2e run) goes through `lease run <recipe> -- <cmd>`: made, used and deleted in one call, like `boat run`. `lease get` is for what must outlive a command.

Output: success prints at most six `KEY=VALUE` lines, first `LEASE=<id>`, last `READY=<how> LOAD=<1-min load>/<cores>`, plus `WARN=<text>` the first time a warning applies. A failure is one stderr line, `lease: <code>: <cause>; next: <command>`, then at most eight log lines prefixed `| `. `--json` prints the same as one object.

### 4.1 Commands

Lease's own flags come before the target. After it, `k=v` words are parameters and words starting with `-` pass through as `${args}`. Both are part of the lease's identity.

| Command | What it does | Blocks |
|---|---|---|
| `lease run [--place here\|PEER] [<lease-id\|recipe>,…] [--ports NAME,…] [--quiet [--alone] [--urgent WHY] \| --slot NAME] [--max S] -- <cmd…>` | A command the checkout's `lease.toml` declares in `[place]` may run on a peer instead, synced there and streamed back (§4.5). Otherwise runs `cmd` as the CLI's child, in the caller's tree, with the leases' exports, its own `TMPDIR` under `~/.lease/c/<call>/` and `NAME=<port>` per requested port. A recipe makes a lease owned by `call:<id>`, so two runs never share one, unless `name=N` names the caller's own lease to use or make. A lease id is held for the call. At exit, stops what still carries the call's mark and removes its folder. Prints `lease: exit=0 48s load=9.8→11.0/12` on stderr | until `cmd` ends |
| `lease get [--for parent\|root] [--max S] <recipe\|kind> [name=N] [k=v…] [--flag…]` | Makes or resumes the caller's lease named N (default: the recipe's name) and waits until ready. Same owner and name returns the same lease; other parameters are a `conflict`. `--for` makes the caller's parent or root owner the owner; the caller holds it only for its call, so the owner can stop and remove it | until ready or `--max` (30 min); the start continues, bounded by `ready_within` |
| `lease get <lease-id>` | Holds another owner's lease, resuming it if shed. A holder may `get`, `run` and `exec`, never `stop` or `rm` | the same |
| `lease exec <lease> -- <cmd…>` | Runs `cmd` inside the lease's unit, env and mark, as step `exec-<call>`, with the CLI's stdin, stdout and stderr passed to the daemon by `SCM_RIGHTS`. The command's tree lives as long as the CLI: when the CLI exits or is killed, the daemon stops it. What must outlive the call is started through the client API's `spawn`. For a runtime's own verbs, such as `pnpm -s sandbox scenario …` | until `cmd` ends |
| `lease stop <lease>` | Sheds now; a later use resumes it. Owner or ancestors only; refused while another owner holds it | until done |
| `lease rm <lease>` | Deletes now, on the same terms. Prints `REMOVED=<id> FREED=<bytes>` | until done |
| `lease ls [--all]` | `id name state idle exports-head owner age`; `idle` is the time since last use. `--all` adds every lease, its owner's `why`, holders, folder size, every quiet call held or waiting (`quiet: <id> held 4m, urgent: <why>, drained, by <owner>`, `quiet: <id> waiting, urgent: <why>, 0 ahead, draining 3m0s, refused in 27m0s, by <owner>`), the CPU busy over the sampler's last second, and load | no |
| `lease why <lease\|call\|pid\|port\|path>` | Owner, holders, state, resolved versions, digest and tools, last five journal lines; for a call, by its id or its CLI's pid, its class and state and, while it waits on quiet, what it waits on: the hold ahead, each run outside the head's tree (pid, command head, owner, how long it has been open), each lease in `Starting`, and the drain with its deadlines; for a thing no lease owns, `not leased` plus the listener's pid and command, or `skipped` for a shared daemon (§6) | no |
| `lease logs <lease> [step] [--tail N] [--grep RE]` | Log lines of the lease's steps | no |

Internal verbs: `lease daemon`, `lease setup`, `lease doctor`, `lease owns <pid…>` (the kill guard's lookup), `lease shim`, `lease api` (§5.4).

`idle` puts any future shed trigger on evidence: after a few weeks of journals, count leases idle for more than N hours in open threads and the memory they held. Until that shows harm, the owner's phase is the only trigger.

**A wait's default bound.** A `--max` the caller does not give is 30 min (`DefaultMax`), for every wait, and a run that quiet keeps back runs on past it to the end of what keeps it back: the hold's lapse, or the drain's end and the hold after it, and for the queue's head its drain's end (`core.QuietEnds`), so a default never ends a wait a quiet bound would end anyway. An open that still waits at 10 s prints once on stderr what it waits on, as `lease why` on its CLI's pid says it, and how long it may wait: `lease: waiting 10s: light, waiting until it ends: quiet <call> holds the machine: pid <n> (<cmd>), by <owner>, held 10s, which lapses in 29m50s`. A caller whose own timeout is shorter, such as an agent's tool call, has then heard why before it ends the CLI. Evidence: the default was 100 s, and between 5 and 11 Dec 183 waits on the two machines exited 3 at it, 181 of them runs behind a quiet hold or drain (139 on the Mac, 42 on OVH), each opened again by its agent.

Exit codes: 0 ok; 2 refused (rights, held, conflict, bad params, no owner, no recipe, socket path, `gone`); 3 still waiting at `--max`, rerun the same command; 4 start failed, or a stop or delete failed (`stop-failed`); 5 foreign (something outside the lease answers on its port, URL or address); 6 mismatch or unsatisfiable; 7 daemon unavailable. `run` and `exec` return the command's code, 3 while still waiting at `--max`, or 125 when the lease failed or was refused first.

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
lease: stop-failed: app-q2w3e: web kill k2345/web: 1 processes survive SIGKILL; next: lease rm app-q2w3e
lease: foreign: WEB=http://127.0.0.1:21412 of app-q2w3e answers from pid 4411 (node, cwd ~/dev/x); next: lease why 21412
lease: waiting: sandbox-k1z9p is shedding (graceful stop, 41s); it resumes after; next: rerun the same command
lease: waiting: quiet: urgent, 1 ahead; pid 4411 (bench.sh), by t3:thread/3c2d…, holds it for 4m12s, at most 25m48s more; next: rerun with run_in_background and --max 3600
lease: waiting: quiet: 0 ahead, 8 running outside it: pid 5120 (sh -c), by t3:thread/9e1f…, open 1h52m0s, pid 5230 (pnpm gate), by t3:thread/3c2d…, open 41m0s, pid 5302 (go test), no owner, open 12m0s, 5 more; draining for 3m0s, refused in 27m0s if they still run; next: rerun with run_in_background and --max 3600
lease: waiting: quiet: 2 ahead; the head is pid 4411 (bench.sh), by t3:thread/3c2d…, waiting 12m0s there on 8 running outside it; drains in 18m0s; next: rerun with run_in_background and --max 3600
lease: waiting: draining for quiet: 8 running; the head is pid 4411 (bench.sh), by t3:thread/3c2d…, waiting 33m0s; next: lease why 4411@1733…, or rerun with run_in_background and --max 3600
lease: waiting: quiet: pid 4411 (bench.sh), by t3:thread/3c2d…, holds the machine for 2m0s, at most 28m0s more; next: lease why 4411@1733…, or rerun with run_in_background and --max 3600
lease: waiting: quiet: the machine did not drain in 30m0s, after 30m0s at the head; still running: pid 5120 (sh -c), by t3:thread/9e1f…, open 1h52m0s; next: rerun with run_in_background and --max 3600 once they end
lease: refused: bad params: --urgent orders quiet runs; plain runs are not queued among them, so it has nothing to order; next: lease run -- <cmd…>, or lease run --quiet --urgent "<why>" -- <cmd…> for a timing a production problem waits on
lease: contract: lease.toml says lease = 2, this lease reads 1; next: upgrade lease
lease: stopped 1 leftover process (node, pid 51234) that the call started; to keep one, use lease get or the client API's spawn
WARN=sandbox-k1z9p runs ~/.t3/worktrees/eve/t3-ab12 at a1b2c3d; you are at d4e5f6a
WARN=quiet lapsed after 30m0s: the run past it was not on a quiet machine
WARN=quiet disturbed by other work: 5.3 of 12 cores busy on average outside its run and its leases while it held the machine (p90 6.5); lease stops none of it
WARN=db-7m2qa job migrate inputs changed; rerun when free (held by a running call)
WARN=s3-4kd2p serves on its container address 192.168.64.5 (localhost publishing failed on this Mac)
```

The first warning is lane A's `serves` field: a PASS against another branch's stack was a measured harm (F4).

In the code a failure is one value, `core.Refusal{Class, Cause, Next, Lease, Step, Port}`, from the core, the daemon, the kinds and the CLI alike. `Class` is the word after `lease: `, and `Class.Exit()` is the exit-code table of §4.1. `Next` is set where a refusal knows the command; otherwise its class names one from the facts the refusal carries (`gone`: `lease ls`; `waiting`: rerun; `start-failed`: `lease logs <Lease> <Step>`; `stop-failed`: `lease rm <Lease>`; `foreign`: `lease why <Port>`; `conflict`; `mismatch`). The wire carries the refusal's fields, and the CLI prints `lease: ` and `Refusal.Error()` in one place. The no-owner refusal names the variables `[owner] from` reads, so the first line above is what T3's `[owner] from` gives. `daemon/testdata/lines.golden` pins every line the program prints, with its exit code.

### 4.3 Cost of each command

Targets are against Go's measured 3.6 ms start and 6 µs socket round trip. Tokens assume about 4 characters a token (guess).

| Command | Lease's own latency | Tokens in / out |
|---|---|---|
| `get` of a ready lease | p50 ≤ 10 ms, p99 ≤ 20 ms: the CLI's start, one round trip, the listener check over the members' own sockets (0.12 ms p50 on the Mac, 0.26 to 0.34 ms with `sock_diag` on Linux, P1), and input hashes read from a cache keyed by path, inode, size and mtime. The owner batch runs after the reply | 10 / 30 |
| `get`, new lease | ≤ 20 ms plus the resource's own start; one shim per proc with systemd (2.6 ms p50, E2) | 12 / 40 |
| new database from a stored template | ≤ 20 ms plus cluster clone and start: 2.36 s for a 321 MB cluster on APFS (E6-mac); a recipe's smaller template is unmeasured on either disk | 12 / 40 |
| new container | ≤ 20 ms plus the image pull at first use; on the Mac about 0.6 s of VM boot (warm `run` 0.65 s) | 12 / 40 |
| `run`, `exec` | ≤ 15 ms before `cmd`, ≤ 5 ms after | 15 / the command's own |
| `ls`, `why`, `logs` | ≤ 10 ms, plus the activation after an idle exit | 4 / 40 to 120 |

A builder session (one database, one app stack, three test runs, one log read) costs about 1,400 tokens in and 250 out (inferred), against 3,000 to 10,000 tokens of hand-run setup (v1's estimate). Teardown costs zero calls.

### 4.4 Admission: light and quiet work, per call tree

A `lease run` is light or quiet, by what its result depends on. Work waits only when waiting makes the waiting work finish sooner (Edo, 3 Dec): CPU, disk bandwidth and GPU time are shared by the OS without loss, so a busy machine is never a reason to wait. A timing measurement is the one waiting this design keeps: its result is wrong on a busy machine.

- **Light** (no flag; every call, and every lease start): no gate on the machine. It waits on quiet work only for one hold, at most `QuietHoldMax`, for the queue's head's window, `LightWaitMax` (30 s), or for a drain and its hold (I20); a `lease get` never waits on quiet at all.
- **Quiet** (`--quiet`): timing measurements only, such as timings, benchmarks and frame-paced recordings, whose result depends on an otherwise idle machine. Quiet is an agent's (I22): a run with no owner, such as a hook started outside every thread, is refused `--quiet` with `refused: quiet: no owner; …` and told to run plain, unless it opens inside a running call's tree, where it is that tree's work (I15). Its gate: it is held once what runs from outside its tree fits beside its reserve, and it holds that reserve for at most `QuietHoldMax` (30 min). Its reserve is the cores its work used when it last ran, `work.json`'s 90th percentile for its work key rounded up to whole cores, plus one core for the OS and the timing's own noise. Work from outside its tree fits while what it is expected to use, each run's recorded use or one core when it has none, and one core for each lease in `Starting` (which I16 bounds), stays within the cores the reserve leaves. A quiet run whose work has no record, on a machine whose cores are unknown, or opened with `--alone`, keeps the whole machine: it is held once nothing from outside its tree runs and no lease starts, as before. `--alone` is refused without `--quiet`. Evidence for the reserve: between 5 and 11 Dec plain runs waited 36 agent-hours on quiet calls, 20.5 h on the Mac over 385 calls and 15.5 h on OVH over 187, while the timing runs they waited on used one or two of the machine's 12 and 24 cores; the sampler already marks a timing disturbed by what runs beside it, so a reserve that proves too small says so at the run's end. The head's window and a drain (I17, I20) hold back, likewise, only runs that do not fit beside the head's reserve. Evidence: a timing run measured at 4 minutes, against long plain work sent to `--quiet` that held it for 54 minutes and for over an hour on 3 Dec, with 6 calls queued behind one and a plain `lease run <pg> -- psql` answered `waiting: quiet`. 30 minutes leaves a timing run 7 times its measured length and caps such a hold at half the shortest of them.
- **Named slot** (`--slot <name>`): a unit of the machine the agent names, which nothing in the machine's readings shows, such as one heavy proof at a time on a machine whose proofs each fill it. A slot holds one run by default and `[slots] <name> = N` runs where the machine config says so; runs take it in the order they opened, and run once they hold it and admission lets them in (I23). It is held until the run's call ends: its CLI's exit, however it dies (I12), or its owner read Ended fresh, from the owner's durable record, which ends the call and stops its command and its CLI by their handles; a stopped run does not resume as a shed lease does, so one wrong read must not stop it. A waiting run whose owner reads Ended is refused, and its CLI exits on the refusal. A run that admission holds back keeps its place among runs from outside every running tree, which share its admission; work inside a running tree, which admission never holds back (I15), may take a free slot ahead of it. A run inside the tree of one that holds the same slot holds it through that run, and the tree counts once. `--slot` is refused with `--quiet`, which already holds the whole machine, and on `lease exec`. Evidence: a project's own proof script claimed a fixed port and retried every 2 s to keep its heavy proofs one at a time, with no order among the waiters and no release when its thread settled.
- **Urgent** (`--quiet --urgent "<why>"`): an order, not a class. An urgent quiet goes ahead of every waiting quiet that is not urgent, urgent ones in the order they opened; nothing held is preempted. Its evidence: a production fix's timing run waited about 50 minutes behind other threads' long quiet runs on 3 Dec. The reason is one line of 1 to 200 bytes, shown by `ls --all`, `why` and the waiting line, so misuse is visible in words. `--urgent` without `--quiet` is refused: plain runs are not queued among quiet calls, so there is nothing to order.

How they interact. Quiet calls queue urgent first, then in the order they opened, and the head is held the moment nothing outside its tree runs. A head holds new light work back during one window, `LightWaitMax` from when it reached the head; if what runs has not drained by then, it stops holding light work back and keeps its place. A held quiet holds every new light call from outside its tree that does not fit beside its reserve back until the hold ends, at most `QuietHoldMax`, and lets in at once one that fits: a timing run's machine refilled after 30 s gives the timing nothing, and on 6 Dec quiet batches on OVH were disturbed by 2 and 9 plain calls let in that way. The waiting call's line names the hold, its run, owner, age and how long it may still last (`waiting: quiet: pid <n> (<cmd>), by <owner>, holds the machine for <dur>, at most <dur> more`, or, for a reserve, `holds 3 of 12 cores for <dur>, at most <dur> more; work beside it expects 8.0 of the 9 cores it leaves, and this run 2.0`). The light calls a hold kept back are let in as it ends, before the next quiet call in the queue is held, and that call then waits for them as for any running work, so a queue of quiet calls never keeps a plain run back past one hold; one that opens in the next head's window waits that window, then, if the head is held in it, that hold. The bound is the hold's own: `QuietHoldMax`, which a quiet call's run cannot pass while held (it lapses). A hold that reaches `QuietHoldMax` lapses: the call runs on as light work, the queue moves on, and its CLI prints `WARN=quiet lapsed after 30m0s: the run past it was not on a quiet machine` at exit.

**The drain (I20).** Past its window the head waits only for what already runs to end, and long runs that overlap, each started while the last still ran, can keep the machine from ever emptying: on 4 Dec a timing run waited hours behind plain runs of 45 minutes to two hours while new plain runs kept arriving. So once the head has waited `QuietDrainAfter` at the head, the machine drains for it: a new light call from outside its tree waits, past `LightWaitMax`, with `waiting: draining for quiet: <n> running; the head is pid <n> (<cmd>), by <owner>, waiting <dur>` at its `--max`. A call opened inside a running call's tree is still admitted at once (I15): runs that open nested runs inside their own trees finish, and a drain never waits on itself. A `lease get` never waits, drain or not, and an exec waits only for its lease, as before. When what ran has ended the head is held, and that hold, like every hold, holds light work from outside its tree back for its whole length; it is marked drained. If the machine has not emptied `QuietDrainMax` after the drain began, the head is refused, exit 3, with the runs and starting leases that still run; its call ends, the light work it held runs, and the next quiet call reaches the head with its clocks fresh. A head's clocks start only once nothing holds quiet: time spent behind a hold is not time the machine failed to drain, and a drain that began while a lapsed hold ran on would hold plain runs back through two drains. A head whose CLI is away at the drain's end, reconnecting after a restart, is not refused then; the drain still ends, and the head is refused when its CLI asks again, so no call ends while its CLI is away. An urgent call that goes ahead of the head starts its own clocks, and the call it passed starts again once it is back at the head, so no call is refused for time another spent there. A quiet call's waiting line names what it waits behind, each run by its pid, command head, owner (or `no owner`) and age: the hold ahead of it, the head ahead of it and how long that has waited there, or, at the head, the runs from outside its tree, the longest open first (on 4 Dec waiters saw only `by :` and a count, `docs/research/quiet-5-dec.md`). `lease why <call|pid>` on a waiting quiet call, or on a light call it holds back, names each run outside the head's tree with its pid, command head, owner and how long it has been open, each lease in `Starting`, and the drain's start and end as clock times.

**Each bound, derived.** `LightWaitMax` (30 s) and `QuietHoldMax` (30 min) are the measured bounds above. The drain's two are not new numbers but `QuietHoldMax` again. `QuietDrainAfter` = `QuietHoldMax`, by symmetry: a quiet call may hold the machine, keeping every other run from the quiet it needs, for at most `QuietHoldMax`, so it may wait for the machine that long before it claims it. `QuietDrainMax` = `QuietHoldMax`, by the same bound seen from the plain runs: the drain claims the machine for the head as the hold after it does, so it lasts no longer than a hold may. Both clocks start when the call reaches the head, not when it opens: time queued behind other quiet calls is the order I19 sets, and each of those is bounded on its own. Together: the head waits at most 60 min (I20), which is the `--max 3600` the skill already gives quiet runs, and a smaller `--max` still ends the wait sooner (exit 3, `waiting: quiet: …`); `--max` bounds the wait, never the command, so `--quiet` takes any `--max`. A call further back waits behind each call ahead, each of which waits at most 60 min and holds at most 30.

**What a drain costs plain runs.** Outside a drain a light call waits on quiet for one hold or one window (I17, I18). During a drain a new light call from outside the head's tree waits until the drain ends, at most `QuietDrainMax`, and if the head is then held, through the hold too, at most `QuietHoldMax`: at most 60 min in all, against one hold outside a drain. With no `--max` of its own it waits all of that; an explicit `--max` ends it sooner with exit 3, and the skill says to rerun with `run_in_background` and `--max 3600`. Runs already going when the drain begins are never stopped, and nested calls inside running trees are never held. That price is paid only when a quiet call has already waited 30 min for long work to end by itself.

Each bound is a clock on one operation, like `ready_within` (§0): the deadlines are instants in the call record (`Opened`, `QuietWaiting.Head`, `QuietHeld.Since`; the drain's start and end are `Head` plus its bounds, and `QuietHeld.Drained` marks a hold that began in one), journaled, so a restart keeps them; `core.Deadline` names the next, and the daemon delivers a `Tick` then, as it delivers `Expired` at `--max`.

Every run's CPU use is recorded, and a quiet hold's reserve admits by it: the call carries its work's recorded use from its open (`core.Call.CPU`, journaled), so a restart admits as before it. While any call is open the sampler reads the machine's CPU and each running call's tree once a second (`CPU`, `CallUse`, §6), off the loop. At a call's end the 90th percentile of its per-second use goes to `<root>/work.json` under its work key: the command's program, as `PATH` finds it, and its first argument. A launcher that forks its real worker keeps it in the call's tree by the call's mark, so the worker's use is counted, and a process's time includes what the children it reaped used, so a build's short compiler runs count too. `ls --all` shows the machine's last second.

**Other work beside a hold is marked, never stopped.** While a call holds quiet, the sampler reads each second the machine's busy cores beyond what the processes of the call's own tree and of the leases in that tree used, each process by its handle (`Platform.ProcCPU`). That is work lease did not start, and lease work a hold does not keep out: an exec, a `lease get`'s start, a leased server. At the call's end the daemon logs the hold's mean and 90th percentile of that reading, and if the mean is at least one core more than its reserve left to other work (the whole machine's cores less the reserve; for a hold that keeps the machine, at least one core), its CLI prints `WARN=quiet disturbed by other work: <mean> of <cores> cores busy on average outside its run and its leases while it held the machine (p90 <p90>); lease stops none of it`. Lease never stops, renices or holds off a process it did not start. Evidence: on 6 Dec a quiet run on the Mac started at load 24 to 48 and its end said nothing. A hold's first second only sets the base, since the runs it waited out ended in it. The reading is the daemon's, not journaled: a hold the daemon restarted during reads from the restart on. A container's VM is not a member process, so a timing that uses a container lease reads it as other work; a process of the timing's own that exits loses its last part-second with it, so that one second can read up to that process's use.

A call tree is a call plus every CLI invocation whose `TMPDIR` lies under `~/.lease/c/<call>/`: the mark that defines membership also defines the tree. A call opened inside a running call's tree is that call's work: it is admitted at once, whatever it asks (I15). So a bench that runs `lease get sandbox` inside its quiet command, and a running test that calls `lease get db` while a quiet waits, both finish. Outside load gates nothing, and is stamped on every result. A grant is journaled with its call, so a daemon restart grants nothing twice, and a restart rebuilds the queue in its order from each call's `Urgent` and `Opened`.

**The memory floor (I21; Edo, 4 Dec).** Memory is the one resource whose overcommit loses work (`docs/plans/pressure-admission-plan.md` §2). On 4 Dec OVH froze for about an hour from memory exhaustion, with no OOM kill, and was hard-rebooted: containers that commands under `lease run` started (one up to 24 GB, one 8 GB) used memory `lease` never saw, and other runs were admitted however full the box was. So a new call from outside every running call's tree waits while the machine's available memory is below a floor. The reading is machine-wide, so it counts containers and everything else without tracing who started them:

- **Linux**: `MemAvailable`, "an estimate of how much memory is available for starting new applications, without swapping" (`Documentation/filesystems/proc.rst`).
- **macOS**: free plus file-backed pages (`vm.page_free_count` + `vm.page_pageable_external_count`), exactly what XNU counts as available for jetsam (`VM_CHECK_MEMORYSTATUS`, `osfmk/vm/vm_page.h`). The memory-pressure level is three coarse steps, and `kern.memorystatus_level`, the "free percentage" `memory_pressure` prints, counts active and inactive anonymous pages too, which are in use and leave only through the compressor: 76% against 29% by free plus file-backed on this Mac, 4 Dec (measured).
- **Swap counts in neither.** It is where running work overflows; new work admitted onto it thrashes. OVH now has 17 GiB of swap beside 31 GiB of RAM, so a full machine slows before it kills, and the floor is what keeps it from filling with new work.

The floor is machine config `[memory] floor`: a percentage of the machine's memory, a size, or `0` for none. The default, 10%, is earlyoom's: the available memory below which a standard userspace OOM preventer judges a Linux machine out of memory (its `-m` default, against `MemAvailable`). Agents alone leave OVH at 16 to 20 GiB of 31 available (`docs/research/proofs`) and this Mac at 29 to 41 GiB of 96 under a load of 24 to 60 (measured 4 Dec), so 3.1 and 9.6 GiB hold nothing back on a machine that is not filling. Once a reading falls below the floor, the wait lasts until one reaches a quarter above it (12.5% by default), so admission does not flap on readings that hover at the floor.

While the floor holds, a new light run waits, the quiet queue's head is not held, and a new exec holds its lease but does not use it, nor resume it, until the hold ends; then it uses it with the usual listener check (I8). An exec re-attaching after a daemon restart is not held: its command may already run (I13). A call inside a running call's tree runs at once (I15), and nothing that runs is stopped or paused. The wait is bounded by the call's `--max` (I12), whose line is `waiting: memory: <avail> available, floor <floor>; new work waits until <resume> is`; `ls --all` prints the reading, and `why` names the wait. The daemon reads the machine before each open and once a second while a call is open (the sampler), and each reading is an input to the core, as the clock is. Neither the reading nor the hold is journaled: a restarted daemon decides by the floor alone at its first reading.

**Admission by recorded memory (I21; 11 Dec).** One floor check per open let OVH admit about 25 heavy runs on 9 Dec, each into a reading taken before the runs ahead of it had grown, and one job was OOM-killed. So each run's memory is recorded beside its CPU: the sampler's `CallUse` reads each running call's tree's memory (macOS's physical footprint, Linux's resident set) with its CPU time, and at the run's end its highest reading goes to `<root>/memory.json` under its work key. A call carries its work's recorded peak from its open (`core.Call.Mem`, journaled), and each reading carries what each running call's tree holds now (`Reading.Used`). A new call from outside every running tree is let in while the available memory, less what the running calls from outside every tree are still expected to take (each one's recorded peak less what it holds, never below zero), less its own peak, stays at or above the floor. A call with no recorded peak fits, as before; any call fits while nothing running is expected to take more, so a run bigger than the room still runs once the others reach their peaks or end. The wait has no clock of its own: the running calls' ends bound it, and its `--max` (I12), whose line is `waiting: memory: <avail> available, floor <floor>; running work is expected to take <p> more, and this run <m>`. A quiet head waits likewise. The peak is read once a second, so a spike between readings is missed and the record runs low (inferred); the floor still stands under it. Neither `Used` nor the peaks seen so far are journaled: after a restart a running call reads as holding nothing until the next tick, so for one second the room reads smaller, never larger.

**A `lease get` never waits on the floor**, a cold one included. The work that filled OVH came through `lease run`, which waits. A get from inside a run is its tree's work and must not wait (I15). The servers a top-level get starts are long-lived and modest beside test runs, the runs that then drive them do wait, and they run at the raised OOM score (§6), so the kernel kills them before an agent. Holding cold starts back would need a lease that waits before its first step, new state for a case no evidence shows (scope from evidence). Revisit if a freeze traces to one.

**Beside the machine's own defence.** `systemd-oomd` on OVH (50% memory pressure over 20 s, on the agents', `lease.slice`, ssh and container scopes) kills a cgroup under sustained pressure. The floor kills nothing: it only keeps new work from starting into a full machine. Who dies first when memory still runs out is OOM priority's (§6). What stays for the pressure plan's experiment is pausing running work.

### 4.5 Placement across machines

A `lease run` whose command the checkout's `lease.toml` declares in `[place.<name>]`, or the machine config declares in `[place.run.<name>]` and work.json records using 2 cores or more, runs on this machine or on a peer named in the machine config's `[place] peers`, whichever runs it best now: here when here would not make it wait and its history says so; without enough history, a heavy job (2 cores or more) on a fit peer with its cores free; otherwise here when its free cores say so, else the fit peer. The CLI decides, as a client of both machines' daemons (`OpMachine` here, `lease place-probe` over ssh there); no state crosses machines and the core is unchanged. A moved run is the peer's own `lease run --placed`, a plain call under the peer's admission, journal and cleanup, fed the checkout by git push and its uncommitted state on the same ssh connection, and hung up when that connection's heartbeat stops. Its leases are its call's (`call:<id>`). Timing runs, runs with leases or ports here, runs inside a call's tree and undeclared commands stay here. `docs/placement.md` is the design, its measurements and its checks.

---

## 5. The four contracts

All four share one rule: **a plug-in or client describes, the core destroys.**

### 5.1 Kinds and drivers: `provider/1`, compiled in

`pg` and `container` are Go packages registered in `main`; `core` and `daemon` import none. `cmd/lease` builds them over its config and platform and hands them to the daemon (`daemon.Deps.Kinds`), and the daemon dispatches on the registry of package `kind`. Only `container` has a driver, and `cmd/lease` picks it by platform: `apple` on the Mac, `docker` on Linux. A driver is the only code besides the core that destroys something, so the label check sits where the deletion happens.

```go
// package kind, as built
type Kind interface {
	Name() string
	// once at get: steps, exports, Resolved, and the exact fields Asked (I9); or a *core.Refusal
	Lower(ctx context.Context, params map[string]any, m Machine) (Lowered, *core.Refusal)
}
// Optional capabilities, found by type assertion when a kind is registered (kind.New):
type Templates interface { // core.Template steps whose Kind is the kind's name
	StartTemplate(ctx, k Key, t Template, env []string) (Cloned, *Failed); StopTemplate(k Key, t Template) error
}
type Objects interface { // core.Object steps whose Driver is DriverName()
	DriverName() string
	StartObject(ctx, k, m LeaseMark, spec []byte) (ObjectUp, *Failed)
	StopObject(ctx, k, m) error; DestroyObject(ctx, k, m) error
	DestroyLease(ctx, k Key, id LeaseID) error; Leftovers(ctx, world.Leftovers) (world.Leftovers, error)
}
type AtReady interface { // core.Proc steps whose Kind is the kind's name
	AtReady(p Proc, dir AbsPath, pid int) ([]SysVID, error) // OS objects a killed process would leave
	Reclaim(pid int, ids []SysVID) error
}
```

What the machine needs of a kind's step rides on the step: `Proc.StopGrace` (the postmaster's 60 s), `Proc.Kind` for its at-ready record, `Template.Kind`, `Object.Driver`. A new kind that lowers only to the core's steps is its package and one line in `cmd/lease/kinds.go`. `Params() Schema` is not built: each kind parses its params in `Lower` and refuses unknown keys there.

```go
// package container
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

#### `pg`: one cluster per lease, from packages (1,624 lines without tests, measured)

- `major` is required, never defaulted. Optional: `extensions`, `user`, `password`, `databases`, `max_connections` (default 100), `ready_within` (the template step's bound, run included; default 600, at most 3600, I16), `comment`, `template`.
- **Toolchains come only from the machine's packages,** by absolute path in machine config: `[pg.bin] 17 = "/opt/homebrew/opt/postgresql@17/bin"` on the Mac (17.11) and `"/usr/lib/postgresql/17/bin"` on OVH (17.12), each with pgvector 0.8.7 from the same package manager (measured). `lease setup pg <major>` installs from Homebrew or PGDG apt and nothing else: no source builds, no Postgres in a container. `Lower` checks `--version` and each `share/extension/<ext>.control`; a pair the packages cannot give is `unsatisfiable`, naming what they can.
- Steps: `Dir data`, `Dir sock`, `Port pg`, a `Template` clone into `data`, then `Proc postgres -D … -p … -k <sock> -c listen_addresses=127.0.0.1 -c max_connections=N` with `StopSignal: INT` and `Ready: pg_isready`. Roles, databases, extensions and the comment are already in the template.
- **Stopping without leaking IPC.** On the Mac `kern.sysv.shmmni` is 32, and every killed cluster has left a segment that no later start reclaims, since its data folder is gone (review 1, measured: 8 of 13 segments orphaned). So every stop of a cluster, `lease rm` and a delete after a crash included, sends `INT` and waits up to 60 s before any `KILL`. In a fast shutdown Postgres removes its own IPC; with 22 clients it took 0.12 to 0.23 s and left no id (P2), so the grace is no recipe parameter.
- **Reclaiming after a `KILL`.** Every leftover is keyed by the data folder's inode (P2). At ready, `AtReady` records the segment's key and id from line 7 of `postmaster.pid`, whose key is that inode, and on the Mac the semaphore sets keyed inode+1 to inode+7 that exist then (7 on 17.11; Linux 17.12 makes none). `postmaster.pid` does not name the sets, so the record at ready is their identity. After a `KILL`, once no member is left, the delete removes each recorded id with `ipcrm` before it removes the folder: a segment only if its key and id still match, `NATTCH` is 0 and its creator was the recorded postmaster; a set only if its key and id still match and the user owns it (I3). Nothing else is ever removed; `lease doctor` lists orphaned ids of the user's that no lease recorded, for Edo.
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

#### `container`: a generic Linux container, one driver per platform (1,530 lines with both drivers, without tests, measured)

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

#### `workspace`: a git checkout, reaped with its owner (docs/workspace.md)

`lease get workspace repo=… [ref=…] [keep=…]`. Evidence: on 10 Dec 2026 builders' hand-made clones held 362 GB in about 150 folders on the Mac and more on OVH, with nothing owning their lifecycle. One object step of the inert driver `workspace`: a folder, so an up one keeps no daemon alive (`kind.Inert`), named after its repo when the request names none (`kind.Namer`). Exports `WORKSPACE` and `WORKSPACE_KEEP`. Destroy rereads the folder's mark and removes the checkout only when nothing in it is on no remote and no kept path exists; otherwise it parks it whole under `<root>/parked`, which `lease doctor` names. The root ends in `.noindex`, so Spotlight skips it.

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
leaves = true                               # jobs only: a launcher
converges = false                           # launchers only; default true. false: a rerun runs `stop` first
output = "json" | { file = "<template>" }   # jobs only
stop_signal = "INT"                         # procs only
```

**Readiness, one rule.** `tcp:<port>` is ready once the port accepts a connection; `http:<port>/<path>` once a GET of the path answers a 2xx or 3xx (a 404 is a wrong path and a 5xx an error, never ready); `cmd:<argv>` once the command exits 0. A proc, a job, a client's `spawn` and a container's `ready` read the same word the same way.

**Lifecycle hooks, a closed set:** `ready` and `stop`. A resume reruns the steps that are not up. Anything else a runtime needs runs as a step, through `lease exec`, or through the client API.

**A launcher declares whether it converges.** `leaves = true` makes a job a launcher. By default it also converges: rerunning it on a root it already started starts what is missing and leaves the rest running, as gtm's `up` does (P3, by code). That lets a degraded lease recover without a stop. `converges = false` says the rerun would wipe or restart what runs, so `lease` runs the step's `stop` hook and then the launcher. eve's `up` restarts every service and wipes home and sign-ins over a degraded root (5/5), while its `stop` then `up` keeps them (3/3) and takes 8.4 s against 29 to 43 s (P3). If eve's `up` later converges, its recipe drops the line; that is eve's change, not `lease`'s.

**Templates, a closed set:** `${port.<n>}`, `${dir.<n>}`, `${args}`, `${param.<p>}`, `${need.<alias>.<KEY>}`, `${out.<json path>}`, `${url}` (inside a pg `template`), `${checkout}`, `${home}`, `${lease.id}`. A template naming a missing step, port or dir fails at freeze. Freezing parses each word once: get-time templates (`${args}`, `${param.<p>}`, `${checkout}`, `${home}`) become text and each run-time one a typed reference (`core.Word`: text, `PortRef`, `DirRef`, `OutRef`, `NeedRef`, `LeaseIDRef`), in a `cmd:` probe as in a `run`; a kind writes its plan's words the same way. A start resolves the references and reads no `${…}` again.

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

A source answers `ended` only when the platform's durable record shows the owner closed, never from a process being alive, and `unknown` on any doubt or schema mismatch. An `ended` answer can reverse. The record can reopen the owner, and the source then answers `active` again. So the delete waits for a second fresh `ended` (§2.2), and a request from the owner voids an `ended` read already held. With `fresh: true` it must not answer from a cache. An `unknown` answer may carry `"absent": true`: the record was read and holds no such owner, or the owner is not of a form the source records; never for a record it could not read. The daemon reads an owner no source can answer ended once its leases sit unused `UnansweredIdle`, the one recorded exception to the no-lifecycle-timer rule (§0, with its data).

Machine config lists the sources, `[owner] sources`, each by absolute path, and the schemes whose answers act, `[owner] acting`. A source whose scheme `acting` does not list runs in shadow mode. Its answers go to `<root>/shadow.jsonl`, one line per owner per batch with the leases it owns and holds, and the core reads its owners as Unknown. `lease setup` adds `lease-t3` to `sources` when it sits beside `lease`, and writes no `acting`; L9 adds `acting = ["t3"]` once the shadow window passes (§14).

**`lease-t3`** (1,418 lines with its hooks and installer, without tests, measured) reads T3's state database read-only, pinned to one schema version, and watches its WAL for hints. Open, running or paused threads are active (a usage-limit pause included). Settled or deleted threads are ended (Edo's ruling): a settled thread's leases shed, then delete at the next confirm, and a thread reopened after that rebuilds them from templates. A thread with a run in flight is active even when settled or deleted. T3 tracks archiving apart from settling; Edo never archives, so `lease-t3` does not read it. A helper is active while its row in T3's subagents projection reads `running`, or before it has a row, and ended once the row ends or its thread does. Both ended answers can reverse. A settled thread can be reopened, and a resumed helper runs again (`docs/lease-t3.md`). T3 unreachable or an unpinned schema is unknown. Its installer writes two machine-config lines: the owner entry `t3:thread/$T3CODE_THREAD_ID` (§2.3), and `[spawn] drop_env = ["T3CODE_THREAD_ID"]`, so T3's port discovery, which reads that variable through `ps -E`, never files a leased listener under a thread and offers a person a Stop for it (P5). It ships two optional Claude Code hooks: **the stamper**, which prefixes `LEASE_OWNER=t3:thread/<thread>/agent/<agent_id>` to a Bash command that mentions `lease`, so a helper's leases end with it; and **the kill guard**, which resolves the pids of `kill`, `pkill`, `killall` and `lsof … | xargs kill` through `lease owns` and refuses only a kill that would hit another owner's leased process.

### 5.4 The client boundary: how a dev sandbox uses `lease`

A dev sandbox is coupled to `lease` in three ways: a recipe that launches it inside a grant, a five-method runtime API through which it takes every port, process and cluster, and a socket it finds and is known on. Nothing else crosses: no shared files, no environment conventions, no `lease` code in the repo and no repo code in `lease`.

**1. The recipe launches the sandbox.** eve's and gtm's recipes keep one launcher step (`up`, `leaves = true`), eve's with a graceful `stop` and gtm's with its stop hook on the server it spawns, plus their database recipes (`recipes/eve.lease.toml`). eve's services are not listed as recipe `proc`s, because eve's sandbox must also run where `lease` never runs (the Academy, the fixer, a lease-less laptop): a second description of its services in `lease.toml` would drift from the one eve runs there. gtm has no second path, but its `up` holds app knowledge (sign-in, seeds, checkpoints) that a recipe cannot express, so it keeps a launcher too.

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

**Versioning.** `lease-client/1` is a major, and `hello` checks it: a client that asks for another is refused with `contract`, and a `hello` that names none with `refused: bad params`. New methods are additive and listed by `hello`; a client that needs one the daemon lacks fails closed with `contract`. A breaking change is `lease-client/2`, shipped with both sandboxes' change in one wave.

The envelope is part of the major. A request is `{"id","op":"api","method","body"}`, and every reply echoes its `id`. A success is `{"id":N,"body":{…}}`. A refusal is `{"id":N,"refusal":{"class","cause","next"?,"lease"?,"step"?,"port"?}}`, with no `body`, and a client renders it as `<class>: <cause>[; next: <next>]`. Replies on one connection may come out of order and are matched by `id`. The daemon sends `next` resolved, its class's default (§4.2) filled in when none was set, so a client renders exactly the CLI's line from the wire alone and copies none of its rules. A reply may also carry `lease` and `ports`, which the CLI reads and a client ignores. Any change to `id`, `op`, `method`, `body`, `refusal` or the refusal's fields, a rename included, is a `lease-client/2` change: #14 replaced the reply's `code` and `line` with `refusal` under `lease-client/1`, and both sandboxes read every refusal as a success. A contract test in `daemon/` pins the lines.

**The seam inside eve, two supported adapters.** eve keeps one resource interface (ports, processes, Postgres and the seed store) with two implementations:

| Adapter | Chosen when | Ports | Processes | Postgres, seed store | Coordination |
|---|---|---|---|---|---|
| `lease` | the caller is a member of a lease (`hello` answers) and passes no `--instance` | `port` | `spawn`, `release` | `need` of a `pg` with a seed `template` | none; `lease` decides |
| `self` | every other case: the Academy, the practice host, the fixer, a lease-less laptop, `--instance N` | today's allocator under its lock | today's `spawnService` | today's `startPostgres`, `seedCache` | today's slots, memory guard and registry |

The `self` adapter is today's code moved as is in unit E2, which production needs anyway (lane D, fact 1). An agent caller (`T3CODE_THREAD_ID` set) outside any lease, on a machine where `lease` is installed (`~/.lease/d.sock` exists), is refused by eve whatever its flags, with `next: lease get sandbox`. So on an agent machine `lease` is the only arbiter, and on a lease-less laptop the same caller runs `self`. `academy up` inside a grant passes `--instance 0`, so on agent machines it runs production's mechanism inside the grant, contained like any launcher's daemons; the practice host never learns `lease` exists. Inside a lease, eve refuses `academy up --launchd`: lease's units already survive a T3 restart, and launchd's heal job would bring killed processes back after a shed or delete.

**Both eve paths are official.** Neither is a fallback or a legacy leftover. eve's `docs/operations/local-sandbox.md` documents each: when it is chosen, what it owns, how to run it. Every eve change to `apps/server/scripts/sandbox/` or `scripts/fixer/` runs `self`'s own tests, the parity harness and the fixer bench at base and candidate (unit E1). A change that touches the `lease` adapter also runs that adapter's real-OS check on one agent machine (unit E3).

**gtm has no seam.** Its sandbox is agent-only (Edo's ruling), so its `lease` adapter is its only resource code. Outside a lease gtm's `up` refuses with `next: lease get sandbox`.

**What is state, not coordination, stays.** `resume.ts` is eve's stop and resume state: the `stopped.json` marker its `stop` writes and its `up` reads (E5), `seeded.json`, and `ports.json`, which keeps ports stable across resume (E3). `strayInstalls.ts` guards the checkout against a stray pnpm install (the 24 Nov incident). Both run under both adapters; under `lease`, `port` makes `ports.json` redundant, so it is read only by `self`.

**What each repo deletes and keeps.** eve's line counts are measured file sizes (lane D); gtm's split is inferred from its file headers at `origin/main`.

| Repo | Deletes | Keeps |
|---|---|---|
| eve, `apps/server/scripts/sandbox/` | Nothing. `self` stays whole, its agent coordination included (`owner.ts`, `inventory.ts`, `checkoutDrift.ts`), since an agent on a lease-less laptop still runs it | App knowledge: services' argv, env and probes, the fakes, the egress sink, seeds, scenarios, `dateShift`, the app verbs. State: `resume.ts`, `strayInstalls.ts`. The `self` adapter: `lock.ts`, `processes.ts`, `services.ts`'s ports and spawn specs, `state.ts`, `postgres.ts`, `seedCache.ts`, `startSlots.ts`, `memory.ts`, `owner.ts`, `inventory.ts`, `checkoutDrift.ts`. The new `lease` adapter (≈200 lines, guess) |
| gtm, `apps/server/src/bin/sandbox/` | Its whole mechanism, in unit G1: `lock.ts`, `owner.ts`, `inventory.ts`, `seed-cache.ts` (a `need` template replaces it), `host.ts`'s process and port discovery, the checkout-hash roots in `paths.ts`, `act.ts`'s port, spawn and cluster effects, and the tests that pin them (`act-contracts`, the kill contracts) | Sign-in and `workos-credentials.ts` (port 5173 is a fixed recipe port), `act`'s app effects, `chat`, `interpret`, `observe`, `plan`'s app verdicts, `checkpoint`, `snapshot`, `words`, `cluster-recipe.ts` and `migrations.ts` as the template's inputs, the fakes in `src/sandbox/`, and the new `lease` adapter |

---

## 6. The platform interface

```go
type Platform interface {
	Spawn(l Key, step string, s SpawnSpec) (ProcHandle, error)   // in the step's unit, TMPDIR set and [spawn] drop_env removed before exec; stdio may be passed fds
	Members(l Key) ([]Member, error)                              // every live process of the lease, with its step
	MemberOf(pid int) (Mark, ProcHandle, bool)                    // for why, owns, I8 and client auth
	Kill(l Key, step string, sig Signal, grace time.Duration) error // step "" = the whole lease
	KillCall(c CallID, g Groups, sig Signal, grace time.Duration) ([]Member, error) // a call's marked processes and its recorded process groups; a retry takes only what the failed stop found (§2.3)
	Watch(h ProcHandle) <-chan ExitInfo                           // one exit, with OOM named where the OS can; the channel is never closed
	Same(h ProcHandle) bool                                       // still this pid with this start time
	Peer(c *net.UnixConn) (ProcHandle, error)                     // the client, by a handle a reused pid cannot match (§5.4)
	Procs() ([]Proc, error)                                       // this user's live processes, named: why of a pid or port no lease claims
	ListenerOf(port uint16, among []ProcHandle) (pid int, ok bool) // only the given processes' own sockets
	Clone(src, dst AbsPath) (CloneMode, error)                    // "cow" or "copy", always reported
	Layout() Layout                                               // lease root, socket limit
	Load() LoadStamp                                              // 1-min load and logical cores
	CPU() (CPUTimes, error)                                       // busy and idle ticks since boot, all cores: recorded (§4.4)
	CallUse(calls []CallID) (map[CallID]Use, error)               // each call's marked processes' CPU time, with their reaped children's, and the memory they hold
}
```

Fifteen operations, one backend per OS. A backend reads and acts on its OS: it lists processes (macOS one `sysctl` table, Linux `/proc` one process at a time), signals, watches, clones. What decides is one code in package `platform`, untagged and table-tested, which both backends and the in-memory fake run: the membership rules (`Resolver`), the kill loop (`Kill`, with Linux's `cgroup.kill` as a hook), a call's kill targets (`CallTargets`), the step names a mark can carry (`CheckStep`), the signal table and the exit code (`ExitOf`). Outside the interface each backend also gives activation (`Listener`, the Mac's `Floor`), the unit installers, Linux's `lease shim`, and `HandleOf`, which the CLI uses to record its command's process group.

**Membership.** A process belongs to lease L, step S, by the first of these that holds:

1. The daemon spawned it for S: its `(pid, start time)` stamp matches.
2. Linux only: its cgroup is under `lease-<key>.slice`, in S's scope.
3. Its initial environment's `TMPDIR` is readable and names a mark. Under `~/.lease/<key>/tmp/<S>/` it names S; elsewhere in the folder it names the lease, and the closure names the step; under `~/.lease/c/<call>/` it names that call. Such a `TMPDIR` always wins over rule 4; any other, or none, names nothing by itself.
4. Any other process of this user (another user's process is none: no signal from lease reaches it) whose parent is an open call's CLI is the call's; else its parent's or its live process-group leader's, each re-stamped. This closure covers what carries no readable mark: on macOS 27 a non-root read returns no environment for Apple binaries and Postgres backends, and a program may move its children's `TMPDIR` or clear their environment, as a renderer does for its browser and encoder. What a member starts is its work, whatever environment it gives it. On Linux a `lease run` CLI is the reaper of its command's orphans (`PR_SET_CHILD_SUBREAPER`), so what the command detaches by a double fork or `setsid` keeps the CLI as its parent.

A stamp is remembered until its process exits, so a process whose parent exits after a scan stays a member. On macOS that is every member a scan finds, persisted in `<root>/stamps.json` so a restarted daemon adopts them; on Linux it is the spawn's and the closure's (rule 4), in memory, since a spawned process's scope still names it after a restart. Neither is journaled. An executable listed in machine config's `[members] skip` (by absolute path, such as `watchman`, `git fsmonitor--daemon`, `gpg-agent`) is no member, nor are its descendants, so a shed never stops a shared daemon a member happened to start; `lease why` shows `skipped`. A group or session alone is no mark: every eve service, and Playwright's browser, leads its own. Restarting step S stops S's members first, so a resume needs no generation counter.

| Operation | macOS (LaunchAgent, launchd `Sockets`) | Linux (`lease.socket`, `lease.service`, linger) |
|---|---|---|
| Spawn | `fork`, `setsid`, `exec`, `TMPDIR` set; stamp from `proc_pidinfo` | `lease shim` blocks on a pipe, D-Bus `StartTransientUnit` makes `lease-<key>-<step>.scope` in `lease-<key>.slice` with `PIDs=[shim]`, then the shim `execve`s: in its scope before its first instruction |
| Members | stamps, `TMPDIR` carriers (`KERN_PROCARGS2`), closure | the slice's `cgroup.procs`, `TMPDIR` carriers anywhere (`/proc/*/environ`), closure |
| Kill | `platform.Kill`, both OSes: `sig` to each member by verified stamp, members born meanwhile included, grace, then `SIGKILL` until none is left, failing 5 s on | the same loop; before each round of `SIGKILL`, `cgroup.kill` on the slice or scope when it holds only members (unprivileged, E2), so carriers outside, such as a launcher's own `systemd-run` scopes, get verified signals only. At delete, stop `lease-<key>.slice`, which otherwise stays active while empty (P5) |
| Watch | its own child by the reap; an adopted process by `kqueue NOTE_EXIT`, its start time polled when the kernel refuses the registration | its own child by the reap; an adopted process by pidfd, then its start time; `memory.events` `oom_kill` |
| ListenerOf | each given process's fds (`PROC_PIDLISTFDS`), then `proc_pidfdinfo` on its sockets | each given process's socket inodes (`/proc/<pid>/fd`), matched against one `NETLINK_SOCK_DIAG` dump per family filtered to `TCP_LISTEN` (P1: `/proc/net/tcp` grows with the machine's rows and crossed 2 ms at about 5,000) |
| Clone | `clonefile(2)`: `cow` | plain copy (ext4 has no reflink on OVH, measured) |
| CPU, CallUse | `host_statistics` `HOST_CPU_LOAD_INFO`; per member `proc_pid_rusage` (self and reaped children; memory its `ri_phys_footprint`), mach units by `mach_timebase_info`. One sample over 20 members: 3 to 8 ms, the process-table scan dominating (measured, 1,600 processes, load 15 on 12 cores) | `/proc/stat`'s `cpu` line; per member `/proc/<pid>/stat`'s `utime`, `stime`, `cutime`, `cstime`, and its `rss` in pages |

The Linux backend needs a systemd user manager, which OVH has. `lease setup` writes the activation units with the settings P5 needs: on the Mac a LaunchAgent with `Sockets`, `ThrottleInterval` 1, `AbandonProcessGroup` and no `KeepAlive`; on Linux `lease.socket` with `TriggerLimitIntervalSec=0` and `lease.service` with `StartLimitIntervalSec=0`. With the defaults, the Mac relaunch waits 10 s and the Linux socket fails after five quick idle exits until someone runs `reset-failed`.

**Why a scope per step on Linux.** A scope has no main process. A launcher such as `pnpm -s sandbox up` exits 0, and the daemons it started stay in its scope (2/2, E2). A oneshot service without `RemainAfterExit` kills them at once; with it, it reads `active (exited)` after `cgroup.kill`, a state that lies. A dash in a slice name means nesting, so `lease-q8rt5.slice` is a child of `lease.slice` by name alone.

**Ports.** The band is 20000 to 32767 everywhere, below both ephemeral ranges (macOS 49152 to 65535, OVH 32768 to 60999). A claim lives in the reducer only (I7). While a step is down nothing is bound, so a connection to a shed lease is refused at once (0.00 s, measured), where a bound, non-listening hold made it hang for 2 s and blocked no other binder on the Mac (review 1). A resume keeps every port. Moving one a foreign process took meanwhile, with a `WARN` (E3: only then), is not built. Today the resumed step fails, or I8 answers `foreign`. A taken fixed port is `foreign`.

**What T3's scopes force on Linux** (lane C, read in T3's code). T3 stops an agent's `t3code-claude-*.scope` when its session ends and the whole agents slice when its server starts, so the CLI never forks a long-lived process: the daemon spawns every proc, launcher and `exec` into `lease.slice`, whose `CPUWeight` comes from machine config (`[linux] slice_weight`, set to match the agents' weight on OVH). A `systemd-run --scope` from inside an agent's scope moves the launcher out, and stopping that scope leaves the daemons alive (E2). `lease run`'s command stays in the agent's scope on purpose, under T3's memory cap; an `exec`'s command leaves it, bounded by its CLI's life.

**Memory.** `lease` caps no memory and stops nothing for it; new work waits below the machine's memory floor (§4.4, I21). On OVH, long-lived servers run in `lease.slice`, which has no limit, instead of the agents slice (`MemoryMax` about 27.2 GiB); test runs, builds and `tsgo` stay inside it through `lease run`. The slice protected little: 33 of 38 OOM kills were machine-wide. The read-only proof of need is to sum RSS by role in those kills' task dumps; only if stack services held more than the agents slice's roughly 4 GiB of headroom does `lease.slice` get one static `MemoryMax`. `lease ls --all` shows its `memory.current` and `memory.events`. On the Mac a container's memory is its VM's size.

**OOM priority** (Edo, 3 Dec). Everything `lease` starts runs at an `oom_score_adj` of at least `[memory] oom_score_adj`, 1000 by default: an absolute value chosen to rank above any agent, never an offset from the agents' score. The kernel picks its victim by footprint plus `oom_score_adj` × RAM / 1000 (`oom_badness`, `mm/oom_kill.c`), so at 1000 a run dies before an agent unless the agent's footprint is larger by more than (1000 − its score) / 1000 of RAM. What agents inherit differs by machine, which is why the value is absolute:

- Under T3's defaults `claude` runs at 800, and what it starts inherits 800.
- On OVH, T3's server and sshd run at -900 under their protection drop-ins, and work started from them directly, or over ssh, inherits it; T3 raises each agent's `claude` to 800, so an agent's shell and its children read 800 (measured on OVH, 4 Dec). The jobs in the 2 and 3 Dec OOM kills ran at -900 (ffmpeg, Chrome, Node render workers, Docker-launched work), and across 66 kernel OOM events on 2 and 3 Dec the kernel killed journald, dockerd and logind first and the jobs last (measured on OVH, 4 Dec).

Each process reads the score it inherited and raises it to the configured value when lower, never lowering it. Raising needs no root; lowering below what a privileged writer set needs `CAP_SYS_RESOURCE`.

- **Leased processes and exec's commands**: the daemon raises the shim, which waits on its pipe, before it execs the program, so the program and all it forks run at the score from their first instruction.
- **`lease run`'s command**: the CLI raises itself just before it starts the command, which inherits the score. The CLI shares it, and its death ends the call, which stops the command (I12).
- **`lease`'s own containers**: `docker run --oom-score-adj`, which dockerd, as root, sets on the container's processes.
- **Containers a command starts itself** (`docker run` or `docker compose up` inside a test) cannot be raised by `lease`. They are dockerd's children, not the command's, and run as root or as the image's user: writing another user's `/proc/<pid>/oom_score_adj` is refused without privilege, and dockerd has no daemon-wide default score for containers. Reaching them would take root, or the Docker socket's root-equivalent access, and AGENTS.md sends missing access to Edo, never around him. So they keep what dockerd gives them; the floor still counts their memory, and on OVH `systemd-oomd` watches their scopes. A container started through `lease get container` gets the priority.
- **macOS has no equivalent.** Jetsam's priority bands belong to the kernel and launchd, through private calls an unprivileged process cannot use for its children; `[memory] oom_score_adj` does nothing there and reports nothing.

---

## 7. Worked examples

Each file in `recipes/` parses with `tomllib`. Line counts are `wc -l`, then content lines (measured). Each uses only §5.2's schema.

| Recipe | Lines | What it shows |
|---|---|---|
| `eve.lease.toml` | 55 / 39 | The shape before unit E3: `sandbox` and `practice` launch eve's CLI inside a granted state home (`leaves = true`, `converges = false`, a JSON or file `output` for exports, a graceful `stop` that keeps eve's resume marker); `test-db` and `comments-db` are packaged PostgreSQL 17 clusters, the second with pgvector. Unit E3 lands it in eve without `--instance 1`, which selects eve's `lease` adapter. CI runs 16; aligning it is a later eve cleanup (Edo's ruling) |
| `gtm.lease.toml` | 54 / 35 | gtm's own `lease.toml` (gtm's lease change at `fcb0ae0`): `sandbox` with exports from gtm's JSON, its switches as params and 1,800 s for a cold `--dev` start; `workos` claims port 5173 exclusively, since WorkOS redirects only there, and passes it to gtm's `up`; `gate-db` on CI's PostgreSQL 18, which the Mac's Homebrew has and OVH answers `unsatisfiable` for until `lease setup pg 18`, with a password and a job that writes, migrates and bootstraps its env file |
| `pronta.lease.toml` | 31 / 23 | `db` with a migrated template keyed by `drizzle/**`; `dev` on a granted port; `s3`, MinIO as a `container` with its data in the lease and the bucket made by `curl --aws-sigv4` (not run here). Zero pronta changes |
| `rails.lease.toml` | 29 / 23 | A stack nobody designed for: a `db:prepare` template, Redis as a `proc`, puma with `-P ${dir.scratch}/server.pid` so leases in one checkout do not collide, Sidekiq |

- **eve:** `lease get sandbox --pg --api --seed`; `lease run sandbox name=sandbox -- pnpm playwright test e2e/findings` on that same lease; `lease run test-db -- node --test packages/database/src/queries/user-connections.test.ts` on a cluster of its own, even with another such run in the same thread. Its Postgres socket path is 28 + 67 = 95 bytes, under the 100 checked (computed). `WEB` and `SERVER` come from eve's JSON, and I8 checks both before `READY`.
- **gtm:** five verifiers in one checkout each get their own sandbox root, ending gtm's one-sandbox-per-checkout serialisation (F8). `socket_tail = 40` is a guess. gtm's seed cache is a `need` template its `up` asks for (unit G1), so nothing a gtm lease uses lives outside its folder.
- **pronta:** `lease run db --ports E2E_PORT -- pnpm e2e` gets its own port and `TMPDIR`, which isolates `os.tmpdir()/pronta-e2e-storage`. `S3_ENDPOINT` comes from `addr.api`, right even when the Mac falls back to the container's IP.
- **Rails:** `lease run db -- sh -c 'DATABASE_URL=$TEST_DATABASE_URL bin/rails test'`. A Django and Celery stack has the same shape.
- **A timing run on a busy machine** (§4.4, I20), any project. At 10:00 a plain run A starts that runs for an hour or more; at 10:05 `lease run --quiet --max 3600 -- <bench>` opens Q, which reaches the head and waits on A. A plain run B opens at 10:20 and starts at once, since Q's window ended at 10:05:30. At 10:35 Q has waited `QuietDrainAfter`, and the machine drains for it: a plain run C opened at 10:40 with `--max 100` waits, and at its `--max` prints `waiting: draining for quiet: 2 running, Q waiting 35m0s`, while a `lease run` that B's command opens inside B's tree starts at once (I15). `lease why Q` lists A and B with their pids, commands, owners and ages, and says the drain began at 10:35 and refuses Q at 11:05. B ends at 10:50. If A ends by 11:05, Q is held then, drained, and C, rerun with `--max 3600`, starts when Q's run ends. If A runs past 11:05, Q exits 3 at 11:05 naming A, and C starts at once.

---

## 8. Mapping to evidence

| Class | Mechanism | Left unprevented |
|---|---|---|
| F1 kills of another's processes | No name or port is a kill target (I3). `lease why` answers whose a thing is. The kill guard refuses raw kills of another owner's leased process. A cluster per lease and per call, so tests cannot drop another's databases. Shared daemons are skipped by membership | Raw kills of processes no lease owns |
| F2 lifetime tied to the shell, harness or T3 | Long-lived processes run in lease's own units, outside every agent tree. Owner liveness is a durable record, so a usage-limit pause or a T3 restart is Active. A daemon restart ends no call. T3's kills, emulated from its code, left lease's processes alone 3/3 per OS (P5) | A genuine T3 restart is still unrun; unit L9 runs it |
| F3 orphans and leaks | Every leased thing has an owner whose end sheds and then deletes it (L1), re-read in batches while the daemon runs. `lease run` and `exec` stop their call's leftovers, including a timed-out test's Chrome. Postgres IPC is recorded and reclaimed | Processes started by hand |
| F4 port collisions, wrong server | Band ports, unique (I7); a shed lease's ports are unbound, so connections are refused at once. Every probed port and exported URL checked at `READY` and on reuse (I8). The `serves` warning | A URL an agent kept to a shed lease's port that a foreign process then took; a fresh `get` is always checked |
| F5 shared Docker VM stop, context switch, resize | No shared VM: each Mac container is its own VM, sized by its request. No driver touches the Docker context | Raw `colima` or `docker context use` |
| F6 VM and container leaks | Labelled objects, destroyed by label reread. Memory and disk return to macOS at removal | Hand-made containers |
| F7 wrong Postgres version or setup | `major` required; package binaries; extensions checked; I9; exact `max_connections`; short sockets; migrations as a keyed template | CI's 16 against 17 until eve's CI moves |
| F8 app stack identity and isolation | A state home per lease; holds for other owners; `--for root` | A `--for root` lease after its creator's worktree is removed |
| F9 overload | One opt-in quiet grant for timings, bounded both ways (light waits for at most one hold, a hold lasts at most 30 min), admission per call tree, each run's CPU recorded, `LOAD=` on every result | Outside load gates nothing |
| F10 disk leaks | Per-call and per-lease `TMPDIR` removed at end or shed; homes at delete; templates capped at three per family; `--platform` (33.8 against 5.3 GiB) | Tool caches and Playwright outputs (out of scope) |
| F11 slow cold starts after cleanup | A shed keeps data until the delete confirm; eve's graceful `stop` keeps its resume marker, before a shed and before a restart; new databases are clones | A cold start after a real delete, by design, including a settled thread reopened after its leases were deleted (Edo's ruling) |
| F12 cleanup of something in use | Holds keep a lease for every user; `stop` and `rm` refused while held; a `get` during teardown resumes; no input rerun under another user | Playwright's browser GC setting |

---

## 9. Delivery

### 9.1 Order

§14 is the build plan: the units, the check that ends each, and the repo each lands in. Four rules order it:

- **Proof before change.** eve's parity harness and fixer bench exist, and measure their own spread, before any eve code moves.
- **Separation before use.** eve's mechanism moves behind its seam, unchanged, before eve takes anything from `lease`.
- **`lease` proven before any repo depends on it.** eve's and gtm's client units start once the CLI unit passes its real-OS suite on both machines.
- **gtm migrates and deletes in one unit.** gtm's sandbox has no user but agents, so its client lands with the deletion of its own mechanism, and no second path survives.

`lease doctor --strays` reports hand-made clusters, Colima profiles, containers, SysV ids no lease recorded, and launchd jobs whose environment names a lease folder, once; removal waits for Edo. `docs/final-cleanup.md` runs last, as unit C1.

### 9.2 Production: behaviour unchanged

Production runs eve's sandbox mechanism today. The practice host calls `allocatePorts`, `spawnService`, `startPostgres` and `seedStoreFor` (about 1.8k lines), and `academy up` also runs the dev sandbox's `up` on instance 0, plus instance 98 on a seed-cache miss (about 3.9k lines, the host's set a subset; lane D, measured). Unit E2 moves exactly that code behind eve's seam as the `self` adapter, moved rather than rewritten, so Railway, the academy-dev droplet and Edo's review stack run the same instructions at the same cost. E2 is the only unit that changes code the Academy runs, and E1's harness proves it unchanged; the Academy takes it through its own pin bump, which is the Academy's change, not a unit here. eve's mechanism lives in one place: `self` serves production, the fixer and lease-less laptops, and the `lease` adapter serves agent machines.

Production gains such as no instance 0 or fixed container ports are optional, proven separately by the same harness, and owned by the Academy thread, not this design.

**`lease` never runs in production (Edo's ruling).** It would put a developer tool, built for agents, inside a production container. Railway containers have no systemd, so it would need another platform backend, and an owner source for learner sessions, widening `lease` from agents to any program holding resources for anyone. None of that reduces cost or problems for production.

### 9.3 The cloud fixer: eve's standalone path

The fixer never runs `lease` (Edo's ruling). Five facts read in eve's `scripts/fixer/box/` at `origin/dev` show the ruling costs nothing (measured):

1. **Its network jail.** The gate and the named tests run as `fixer-tests` in a network namespace of their own with only loopback (`isolated`, `unshare --net`; `verify.ts`'s runner). `lease` runs long-lived services in its own units, outside the caller's tree and so outside that namespace: a jailed test could not reach a leased Postgres over TCP. A namespace-aware spawn is a feature no agent machine needs.
2. **No systemd and no socket activation.** The box is `node:24-bookworm` with `tini` as PID 1. It would need a third backend (the Mac's `setsid`, stamps and closure on `/proc`) and a `lease daemon` that `run.sh` starts per user, closing fd 3 so Railway's exec returns.
3. **Two users, empty environments.** `fixer-tests` and `fixer-judge` each run a sandbox, so two daemons with disjoint bands; every user switch is `env -i`, so `sandbox.sh` must set an owner pinned to the box (`pid:1@<start>`); `sandbox.sh read` and `guard.ts` assume the state home under eve's folder in `~/.local/state/`.
4. **Two generations.** The box's scripts come from main's sha and drive dev's head on a request run, while an incident run uses main's sandbox, which has no `lease.toml`. `sandbox.sh` would carry both paths: a compatibility shim.
5. **Nothing to gain.** Each box lives for one run and is destroyed; `run.sh` already kills each user's processes (`pkill -KILL -u`) and wipes the sandbox's files between passes (`fresh_sandbox`). No failure `lease` prevents is open there.

**The minimal standalone path.** The fixer keeps running `pnpm -s sandbox up --pg --api --findings-next --seed --instance 1`, which selects eve's `self` adapter, unchanged: no change to the box, its scripts or its users. Its bench runs at base and candidate on every eve change to the sandbox, because the fixer is unpinned (§5.4).

**What it means for the full handover.** The handover is complete where `lease` runs: on agent machines eve's and gtm's sandboxes make no resource decision. eve's own mechanism stays whole, because production needs it and the fixer and lease-less laptops are its other users; it lives in one place, behind one seam. A teammate's laptop rides the same `self` path, so no human ever needs `lease` (finding 16).

---

## 10. Size

Estimates (guess), Go, excluding tests: core reducer 1,150; recipe, plan and hooks 550; world (executor, redo log, ports, owner batches, templates, idle exit, client API, call re-attach) 1,300; platforms 520 (macOS) and 480 (Linux); CLI and server 850. **Core total ≈ 4,850.** Kinds and drivers: `pg` 500, `container` 800. `lease-t3` 900, in the lease repo as its own binary, outside the core. DST harness 1,900. In eve: the seam is a move; the `lease` adapter ≈200 lines.

Measured at 35df076 (3 Dec), in Go lines without `_test.go` files, blanks and comments included. `core` (reducer, recipe, admission) 5,849; `journal` and `world` 1,623; `platform` 725 shared, 1,283 macOS, 1,418 Linux; CLI and daemon (`cmd/lease`, `daemon` and its packages, `config`, `wire`, `probe`, `kind`, `owner`) 8,445. **Core total 19,343.** `pg` 1,624; `container` 1,530 with both drivers; `lease-t3` 1,418 with its hooks and installer; DST harness 3,757; the fake platform, the shared suites and the check scripts 5,766. `_test.go` files add 11,389. Every count is `git grep -c '' <commit> -- '*.go' ':!docs/research'`, summed per package.

Concepts an implementer holds: **lease, owner, hold, call, phase, grade, step, mark, plan, quiet, template**: eleven. An agent holds a lease, its name and eight verbs; a sandbox holds five methods. Against v1's 13 resource kinds, 4 grades, 10 states, 3 slots, router, socket proxy, pins, reclaim, cache API, Swift helper, shared VM lifecycle and legacy mode, this design has 2 kinds, 3 grades, 7 states (10 as built: the listener check, the added procs' stops and the folder's removal have their own), 1 slot and no lifecycle timer.

---

## 11. Proofs, risks and decisions

**Proofs.** P1 to P5 ran on 30 Nov on the Mac and a local Linux VM (`docs/research/proofs/RESULTS.md`), and their consequences are folded in above. Four legs are still open. Each is now the acceptance check of the unit it belongs to (§14):

| Open leg | Unit | Result that changes the design |
|---|---|---|
| P1 on OVH: `ListenerOf` with `sock_diag` at OVH's real TCP row count | L4 | p50 above 2 ms: I8 runs at `Ready`, at resume and after `Degraded` only |
| P4 on OVH: eve's cold start with a seed miss, three runs | E3 | The slowest run times two above 600 s: the default rises to it |
| A genuine T3 restart on the OVH box, with leases running | L9 | A leased process killed, or a lease shed: `lease-t3` stays in shadow mode until the cause is fixed |
| gtm by a run: its convergence and its cold start | G1 | A rerun that restarts or wipes kept stacks: gtm's recipe says `converges = false`. A cold start over 300 s: the default rises |

**Risks.**

1. *A persistent owner-source misread.* The two-step delete stops a misread that lasts one read, not a repeated one. `ended` only for settled or deleted threads, schema pins that answer `unknown`, and a shadow mode with zero Ended answers for open threads before grades act, are the guards.
2. *Two adapters in eve.* A change to eve's services must work under `self` and under `lease`. Both are gated on every change to the sandbox: `self` by its tests, the harness and the bench; `lease` by its real-OS check (§5.4).
3. *Apple `container` is young* (1.0 in June 2026). Localhost publishing failed for about 100 minutes at first, likely until a Local Network prompt was approved (guess); the IP fallback covers it. `npm i` inside a container took 6.4 s against 1.4 s on the shared-VM runtimes (one run, unprofiled).
4. *macOS membership depends on `TMPDIR` and the closure.* A process that carries no readable mark (an Apple binary, or a moved or cleared `TMPDIR`) and is born and orphaned between two scans is lost when it also leaves the command's group: launchd adopts it, it leads its own session, and no public interface keeps the parent it was forked from. A double fork with `setsid` does that. Measured 5 Dec: `lease run -- sh -c 'env -i perl escapee.pl; sleep 3'`, whose script forks, calls `setsid` and forks again, kept one core busy at ppid 1 after the call ended. Closing it needs a grant: the Endpoint Security entitlement (fork events with the original parent), or creating a coalition per call, which a non-root process is refused (`EPERM`, measured). On Linux the call's CLI adopts such orphans (rule 4). `lease doctor` reports unmarked processes whose cwd is in a lease folder.
5. *Separating eve's mechanism is a move of live code.* E2 changes no behaviour by intent; E1's harness at pin against candidate proves it, and the Academy's pin keeps it away from production until then.
6. *T3's state database is private.* `lease-t3` answers Unknown on a schema it does not pin, which keeps everything but stops shedding until updated.
7. *Unbounded `lease.slice` memory on OVH.* The read-only OOM analysis decides it.
8. *Colima's removal.* eve's `--inspector-docker` assumes Colima, and lane D ran the parity harness under it. E1 runs the harness and the fixer bench on OVH's native Docker, which is amd64 with cgroup v2 like Railway, and `docs/final-cleanup.md` checks that `--inspector-docker` has another engine before Colima goes.

What else is unmeasured sits in its unit's check: fsync on OVH's NVMe (L2), template clones on ext4 and on APFS below 321 MB (L5), many Apple containers at once (L6), and the owner batch's read time on T3's database (L7).

**Edo's decisions**, each with my default:

1. On OVH, a static `MemoryMax` on `lease.slice` after the OOM analysis? Default: no line unless stack services exceed 4 GiB in most machine-wide OOMs.
2. The Mac's default container size when a request names none (Apple's own is 4 CPUs and 1 GiB, which undersizes a browser). Default: 4 CPUs and 4 GiB (guess).

---

## 12. Rejected alternatives

| Alternative | Why rejected |
|---|---|
| **Wrap each runtime through a machine interface (v1)** | Schemas, nonces and a legacy mode, because v1 did not own the state home. Granting the home makes delete a folder removal plus a unit stop |
| **`lease` in production** | Edo's ruling. A developer tool inside a production container, another platform backend for no-systemd containers, and a scope widened beyond agents, with no cost or problem it removes there (§9.2) |
| **`lease` on the cloud fixer** | Edo's ruling. Its network jail, no systemd, two users with empty environments and two sandbox generations, for no failure left open there (§9.3) |
| **A rewritten container-native runtime for the Academy** | A rewrite of every production lifecycle path at once, which lane D rated high risk; moving today's code as is gives the same separation with no behaviour change |
| **Eve's services as recipe `proc`s (an earlier draft's stage 4)** | A second description of eve's services beside the one production and the fixer run; the client API gives `lease` the same ownership through eve's own code |
| **Leave the sandboxes' own arbitration beside `lease`** | Two arbiters disagree: eve's slot cap against `lease`'s admission, eve's memory refusal against `lease`'s grants (lane D). On agent machines only the `lease` adapter runs |
| **Grants patched into eve's allocator (`LEASE_PORT_*`)** | It keeps eve's allocator and adds a second. The `lease` adapter's `port` replaces the allocator there instead |
| **Port holds while a step is down** | On the Mac a bound, non-listening socket blocks no binder and makes connections hang 2 s (review 1); unbound, they are refused at once |
| **A `step` method in the client API** | A sandbox restarts its own services by `release` and `spawn` by name; its static stack is one launcher |
| **A `docker-api` kind and `socktainer` in v1** | No repo uses the Docker API from an agent path (review 1, grep) |
| **A shared Docker VM on the Mac (Colima, OrbStack)** | Colima idles at 1,145 MiB, never returns memory or disk, and starts in 12.7 s. OrbStack idles at 645 MiB, is a paid GUI app, and edited `~/.zprofile`, `~/.ssh/config` and the CLI plugins on first launch. Either needs a grace timer |
| **Postgres in containers, or from source** | Edo's ruling. Packages give exact majors with pgvector by absolute path |
| **Settled threads as dormant, ended only at archive** | Edo's ruling: a thread's resources end when it is settled. He never archives, so those leases would never end |
| **gtm's mechanism kept as a `self` adapter** | Edo's ruling: gtm's sandbox is agent-only, so a second path would have no user |
| **`/proc/net/tcp` for the Linux listener check** | It parses the machine's whole table: 4.6 ms p50 at 5,105 rows, up to 29.5 ms at 12,389 (P1) |
| **A shared Postgres cluster per toolchain** | Faster to clone, but eve's tests drop and create fixed-name databases and roles, settings cannot be exact per lease, and one OOM kill restarts every lease's backends (§5.1) |
| **An environment variable mark (`LEASE_MARK`), or any variable holding a lease path** | eve's allowlist drops the first (0 of 35, E1); the second claims an agent's own `lease run` command through `PWD` |
| **A `.service` per step** | Without `RemainAfterExit` it kills a launcher's daemons; with it, its state goes stale after `cgroup.kill` (E2) |
| **One atomic file per lease instead of a journal** | Two `F_FULLFSYNC`s per `get` reach 16.5 to 17.6 ms p99 of 20 ms (E4-mac) |
| **A journal of inputs replayed through the reducer** | A newer reducer replays an older release's inputs into a different state; a redo log of resulting states does not |
| **A kill-only shed, or a restart that kills a launcher's processes** | eve then restarts clean and loses threads, sign-ins and blobs (E5) |
| **`lease.toml` from a git ref, parsers for old majors** | Clean break (Edo's ruling) |
| **A token or environment variable for client auth** | Peer credentials plus membership identify a caller exactly, with nothing to leak or forget |
| **Any lifecycle timer: TTLs, heartbeats, idle detection, a VM grace** | A timer reaps paused agents and approximates what the owner's record states exactly. The one exception is an owner no source can answer, which has no record to state it: its leases go after `UnansweredIdle` unused (§0, with the data that sets it). Bounds on one operation (`ready_within`, `stop_within`, `--max`, `LightWaitMax`, `QuietHoldMax`) are not lifecycle timers, nor is the Mac daemon's 1 s floor, which launchd's throttle imposes (P5), nor the CPU sampler, which runs only while a call is open, since no OS event says what a call used |
| **Out-of-process providers; recipes as code; plug-ins that destroy** | The label check must sit where the deletion happens, and teardown must not need the plug-in that made a thing |
| **Repo code at delete** | Up to 120 s, at whatever commit the checkout is now on |
| **`lease run` inside lease's units** | The work that ran away (tests, `tsgo`) would leave T3's capped slice |
| **Memory caps, memory-demand stops, start and heavy queues, CPU or load gating** | Edo's rule; no measured benefit; a text cap once cost a 46-minute wait (A). The memory floor (I21) is none of these: it caps nothing and stops nothing that runs, and only new work from outside running calls waits |
| **Admission by each command's learned memory peak, or pausing running work under pressure** | Not yet: the pressure plan's experiment decides both. A peak needs learning per command first, and a pause frees memory only where the kernel can move it (`docs/plans/pressure-admission-plan.md`) |
| **A `*.localhost` router; a Docker socket proxy** | I8 checks URLs at every `get`; the leaks in evidence are of containers `lease` labels itself |
| **Copy-on-write checkout clones; disk reclaim; cache stores** | No reflink on OVH; zero host `ENOSPC` (A); templates are the only store |
| **A VM per lease, a fork verb, memory suspend, wake-on-request** | No failure in evidence needs them; a suspend that keeps memory frees nothing, and wake-on-request needs a linger timer |
| **SQLite; a restart policy or `restart` verb** | A redo log needs no query engine; `get` converges a degraded lease and the client API restarts a sandbox's own service |

---

## 13. Review 1, finding by finding

| # | Finding | Fix, or why accepted |
|---|---|---|
| 1 | A daemon restart deletes a database a running test uses | Calls are journaled with their CLI's handle; `call:` is Active while that process lives; a lost connection ends nothing and the CLI re-attaches; at the CLI's exit the call's marked processes stop first, then its holds go (§2.3, I12, I13) |
| 2 | Stage 1 deletes `resume.ts` | `resume.ts` and `strayInstalls.ts` are state and checkout integrity: kept under both adapters. eve deletes nothing from `self`, which stays a supported path (§5.4) |
| 3 | A degraded launcher's restart wipes eve's data | A converging launcher reruns over its live processes; eve's does not converge (P3), so its `stop` hook runs first; every stop runs the hook (rule 3, §2.2) |
| 4 | An input change restarts a server under another holder's test | Rerun only with no other call or holder live; else serve as is with a `WARN` (I4, §2.2) |
| 5 | One wrong `ended` refuses new leases forever; reads milliseconds apart | `State.Ended` is gone; only a delete commit is final (I6). The confirm needs a later batch triggered by an outside event. `ended` only for settled or deleted threads, and shadow mode first (§2.2, §5.3) |
| 6 | A start that never readies blocks quiet, waiters and idle exit | `ready_within` on every step, default 600 s, at most 3600 (I16); P4's slowest start doubled is 247 s; G1's cold gtm seed took up to 594 s, so pg's `ready_within` param raises a template's bound |
| 7 | Leases of ended owners leak while the daemon runs | Owner batches on every CLI connection, hint and transition, off the command path (§5.3, L1) |
| 8 | Mac port holds block nothing and make connections hang | Holds dropped on both platforms; claims live in the reducer; a resume keeps its ports, and moving a taken one with `WARN` is not built (§6) |
| 9 | Killing Postgres leaks SysV memory; 32 segments | `INT` before any kill, `lease rm` included; the cluster's IPC ids recorded at ready and reclaimed by verified id (§5.1, P2) |
| 10 | eve's `--launchd` heal revives killed processes | eve refuses `--launchd` inside a lease; `lease doctor` lists launchd jobs naming a lease folder (§5.4, §9) |
| 11 | `lease run <recipe>` shares one cluster between parallel runs | A recipe in `lease run` makes a per-call lease unless `name=` is given (§4.1) |
| 12 | The client API cannot express eve's verbs or recover after resume | Every method idempotent by name; `hello` lists `added`; restart and park are `release` and `spawn`, so five methods suffice (§5.4) |
| 13 | `lease exec` commands outlive the call | The exec's tree lives exactly as long as its CLI; stdio by `SCM_RIGHTS`; what must outlive it uses `spawn` (§4.1) |
| 14 | Stage 2 needs the no-systemd backend §9.2 rejects | The fixer does not run `lease`; it keeps eve's `self` path unchanged (§9.3) |
| 15 | Stages delete what the Academy runs before the harness exists | Reordered: harness and seam first, `lease` alongside, eve's client path last; `self` loses nothing, and gtm, with no production user, deletes its mechanism in the same unit as its client (§14) |
| 16 | Stage 4 needs teammates to install `lease` | Lease-less machines use `self`; no human needs `lease` (§9.3) |
| 17 | macOS membership blind spots; closure overrides a call mark | A readable `TMPDIR` mark always wins; one that names nothing goes to the closure; stamps remembered until exit, on the Mac in `stamps.json`, never journaled (§6). A process with no readable mark born and orphaned between scans: Linux adopts it in the call's CLI; on the Mac, open (risk 4) |
| 18 | The mark captures shared daemons | `[members] skip` in machine config; `lease why` shows `skipped` (§6) |
| 19 | A ready `get` will not fit 10 ms | Members' own sockets only; input hashes cached by stat; p50 ≤ 10, p99 ≤ 20 ms; I8 runs on every reuse, with `sock_diag` on Linux (P1, §6) |
| 20 | `get <recipe>` during `Deleting` contradicts I7 | The name frees at the delete commit; the new lease gets a fresh key (I7) |
| 21 | `Shedding{i, Resume}` leaves the stopped step undefined | A step is journaled down the moment its hook returns (§2.2) |
| 22 | Project names in the platform and recipes | The slice weight is machine config. Recipes only from the git top level: accepted, every repo in scope is one. gtm's shared seed cache is gone: unit G1 makes it a `need` template (§7, §14) |
| 23 | `docker-api` is ahead of its evidence | Dropped with `socktainer`; `--inspector-docker` stays outside `lease` (risk 8) |
| 24 | Owner identity can be copied | The peer is read by `SO_PEERPIDFD` or `LOCAL_PEERTOKEN`. The rest accepted: owners are one user's cooperating agents, and a stamper miss only lengthens a lease's life |
| 25 | Replay through a newer reducer differs | The journal is a redo log of resulting states (§3, Storage) |
| 26 | gtm's fixed port is only a mutex | The `workos` recipe passes the port to gtm's `up` as `--workos-port`, and `up` spawns Vite on it through `lease-client/1`. I8 checks the exported `WEB` URL's listener, so 5173 must be the lease's own (inferred from gtm's lease change) |

---

## 14. Build plan

Each unit is one change that lands on its own, leaves its repo working, and ends in the check named. Nothing starts on a unit before what it needs has passed its check. Sizes are guesses in Go or TypeScript lines, tests excluded unless named. In the work repos each unit is one commit, and the `pull-request` skill decides how units group into PRs.

| Unit | Repo | Needs | Runs beside |
|---|---|---|---|
| L1 core reducer and DST | `edoski/lease` | nothing | E1, E2 |
| L2 journal and executor | `edoski/lease` | L1 | L6, L7, E1, E2 |
| L3 macOS platform | `edoski/lease` | L2 | L4, L6, L7 |
| L4 Linux platform | `edoski/lease` | L2 | L3, L6, L7 |
| L5 Postgres provider | `edoski/lease` | L3, L4 | L6, L7 |
| L6 container provider | `edoski/lease` | L1 | L2 to L5, L7 |
| L7 T3 owner source | `edoski/lease` | L1 | L2 to L6 |
| L8 CLI and daemon | `edoski/lease` | L2 to L7 | E1, E2 |
| L9 the skill, grades acting | `edoski/lease` | L8 | E3, G1 |
| M1 memory floor and OOM priority | `edoski/lease` | L9 | nothing |
| E1 parity harness and fixer bench | the eve repo | nothing | every L unit |
| E2 eve's mechanism behind its seam | the eve repo | E1 | every L unit |
| E3 eve's `lease` client path | the eve repo | E2, L8 | L9, G1 |
| G1 gtm as a pure client, mechanism deleted | the gtm repo | L8 | L9, E3 |
| L10 the logbook on `lease` | the logbook repo | L9, E3, G1 | nothing |
| C1 final cleanup | the Mac; ticked in `edoski/lease` | L10 | nothing |

**Parallel lanes.** E1 and E2 run beside all of `lease` from the first day, since they change no behaviour. L3 and L4 run beside each other. L6 and L7 need only L1's types, so they run beside L2 to L5. E3, G1 and L9 run beside each other once L8 passes. The critical path is L1, L2, L3 or L4, L5, L8, then the slowest of L9, E3 and G1, then L10, then C1.

### `edoski/lease`

**L1. Core reducer and deterministic simulation.** Needs nothing. Size: 1,700 (reducer 1,150; recipe parsing and plan freezing 550) plus 1,900 of DST.
- Builds: the `core` package of §2 and §3, pure, with `go-sumtype` over every sealed interface, and the DST with fake platform, drivers, clients and owner sources.
- Riskiest assumption: seven states, three grades and the epoch express every teardown race with no further state. Killed early by: the DST's schedules for a `get` at every teardown stage and an Ended misread that corrects itself, written before any other fault.
- Check: 10,000 seeds green; a script that removes each guard of I1 to I19 in turn shows a seed failing for each; `core` imports no I/O package.

**L2. Journal and executor.** Needs L1. Size: 700.
- Builds: the redo log, `plan.json`, the executor with its fsync before a destructive effect or a new driver object, and L2's reconcile pass.
- Riskiest assumption: a ready `get` needs no fsync and a destructive effect one, on OVH's NVMe as on APFS. Killed early by: E4's fsync bench rerun on OVH before the replay code.
- Check: a log cut at every byte replays to its last valid record; the DST over the real executor, with a crash between any two effects, 10,000 seeds green; fsyncs counted per verb: zero for a ready `get`; fsync p50 and p99 recorded on APFS and on OVH.

**L3. macOS platform.** Needs L2. Beside L4. Size: 670 (backend 520, launchd activation and idle exit 150).
- Builds: §6's ten operations on macOS, the LaunchAgent with `ThrottleInterval` 1, the idle check at activation, the 1 s floor, and adoption after a daemon restart.
- Riskiest assumption: `TMPDIR` plus the closure finds every member of eve's sandbox when Go spawns it, as E1 found from Python (46/46). Killed early by: porting E1's membership check as the backend's first test, against `ps` and `lsof`.
- Check: the shared platform conformance suite (marks, membership, verified kill, exit watch, pid reuse, `ListenerOf` against `lsof` with 0 mismatches, `clonefile`); P5's benches, 120/120 calls and a 300-call burst with 0 failures; zero processes after an idle exit; a `SIGKILL`ed daemon leaves its children, adopted at the next call.

**L4. Linux platform.** Needs L2. Beside L3. Size: 690 (backend 480, `sock_diag` 60, units, shim and idle exit 150).
- Builds: §6's ten operations on Linux, `lease.socket` and `lease.service` with both limits at 0, scopes in `lease-<key>.slice`, and the slice stop at delete.
- Riskiest assumption, the open leg of P1: `ListenerOf` over `sock_diag` stays under 2 ms p50 at OVH's real TCP row count. Killed early by: running `tools/p1-linux` and `ss -s` on OVH on the unit's first day.
- Check, on OVH: the conformance suite; `ListenerOf` p50 ≤ 2 ms; 100 rapid and 300 burst activations with 0 failures; a step started from an agent scope survives that scope's stop; no `lease-<key>.slice` left after a delete; T3's kills emulated as in P5, 3/3.

**L5. Postgres provider.** Needs L3 and L4. Beside L6 and L7. Size: 750 (`pg` 500, template store 250).
- Builds: the `pg` kind of §5.1 with packaged toolchains, the content-keyed template store, the `INT` stop and the IPC reclaim.
- Riskiest assumption: the ids recorded at ready are exactly this cluster's, with the Mac's semaphore sets at inode+1 to inode+7. Killed early by: two clusters started at once beside a stray one, all `SIGKILL`ed, one deleted: `ipcs` shows only its ids gone.
- Check, on both machines: `lease get pg major=17 extensions=vector` ready; `major=16` refused as `unsatisfiable`; a `SIGKILL` then delete leaves 0 ids (8 on the Mac, 1 on Linux); one template build per key, waiters served; GC keeps three per family; template clones timed on ext4 and on APFS below 321 MB.

**L6. Container provider.** Needs L1. Beside L2 to L5 and L7. Size: 800.
- Builds: the `container` kind with the `apple` driver (Mac) and the `docker` driver (Linux).
- Riskiest assumption: Apple `container` runs many containers at once at their exact sizes and returns memory at removal. Killed early by: eight containers in parallel through the driver on the Mac, on the unit's first day.
- Check: the driver suite on both engines (create idempotent by mark; destroy rereads the label and spares an unlabelled look-alike; `List`; `Owner` for I8); on the Mac, `container system stop` only when no container at all runs, `builder stop` when builds reach zero, the published-port fallback with its `WARN`, `--platform` on every pull, run and build.

**L7. T3 owner source.** Needs L1. Beside L2 to L6. Size: 900, its own binary, outside the core.
- Builds: `lease-t3` (§5.3), the stamper and the kill guard hooks, and its installer's two machine-config lines.
- Riskiest assumption: T3's database records settled, deleted and helper membership durably, at a schema one pin can read. Killed early by: settling, reopening and deleting a throwaway thread on each machine while reading the answers (active, ended, active, ended).
- Check: a replay of T3's history gives zero Ended answers for open threads; an altered schema answers `unknown`; the owner batch's read time on T3's database measured; the hooks' tests green.

**L8. CLI and daemon.** Needs L2 to L7. Size: 1,450 (CLI and server 850; owner batches, client API, call re-attach and quiet 600).
- Builds: the eight verbs, `lease-client/1`, `lease setup` and `lease doctor`, with `lease-t3` attached in shadow mode: its answers are journaled, and grades ignore them.
- Riskiest assumption: a ready `get` of eve's sandbox fits p50 ≤ 10 ms and p99 ≤ 20 ms. Killed early by: wiring the ready `get` end to end first and benching it before any other verb.
- Check, the real-OS suite on both machines: the daemon `SIGKILL`ed at every fault point, during a `lease run` and an `exec` included, with leases and calls adopted and no command killed; a CLI killed mid-`exec` leaves no process of its call; a shed port refuses at once; eve's and gtm's recipes from `recipes/`, copied into scratch checkouts, start, shed and resume, and a degraded eve lease recovers by `stop` then `up` with its data; `[spawn] drop_env` holds; zero processes with nothing leased; the ready `get` bench.
- Known gap from L3 (1 Dec): a call's leftovers can't be killed through §6's ten operations, since `Kill` takes a lease key while `core.StopCall` needs everything carrying the call's mark. L8 adds a `Kill` by mark (or an eleventh operation) on both platforms, in the shared conformance suite. Built: `KillCall`, which also takes the call's recorded process groups.
- Known gaps from L6 (1 Dec, `docs/container.md`): `Kind.Owner` lists through the engine's CLI, 60 to 103 ms on the Mac and 21 to 27 ms on Docker, over a ready `get`'s budget, so L8 answers I8 from a cache of its own objects' ports; the core's I8 check reads loopback ports only, so a container address after the Mac's fallback goes unchecked until `CheckListeners` carries addresses; `lease setup` installs Apple `container` and its kernel.
- Client requirement (Edo, 30 Nov): Daedalus, the film pipeline in academy's `studio/`, relies on `lease run --quiet` for its takes and timing runs. Check: a 4-minute quiet call that runs `academy up`, the eve sandbox, a Chrome and ffmpeg inside its tree finishes without waiting on itself (I15), while renders started as `lease run` without `--quiet` wait for it. A render started outside `lease` is outside load: it is stamped in `LOAD=`, never held off.

**L9. The skill, and grades acting.** Needs L8. Beside E3 and G1. Size: the 40-line skill.
- Builds: the agent skill of §4, the kill guard and stamper enabled, and `lease-t3`'s answers switched from shadow to acting.
- Riskiest assumption: shadow answers match real thread states under Edo's daily use. Killed early by: shadow mode running from the day L8 lands.
- Check: a shadow window of seven days (guess) with zero Ended answers for open threads, and every settled thread's leases marked for delete; a genuine T3 restart on the OVH box with leases running, at a quiet time on the box (Edo, 30 Nov; the Mac relies on P5's emulation): no leased process killed, no lease shed. These close the last open leg of P5.

**M1. Memory floor and OOM priority** (Edo, 4 Dec, after OVH froze for an hour from memory exhaustion). Needs L9. Size: about 250 (core 80, daemon and platforms 120, CLI and kinds 50) plus 150 of DST.
- Builds: the floor of §4.4 (I21), with its reading as an input to the core; the machine reading on both platforms; `[memory] floor` and `[memory] oom_score_adj`; the raised score on every Linux spawn, on `lease run`'s command and on `lease`'s Docker containers (§6).
- Riskiest assumption: one machine-wide reading, taken at each open and once a second, holds back new work early enough without knowing what each run will need. Killed early by: the 4 Dec freeze's shape (runs admitted into a full box), which the floor answers whatever the runs' sizes; what it cannot answer, a single run larger than the headroom, stays for the pressure plan's experiment.
- Check: 10,000 seeds with I21, each of its three guards removed failing a seed; the daemon's in-process floor test; on the Mac, the floor reads the machine and a `1T` floor holds a new run; in CI's Linux real-OS job, a run's command, a leased server and an exec's command read `oom_score_adj` 1000, and the `1T` floor holds a new run; on OVH, `docs/linux.md`'s install checks.

### the eve repo

**E1. Parity harness and fixer bench.** Needs nothing. Beside every `lease` unit. Size: 700 of scripts (guess).
- Builds: lane D's harness (§4 there) as a rerunnable script, reusing `practice/soakDriver.ts`, `parityMasks.ts` and `parityText.ts`, and a base-against-candidate runner over `scripts/fixer/box/bench.sh` and `summarise.py`. Both run on OVH's native Docker, through a T3 thread on the box and only while the box is quiet (Edo, 30 Nov), the Academy image sized to Railway's 24 GB and 8 vCPU. The two-path rule of §5.4 goes into `docs/operations/local-sandbox.md` and eve's PR rules.
- Riskiest assumption: pin against pin gives identical request outcomes, so the harness can see a change. Killed early by: running pin against pin, three runs, before any candidate exists.
- Check: pin against pin, three runs: identical outcomes and lifecycle sequences, resource spread recorded; the bench at base against base, three runs: equal.

**E2. eve's mechanism behind its seam, unchanged.** Needs E1. Beside every `lease` unit. Size: a move of about 3.9k lines, plus about 150 for the interface.
- Builds: eve's ports, locks, registry, spawning, Postgres, seed store, slots, memory guard and `resume.ts`'s ports behind one interface with one adapter, `self`. No flag changes; nothing is deleted.
- Riskiest assumption: a move changes no behaviour, process groups, lock timing and import side effects included. Killed early by: moving the port allocator first and running one harness pair on it.
- Check: the harness at pin against candidate, three runs per arm: identical outcomes and lifecycle sequences, resources within the pin's spread; the bench equal at base and candidate; the academy↔eve contract (lane D §1.1) unchanged byte for byte; eve's suite green.

**E3. eve's `lease` client path.** Needs E2 and L8. Beside L9 and G1. Size: 300 (the adapter about 200, selection and refusals about 100), plus `lease.toml`.
- Builds: the `lease` adapter (§5.4); its selection inside a lease with no `--instance`; the refusals of an agent caller outside a lease where `lease` is installed and of `--launchd` inside one; eve's `lease.toml` at the repo root, `converges = false`, without `--instance 1`.
- Riskiest assumption: eve's services run as before when `lease` spawns them with an environment built from nothing plus what eve passes. Killed early by: spawning each of eve's nine services through `lease api spawn` with the env of its spawn spec and comparing health with `self`, before the adapter exists.
- Check, on both machines under `lease`: the sandbox starts, sheds and resumes with its threads and sign-ins; a killed service degrades the lease and the next `get` restores it with its data; `restart web` keeps its port; the adapter holds no port probing, locking, spawning or cluster code (grep); the harness and the bench equal at base and candidate, since `self` is untouched. The open leg of P4, on OVH: three cold starts with a seed miss, the slowest times two under 600 s.

### the gtm repo

**G1. gtm as a pure client, its mechanism deleted.** Needs L8. Beside L9 and E3. Size: 300 added; about 1.2k deleted, plus their tests (guess from file sizes).
- Builds: gtm's `lease` adapter (`port`, `spawn`, `need` with the seed template), the refusal outside a lease, `lease.toml` as in `recipes/gtm.lease.toml`, and in the same commit the deletions of §5.4.
- Riskiest assumption: gtm's `up`, rebuilt on idempotent `spawn` and `need`, still converges, and its app verbs need nothing the deleted mechanism held. Killed early by: the open leg of P3, run first: today's gtm inside a grant, one stack killed, `up` rerun, other pids and data checked; then the server stack alone ported to `spawn` and the same run repeated.
- Check: gtm's suite green, `integration/sandbox` included (it uses `src/sandbox/`, which stays); under `lease` on both machines, five verifiers in one checkout get five sandboxes; a killed stack degrades the lease and the next `get` restores it with its data and the other stacks' pids; `workos` holds 5173 alone; a second lease hits the seed template. The open leg of P4: three cold `up --dev` starts with a template miss, the slowest times two under 600 s. G1 measured 284 to 594 s under load, which fails that bound. pg's `ready_within` now lets the seed's need ask up to 3600 s, but gtm at `fcb0ae0` neither passes it nor lifts its own 600 s seed timeout: a gtm follow-up. The recipe's launcher has 1,800 s, which caps any bound above it.

### The machine

**C1. Final cleanup.** Needs L10. Size: one session on the Mac.
- Builds: the checklist in `docs/final-cleanup.md`, ticked in `edoski/lease` as each item is done.
- Riskiest assumption: nothing still depends on Colima, Lima or the Colima Docker context. Killed early by: `lease doctor --strays` plus a grep of every repo under `~/dev` and of `~/.claude/skills` for `colima`, `lima` and `docker context`, before anything is removed.
- Check: the checklist's last item: no VM running, no leftover disks, and `lease` on Apple `container` working.

### The logbook

**L10. The logbook on `lease`.** Needs L9, E3 and G1. Size: 150 (guess). Added by Edo's ruling of 30 Nov, so the logbook and `lease` never both manage one sandbox.
- Builds: the logbook's `env` start and release replaced by `lease get <recipe> --for root` and a release on settle; the settle scripts of the eve, gtm and academy T3 projects reduced to `prune-worktrees`, since `lease` deletes a settled thread's leases itself.
- Riskiest assumption: nothing else in the logbook reads its own environment records. Killed early by: a grep of the logbook for its env store before the change.
- Check: the logbook's tests green; a thread opened, its Logbook env started through `lease`, then settled: its lease is stopped then deleted by `lease`, and the logbook's own env store holds nothing.
