# `lease` against the boat.dev philosophy

Goal: check the current `ideal-design.md` against the lifecycle philosophy Edo admires in boat.dev. Resources should be cheap and fast to start when an agent needs them and to shut down when it doesn't, with no always-running monolith. Then say what to adopt. Per Edo's clarification, this is about the **on-demand lifecycle principle**, not about giving every lease a VM.

Labels: **documented** (with a link, read 30 Nov 2026 unless dated otherwise), **measured** (in this folder's experiments or `ovh-facts.md`), **inferred**, **guess**. boat's comparison pages say they were "checked against public docs on 2026-11-08". Raw page copies are in `scratchpad/boat-web/`.

---

## 1. boat.dev at the source

| Aspect | What boat does | Source |
|---|---|---|
| Unit | "A full Linux virtual machine with its own disk", own kernel. The hypervisor is not named | documented, [concepts](https://docs.boat.dev/concepts.md), [compare](https://boat.dev/compare) |
| One call | `boat new`, `boat fork` and `boat resume` "return when the sandbox is ready and a first command works". A command sent during a start is held for up to 60 s, not failed. `boat new` prints the id; `--json` gives JSONL | documented, [readiness](https://docs.boat.dev/readiness.md), [quickstart](https://docs.boat.dev/quickstart.md) |
| Latency | Resume, fork and deploy are ready "in a few seconds, whatever the size of the disk". Files appear at once and their content streams in lazily (`hydrated`). Docker and services come a few seconds after `ready`. No ms figures published. Fail-fast answer in about 1.5 s when no machine is free | documented, [readiness](https://docs.boat.dev/readiness.md), [fail fast](https://docs.boat.dev/machines/fail-fast.md) |
| Stop | "Save the disk, then remove the machine." No pause. The machine is kept unbilled for 10 min, so an early resume usually gets memory and processes back. After that a resume "is like a reboot": enabled services and containers restart, hand-started programs do not | documented, [stop](https://docs.boat.dev/snapshots/stop.md), [what's saved](https://docs.boat.dev/snapshots/whats-saved.md) |
| Pre-stop hook | `~/.boat/pre-stop` runs before the last snapshot so apps can flush state (their example: Chrome cookies). Other programs get no signal | documented, [stop](https://docs.boat.dev/snapshots/stop.md) |
| Snapshot and fork | Disk only. A snapshot is taken every minute and at each stop. A fork copies the newest snapshot, so boat says to "stop the source first" to include the last writes. A saved snapshot works as a template. No memory fork | documented, [resume and fork](https://docs.boat.dev/snapshots/resume-and-fork.md), [parallel agents](https://docs.boat.dev/recipes/parallel-agents.md) |
| What stops it | A **timer**, 1 h after create or resume by default, "not from your last activity". It stops "even in the middle of your own commands". **One exception: a running agent prompt pushes the deadline.** Can be turned off on paid plans | documented, [auto-stop](https://docs.boat.dev/long-running-tasks/auto-stop.md) |
| Idle cost | Per-second billing only while running. A stopped disk is free for at least 14 days | documented, [llms.txt](https://docs.boat.dev/llms.txt) |
| One job | `boat run --from <snapshot> --push . -- <cmd>` creates, runs, prints the cost and deletes | documented, [llms.txt](https://docs.boat.dev/llms.txt) |
| Agent surface | CLI the same for humans and agents. `llms.txt`, every page as `.md`, a docs MCP server, an AGENTS.md snippet. Idempotency keys on fork. "boat never queues a start": it answers 429 and names the window | documented, [ai-tools](https://docs.boat.dev/ai-tools.md), [limits](https://docs.boat.dev/limits.md) |

## 2. The peers

| Provider | Unit | Stop / suspend / resume | Snapshot, fork | Stop trigger | Idle cost | Source |
|---|---|---|---|---|---|---|
| E2B | Firecracker microVM | Pause takes about 4 s per GiB of RAM, resume about 1 s, with memory kept by default. Paused sandboxes are kept indefinitely | Memory or filesystem snapshots. Forks a running sandbox with memory, up to 20 copies per call (per boat, 2026-11-08) | Timeout. The default `onTimeout` is `kill`; `pause` is opt-in | $0 compute while paused | documented, [E2B persistence](https://docs.e2b.dev/sandbox/persistence), [boat vs E2B](https://boat.dev/compare/boat-vs-e2b) |
| Blaxel | VM (Firecracker per boat) | Standby after no connection for "approximately 15 seconds" (the page also says "a few seconds"), or after 15 min with an open idle connection. Resumes in "under 25 milliseconds" with processes | Snapshots can be forked. Memory fork is in private preview | **Idle detection on connections** | Snapshot storage only | documented, [Blaxel overview](https://docs.blaxel.ai/Sandboxes/Overview) |
| Daytona | Container by default; VM classes | Stop, then archive after 7 days stopped. Creation in "<90ms" (vendor). ComputeSDK measured a 595 ms median with 100 at once (6 Nov 2026, via boat) | Filesystem snapshots. VM classes pause and fork with memory | Idle, 15 min by default, counting only external interaction. "Merely having a script or background task running is not sufficient to keep the sandbox alive" | Disk billed while stopped (per boat) | documented, [Daytona sandboxes](https://www.daytona.io/docs/en/sandboxes.md), [boat vs Daytona](https://boat.dev/compare/boat-vs-daytona) |
| exe.dev | KVM VM on Cloud Hypervisor (per boat) | Persistent VMs that "we keep running for you" | `cp` copies a VM's disk. No memory fork | None. Runs until you stop it | A reserved CPU and RAM pool | documented, [exe.dev](https://exe.dev/), [boat vs exe.dev](https://boat.dev/compare/boat-vs-exe-dev) |
| Modal | gVisor; VM runtime optional | No stop. Snapshot, then create a new sandbox. A memory snapshot ends the sandbox and expires after 7 days (alpha) | Filesystem, directory and memory snapshots | A default "maximum lifetime of 5 minutes" (up to 24 h), plus an optional `idle_timeout` (idle means no exec, stdin or tunnel connection) | Pay while running | documented, [Modal sandboxes](https://modal.com/docs/guide/sandboxes), [Modal snapshots](https://modal.com/docs/guide/sandbox-snapshots) |
| Morph Cloud | Full VM | Pause keeps "all processes and memory state intact". Wakes on HTTP, SSH or exec (per boat) | `branch(count=N)` snapshots and launches N clones. boat cites under 250 ms with memory | A TTL can pause, plus wake-on-request | "Only charged for storage" while paused | documented, [Morph pause-resume](https://cloud.morph.so/docs/documentation/instances/pause-resume), [branch](https://cloud.morph.so/docs/documentation/instances/branch) |
| Fly Machines | Firecracker microVM | Suspend resumes in "a few hundred ms", only for machines with 2 GB or less. A stopped machine cold-starts in "~2+ seconds". The suspend snapshot is dropped on deploy or host move | Clone copies config; volumes fork separately | Fly Proxy idle detection (`auto_stop_machines = "suspend"`), checked "every few minutes", and wakes on request | Storage only | documented, [Fly suspend](https://docs.fly.io/reference/suspend-resume) |
| CodeSandbox SDK | Firecracker microVM | Hibernates with a memory snapshot in 3 to 10 s and resumes in 0.5 to 2 s. From a disk snapshot it takes 5 to 20 s, from an archive 20 to 60 s | Forks from memory | Idle timeout, 30 min by default on paid plans (per boat) | Bills until hibernation | documented via search summary of [CodeSandbox docs](https://codesandbox.io/docs/sdk/create-resume) (the core-concepts page returned 403), [boat vs CodeSandbox](https://boat.dev/compare/boat-vs-codesandbox-sdk) |

## 3. Philosophy, separated from the cloud business

What makes these tools "optimised for agents" comes down to ten principles. The **T** column says whether a principle transfers to one machine shared by many agents.

| # | Principle | T | Why |
|---|---|---|---|
| P1 | One call returns a ready, usable resource. It holds or fails, never half-ready | yes | Saves agent turns and tokens on any host |
| P2 | Create is idempotent: the same key returns the same resource | yes | Agents retry |
| P3 | Nothing starts before someone asks. A stopped thing starts only on use | yes | This is Edo's "on demand" |
| P4 | Stop when the last user is done. Shared heavy things stop at their last release | yes, with a different trigger (see the tension below) | |
| P5 | Stop means suspend, not delete. Data stays, a resume is cheap, delete is a separate and later act | yes | Matches F11 (cold starts after cleanup) |
| P6 | Warm starts come from a snapshot or template, never a cold build | yes, where a build is slow | Clouds lazily hydrate a disk image. One machine clones a folder or a database |
| P7 | A disposable unit per task, with isolation by default | yes, at process, port and folder level | A kernel per task is a cloud tenancy need |
| P8 | Fail fast, never queue silently | yes | boat: 429 naming the window. Fly: a cold start rather than a hang |
| P9 | A restore is a reboot: design the workload to come back from a crash-only stop | yes | Lets shutdown be a kill instead of a negotiation |
| P10 | Zero cost when idle | yes, as zero processes, zero RAM and zero wakeups | Not as dollars |

Cloud-only, and not to adopt:

- **Per-second billing, plans, start-rate limits and paid bursts.** These exist because the provider sells time. One machine has no meter (inferred).
- **Timer auto-stop and idle detection** (boat 1 h, Daytona 15 min, Modal 5 min, CodeSandbox 30 min). A provider uses a timer because it **cannot see whether its client is still alive**, and a forgotten VM bills forever. Every one of them pays for this. Daytona documents that a running background task does not count as activity. boat documents that its timer stops a sandbox mid-command, and it had to special-case "a running agent prompt" to avoid killing live agent work (documented). Lane B and lane A measured the same harm on Edo's machine: agents pause for hours at usage limits, so any TTL reaps live work.
- **Memory snapshots for density** (E2B, Morph, Fly, CodeSandbox). They let a provider pack more tenants per host and resume in under a second. On one machine, a shed that keeps RAM frees nothing, and checkpointing a process tree (CRIU) needs privileges that don't exist on macOS (inferred).
- **Retention windows** (boat's 14 days, Daytona's 7-day archive). A provider keeps a stopped disk for a while because it cannot know whether the customer will come back.
- **Turning the OVH box itself off when idle.** It is rented by the month, so stopping it saves nothing (inferred).

**How `lease`'s owner-event model compares.** `lease` can read what a cloud cannot: the owner's durable record (T3's thread state). That record is exactly the signal boat approximates with its "a running prompt extends the deadline" exception, generalised. Active keeps a lease running, dormant sheds it, ended deletes it, unknown keeps it. No timer is needed because liveness is known, not guessed. This is strictly better than every peer's trigger for this host (inferred from the documented triggers above and lane B's evidence). The cost is that a lease whose owner stays open but idle keeps running. §4 deals with that without a timer.

## 4. Scoring `ideal-design.md`

| # | Principle | Score | Where, or what is missing |
|---|---|---|---|
| P1 | Ready in one call | **met** | `get` blocks until `Ready` and prints exports. I8 is stricter than boat's `ready`: every exported URL must answer from the lease. Exit 3 hands back control at `--max` |
| P2 | Idempotent create | **met** | Same (owner, name) returns the same lease; other params give `conflict` |
| P3 | On demand only | **met** | `GradeRun` "never starts a shed lease by itself". The Docker VM starts only when a lease needs it. No pre-warmed pools |
| P4 | Stop at last release | **partly** | Met for call-scoped leases (`lease run` deletes at exit), for holds (`want = max`) and for the shared Docker VM (a `machine:` owner, stopped when no unshed lease needs it). **Gap 1:** a thread-owned lease stays up while its thread is open, idle or not. The evidence does not justify a timer (lane A: "no measured exhaustion from idle leases"). **Gap 2:** the daemon and `lease-t3` run all the time, even with zero leases |
| P5 | Suspend, not delete | **met** | Shed keeps data and ports, resume is a restart, and delete needs two `ended` reads around a completed shed. The bounded `courtesy_stop` is boat's `pre-stop` under another name. E5 proved it is needed for eve's data |
| P6 | Warm start from a template | **partly** | The Postgres template store exists. **Gap 3:** §5.1 clones a whole stopped cluster folder (`Platform.Clone`), but E6 measured something else, `CREATE DATABASE … TEMPLATE` inside one cluster (38.5 ms against 742 ms). RESULTS.md reads that as "a shared template", which implies a shared cluster. The mechanism the design actually uses, a cluster folder copy on ext4 with no reflink, is unmeasured. App stacks warm-start through their own caches (eve's seed cache, gtm's `IRIS_SEED_CACHE`), which is correct (lane A: never own a runtime's cache) |
| P7 | Disposable unit, isolated | **met** | Every lease has its own folder, `TMPDIR`, ports, mark and unit (a slice on Linux). Every `lease run` has its own `TMPDIR` and is killed at exit |
| P8 | Fail fast, never queue | **mostly met** | Exit codes with `next:` lines, no start or heavy queues, quiet only on opt-in. **Gap 4 (inferred, check in U2):** ports stay `PortHeld` through a shed and are held "with listening sockets". A client that hits a shed lease's port would then complete the handshake into the daemon's backlog and hang, instead of being refused |
| P9 | Restore is a reboot | **partly** | Resume restarts from the frozen plan and kills older generations. eve is not crash-only: after a kill, `up` starts clean and drops `home/`, `blobs/` and sign-ins (E5, measured). So shed has to negotiate a courtesy stop of up to 60 s |
| P10 | Zero idle cost | **partly** | Zero timer wakeups (lane B's T7). But see gap 2: the processes still exist with nothing leased |

**Score: 6 met (counting P8 as met), 4 partly, 0 missed.** The design already *is* the boat philosophy, adapted to a host that can see its owners. The gaps are at the edges.

### The per-lease VM or microVM question (one paragraph, per Edo)

Over-reach. Every in-scope failure class (F1 to F12) is about ownership, lifetime, identity or exactness, not about a shared kernel. The process-tree, port and folder grant fixes them. A VM per lease would add seconds of boot and a fixed RAM reservation per lease, which works against "cheap and fast". It is not available on OVH (`edo` has no `/dev/kvm` access, measured). On the Mac it would also have to share or duplicate the Docker VM. Where a workload truly needs its own kernel or Docker, the `docker` provider already gives an exact container or a private sized VM. Reject (inferred).

## 5. Recommended changes (smallest first, each within Edo's rules)

1. **Teach `lease run` as the default in the skill (P4, gap 1; zero code).** Anything needed only for the length of one command, such as test databases, gate databases or a stack for a single e2e run, goes through `lease run <recipe> -- cmd`. That is boat's `boat run` (create, run, delete). Use `get` only for what must outlive a command, such as a server Edo browses or a stack a holder uses. With template clones a per-call database costs under a second (B and E6, measured), so this costs agents nothing, and idle open threads stop holding most leases (inferred).
2. **Add `idle=<since last use>` to `lease ls --all`, from the use epoch already journaled (gap 1; about 10 lines).** This puts the timer question on evidence. After a few weeks, count the leases idle for more than N hours in open threads and the RAM they hold. Add a shed trigger only if that shows harm. Until then, no timer.
3. **The daemon exits when it has nothing to supervise; socket activation restarts it (gap 2; small).** The rule is event-driven, not a timer: the daemon exits when no lease has a live process or object, no call is open, and no start or shed is in flight. Shed leases need no supervisor. Their `ended` reads and deletes happen at the next activation's reconcile (L2 already covers this). The cost is that a shed lease's data folder can outlive its thread until the next `lease` call, which on a machine used daily is hours (inferred). U2 already plans socket activation on both OSes. This makes "nothing runs when nothing is leased" literally true. **Optional, Edo's call.** Default: adopt, since it is the purest form of his ask and needs no new concept.
4. **Hold a shed lease's ports bound but not listening, or accept and close at once (gap 4; a few lines, verify in U2).** A client should get "refused" immediately instead of hanging. That is boat's "never queue". It needs a check that a bound, non-listening socket with no reuse flags still blocks other binders on both OSes, including Node's `SO_REUSEADDR` listen on Linux (inferred, unverified).
5. **Measure the mechanism the design actually uses (gap 3; one experiment, no design change yet).** Time a copy of a stopped, migrated PG17 cluster folder plus `pg_ctl start` on ext4 against a fresh push. Keep **one cluster per lease**. A shared on-demand cluster per major, with a database per lease, would be faster to clone (38 ms), but it breaks I9 for cluster-level settings (`max_connections`, F7's "too many clients" in 19 sessions) and makes one lease's connection storm everyone's. Do not adopt the shared cluster that E6's RESULTS row implies. Fix that row's wording.
6. **Optional, project-side: make eve's `up` resume after an unclean stop (P9).** E5 already named this seam: `markStopped` when every recorded pid is dead. Shed could then be a plain unit kill (about 1 s against 7 to 12 s, with no 60 s in-flight wait for a racing `get`). `courtesy_stop` stays in the contract for other runtimes. Edo's call. Default: keep the courtesy stop until eve changes for its own reasons.

**Judged and rejected:**

- **A "fork this lease" verb.** No failure class asks for a copy of another owner's live state. A safe fork of a running Postgres or eve home needs the source shed first (boat documents the same: "stop the source first"), which fights the source's holders. On ext4 it is a full copy. `get --for`, holds and templates already cover the needs in evidence.
- **Memory-level suspend** (SIGSTOP or CRIU). It frees no RAM, so it defeats the point of a shed. CRIU is unavailable on macOS.
- **Wake-on-request** (Fly, E2B, Morph, Blaxel). It maps neatly, because the daemon already holds a shed lease's ports. But a connection is not an owner, so it would need a linger window, which is a timer. No failure in evidence is "a link to a shed stack". Revisit only if one appears.
- **Linger timers on the Docker VM.** Stopping it at the last release costs a median 17 s start at the next use (F5, measured). Keep stopping it at once. The journal will show whether stop-then-start churn inside a few minutes is common, and only that would justify a linger.

## 6. The OVH box

Run on demand there too. Only three things should be always on:

- **T3 itself.** It is the agent host.
- **`dockerd`.** It is a root system service outside `lease`'s remit, nearly free when idle, and containers made through `lease` carry labels and die with their leases (inferred).
- **The `lease` daemon**, and with change 3 not even that.

Everything else is on demand:

- **Per-lease Postgres clusters** from `/usr/lib/postgresql/17/bin`. Keep the apt `17 main` cluster down, as it is now (measured).
- **No warm pools.** A per-lease cluster starts in under a second and a template database clones in 38 ms (E6, measured on an ext4 VM disk, not on OVH's RAID), so a pool would buy nothing.

On-demand matters more there than on the Mac: 31 GB of RAM, an agents slice capped at about 27 GiB, and 33 machine-wide OOM kills in four days (measured). Every idle stack that never runs is RAM the agents get back (inferred). No VM layer exists on OVH (native Docker, no `/dev/kvm` access), so the Mac's `docker-vm` machine lease has no counterpart and needs none.

## For the architects

- The design already meets the on-demand philosophy. Its lifecycle trigger, the owner's durable phase, is better than any peer's timer or idle detector for this host. Keep it, and add no TTL.
- Make `lease run` (one call, then gone) the taught default, and use `get` only for what must outlive a command.
- Record and show `idle` per lease, so any future shed trigger is decided on data.
- The daemon exits when it supervises nothing (event-driven), relying on socket activation and L2 reconcile.
- Shed ports must refuse connections, not hang them.
- Keep one Postgres cluster per lease. Measure the folder-copy clone on ext4 before calling E6 settled.
- No VM per lease, no fork verb, no memory suspend, no wake-on-request, no VM linger, until evidence names a failure each one fixes.
