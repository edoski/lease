# Lane A: what counts as a resource (scope from evidence)

Goal: fix the exact list of resource kinds `lease` manages, using only the failures agents demonstrably and repeatedly hit in Edo's transcripts.

Sources: `$L/REPORT.md` and `$L/findings/*.md` (29 Nov, 6,422 transcripts), the v1 design `$L/designs/lease-design.md`, and my own recount over the 5,937 transcripts still on disk today (four Claude homes, this investigation's threads skipped; script and file list in `scratchpad/laneA-work/`). Claude Code has pruned about 500 transcripts since 29 Nov, so my recounts are lower bounds.

Labels: **M** measured (counted or read), **I** inferred, **G** guess. Sessions are top-level sessions, with subagents folded in, unless a row says otherwise.

## 0. The threshold, stated once

A candidate is **IN** only if all three hold:

1. **Recurring.** The failure shows in at least 3 top-level sessions on at least 3 different days.
2. **Harm, not friction.** It broke another owner's or Edo's work, gave a wrong result, leaked at least 1 GB or a process for at least a day, or cost at least 10 minutes of one agent's or Edo's time. Extra tool calls and tokens alone do not qualify.
3. **The fix needs `lease`.** The fix needs a machine-wide record (who owns what, who holds what, what was allocated), or supervision outside the agent's process tree. A one-line fix in one tool or one setting does not qualify, and neither does a resource that something else already owns (Claude Code's scratchpads, T3's preview tabs, package-manager caches).

Where an IN candidate lands:

- **Core primitive:** the generic mechanism fixes it.
- **Provider:** it also needs knowledge specific to one kind of thing (flags, versions, teardown steps), shipped outside the core.
- **Project recipe:** the knowledge belongs to one repo.

Everything else is **OUT**, with the reason given. It can come back when its evidence crosses the bar.

## 1. Failure classes, with frequency, cost and root cause

| # | Class | Frequency | Measured cost | Root cause |
|---|---|---|---|---|
| F1 | **Kills of another's processes** by pattern or port | 539 pattern kills in 289 sessions, and 107 kills by port in 58 sessions (M). Confirmed harm 4, suspected 4, and 9 more refused by the logbook guard (M). Days include 21 Oct, 11 Nov, 14 Nov and 26 Nov (M) | 5 logbook environments in 4 threads down (14 Nov); 5 runs dead mid-capture (11 Nov); Edo's site down 2 min (26 Nov); broadcasts and self-audits across child threads (M) | Nothing records who started what, so agents pick victims by text or port (M) |
| F2 | **Lifetime tied to the agent's shell, the harness or T3** | 36 servers killed by the background time limit (10 of them public links) in about 28 sessions; a T3 restart on 19 Nov killed every agent-started process and cancelled waits in 6 sessions; account switches killed servers twice (M) | A link Edo was sent died 2 min later; a lost 18-min measurement plus a 33-min rerun; Edo's review stack down (M) | A server runs as a descendant of the agent's tool call (M) |
| F3 | **Orphans and process leaks** | 21 of 73 sessions that started Postgres never stopped it; about 158 sessions found others' leftovers (about 100 genuine); fake services alive 4 days after their root was deleted; orphaned Chrome after `kill -9` in 3 sessions (M) | RAM and ports held for days; 1 to 6 forensic calls per turn end; a dev server on the LAN for 1.7 days (M) | No owner record and no liveness check, so the only safe move is to leave it running (I) |
| F4 | **Port collisions and wrong-server results** | Bind errors in tool results in **51 sessions** (M, recount, string match, upper bound); 558 literal-port starts against 31 the system chose (M). Wrong server answered in 4 to 5 cases (M) | 19 false FAILs; a gate run thrown away; a PASS against Edo's stack on another branch; 2 to 4 calls per clash (M) | Ports picked by hand, and readiness checked by port alone, with no identity (M) |
| F5 | **Shared Docker VM: stop, context switch, resize** | 16 of 49 `colima stop` calls unguarded, 1 observed kill of another's container; 1 global context switch; recount: **15 starts of the shared VM below Edo's 6/16** (9 at 4/6, 6 at 2/4), plus 2 private VMs made because of it (M). Daemon down at first use in 39 sessions; 75 starts at a median 17 s (M) | 1 lost test round; an OOM-killed conversion; about 21 min of VM starts in total (I from M) | The VM's lifetime and size are per-command flags, not owned state (M) |
| F6 | **VM and container leaks** | Temporary profiles stopped but never deleted, or deleted without `--data`; 63 `docker rm -f`, none with `-v` (M) | 137 GB of VM disks (90 + 47), 5 GB of volumes, containers stopped for weeks (M) | Teardown needs flags only the expert knows (M) |
| F7 | **Wrong Postgres version or setup** | PG17/18 used against CI's 16 in 28 sessions; `vector` missing in 6; socket path too long in **24 sessions** (M, recount); `too many clients` in **19 sessions** (M, recount); DB suites skipping silently in 18 transcripts; CI's migrations applied by hand in 26 (M) | Half of native first starts fail; false greens; reds that look like product bugs; 584 refused connections in one soak (M) | No declared version, `PATH` decides, the socket goes under a deep cwd, `max_connections` stays at its default (M) |
| F8 | **App stacks: identity and isolation** | 61 different eve instance numbers chosen by hand; one gtm sandbox per checkout (46 min and about 1 h of serialised proofs); 53 hand-made state homes in 40 sessions; Edo's review stack down at least 6 times in 8 days (M) | Up to 2 h of Edo's review lost once; 14.3 GB of leaked homes; a takeover risk reproduced once (M) | Identity is a number the caller picks; isolation exists only as a new state home; nothing owns the shared stack (M) |
| F9 | **Overload and memory** | 1,054 of 3,052 load readings above 24 on 12 cores; load blamed in 259 sessions; tests passing only alone in 109; 39 sessions waited on a lock, slot or cap (M) | Wrong diagnoses; an 804 s seed against a 141 s baseline; Edo relayed quiet holds or pauses on 27 Oct, 25 Nov (twice) and 26 Nov (M) | No machine-wide view: every agent assumes the machine is its own (I) |
| F9m | **Runaway memory** | One builder's test, 30 GB in 20 s and a 591 GB `node` on 15 Nov; judges OOM-killed twice by renders (M). Two days, so **below the bar** (M) | Edo interrupted; near-full swap (M). The 18 and 24 Nov RAM alarms were `fseventsd`, not an agent process (M) | No per-process ceiling (M) |
| F10 | **Disk leaks** | See section 3.2 for the GB table. Zero host-volume `No space left on device` (M, recount: the only hit was inside an 80 GB VM) | Disk held, and three cleanup sessions driven by Edo (10, 18 and 29 Nov) (M) | Nothing owns what an agent or a test writes (M) |
| F11 | **Slow cold starts after cleanup** | eve resumes in 43 s after a stop against 97 s after a delete; seed cache 11 to 13 s against 35 to 45 s; gtm `--dev` 357 s, twice past the 600 s Bash limit; logbook 5 s against 19 s (M) | 50 to 140 s per needless delete, 4.5 min for gtm (M) | Teardown meant delete (I) |
| F12 | **Cleanup that hit something in use** | Playwright's GC removed a revision the logbook needed (1 measured chain, 23 Nov; "Executable doesn't exist" in **15 sessions**, M recount, causes mixed); gtm `sandbox db` deletes the previous cluster (3 broken runs, and 15 refusals in 14 sessions); a practice-host restart dropped other builders' copies; the logbook stopped Edo's API when a thread settled (M) | Captures failed; Edo's stack down; runs repeated (M) | Shared things have no holder count (M) |

## 2. From failure to primitive

| Primitive | Failures it carries | Owning it correctly makes these disappear | Needs knowledge of the kind |
|---|---|---|---|
| **Process tree** (lifetime, CPU, memory): a marker every descendant inherits, plus start time and owner | F1, F2, F3, the orphan side of F8, Chrome orphans | Pattern and port kills (the guard plus "stop by record"), harness, T3 and account-switch deaths, orphans, "is it mine?" audits | Generic, with one exception: Playwright launches Chrome as the leader of its own process group (v1 fact A2), so the process tree has to be followed by an inherited marker or session, not by the parent's group |
| **Port** (network namespace): the OS allocates it, `lease` records it, and ready means the listener carries the lease's marker | F4, the default-port half of F8 | Every bind clash and every wrong-server result | Generic: both IPv4 and IPv6, held until bind |
| **Lease-owned folder** (disk): a per-lease and per-run `TMPDIR` and data folders, deleted with the lease, sockets under a short path | the test-temp half of F10, the socket half of F7, the state-home half of F8 | 34 GB of test temp (2 test files), hand-made state homes, long socket paths | Generic |
| **External-manager object** (Colima VM, container, volume, image, compose project) | F5, F6 | Nothing disappears by ownership alone | **Yes**: `colima delete --data`, `--activate=false`, never touching `currentContext`, `docker rm -fv`, `compose down -v`, labels, mounts under `$HOME` only, and size fixed when the VM starts |
| **Machine capacity** (exclusive quiet time, memory ceiling) | F9, F9m | Edo acting as the mutex; runaway processes (with a ceiling) | Generic |
| **Holders on a lease** (a property, not a kind) | F12, F8 (review stack), F11 | Cleanups that hit something in use; needless deletes, through stop and shed grades | Generic |

Composites, built from the primitives above:

- **Postgres** = process + port + data folder, plus kind knowledge: version and extensions by absolute path, a short socket path, `max_connections`, a template clone, fast shutdown, and cleanup of its own semaphores only. That is a **provider**.
- **An app stack** (eve, gtm, practice host, logbook environment, the amoreg-check demo) = processes + ports + data + an optional VM, plus repo knowledge. That is a **project recipe**.
- **A browser** = process tree + port (CDP) + a profile folder (section 3.1).
- **A public link** = a process (`cloudflared`) that holds its target lease. All 10 measured link deaths were F2, so the process primitive fixes them (M).
- **Caches** belong to their tools (section 3.3).

## 3. The kinds

### 3.1 The verdicts

| Candidate | Tier | Verdict | Evidence against the bar |
|---|---|---|---|
| Process tree | Core | **IN** | F1, F2, F3: hundreds of sessions, harm on many days |
| Port | Core | **IN** | F4: 51 sessions, wrong results |
| Lease-owned folder (`TMPDIR`, data, short socket dir) | Core, an attribute of every lease | **IN** | 34 GB of test temp, 24 sessions with long socket paths, 14.3 GB of state homes |
| Holders and grades (stop, shed, delete) | Core, a property | **IN** | F11, F12 |
| Quiet (one exclusive grant, opt-in, plus a load stamp on results) | Core | **IN** | Edo relayed holds on 4 days; 39 sessions waited on hand-made locks; a 90-min bench lock and a 20-min self-deadlock |
| Per-process memory ceiling | Core, a request parameter | **Borderline** | 2 days of runaway memory, so below the bar. Default: accept a `mem` parameter and set no default cap. Edo decides on a machine-wide backstop |
| Heavy and start slot queues | Core | **OUT** | Nothing measured shows that queueing beats contention. A text cap of 3 cost a 46-min wait (sandbox-F1), and eve already caps its own starts. Stamp the load on results instead |
| Docker / Colima VM / container / volume | Provider | **IN** | F5, F6 |
| Private sized VM | Provider (same) | **IN** | 2 made by hand after an undersized shared VM; 137 GB leaked |
| Postgres | Provider | **IN** | F7 |
| Generic dev server (`dev -- <cmd>`) | Not a kind | **IN as process + port** | F2, F4 |
| eve, gtm, practice host, logbook environment, check demo | Project recipes | **IN as recipes** | F8; the core knows none of them |
| **Browser** | none | **OUT as a kind** | Every browser failure reduces to a primitive: Chrome orphans (process tree), CDP port 9333 (port, with no overlap proven), 79 leftover profiles of 6 MB (folder), a shared `test-results` (folder), pattern kills of `chromium_headless_shell` (process; **no proven harm**, browsers gap). Warm browsers and the `exec` helper save tokens and fix no failure |
| Playwright install lookup | none | **OUT** | Friction: 737 lookup calls; "Cannot find module" in **45 sessions** (M, recount), which costs about 1 call each. The one harmful case, the 23 Nov revision removal, is Playwright's own GC: one setting, `PLAYWRIGHT_SKIP_BROWSER_GC=1`, plus one pinned install in a skill. It is a toolchain, not reserved computation |
| Public links | none | **OUT as a kind** | A link is a process lease. A URL that stays stable when the tunnel restarts has no failure left once the process is supervised (I) |
| Tool caches (uv, npm, pnpm, bun, ms-playwright, BuildKit) | none | **OUT** | No failure except Playwright's GC (above) and one `rmi` of shared base images (1 session) |
| `cache` store API (`timeline-proof`) | none | **OUT** | One tool and one builder: 74 GB in a day. Fix it with a cap inside `timeline-proof.mjs`. v1 already plans that cap at U1 |
| `view` (a `cp -c` copy) | none | **OUT** | The copy never failed. The leak is a folder with no owner, and the folder primitive fixes it when the copy lands in a lease's folder |
| Standalone `scratch` kind | none | **OUT** | Scratch is an attribute of a lease or a run, not something to ask for. Claude's scratchpads belong to Claude Code (something already prunes them after about 8 days, M) |
| Disk-floor reclaim, physical-byte ranking, `durable` stores | none | **OUT** | Zero host `ENOSPC` (M, recount), and 621 GiB free on 29 Nov. If `lease` deletes only what it created, when its owner ends, it needs no ranking and no registry of other people's stores |
| T3 preview tabs | none | **OUT** | T3 owns them |
| Seed and scenario caches | Project | **OUT of `lease`** | They belong to eve's and gtm's runtimes. `lease` must only never delete them |

### 3.2 Is "folders/disk" a resource? Yes, but only as folders a lease owns

Measured leaks, and what fixes each one:

| Leak | GB | Fixed by |
|---|---|---|
| Colima profile disks | 137 (90 + 47) | Docker provider: `delete --data` |
| `timeline-proof` outputs | 74 phys | A cap in the tool (OUT) |
| Logbook stopped environments | 25 to 76 | Grades: shed. PR #3 already freed 21.1 GB |
| Test temp in `$TMPDIR` | about 34 (2 files) of 87 | Per-run `TMPDIR` (IN) |
| Orphaned `daedalus-master` cache | 32 | A one-off, after a code move (OUT, report once) |
| Hand-made state homes | 14.3 | eve recipe isolation inside a lease folder (IN) |
| Docker volumes | 5 | Docker provider: `rm -v` |
| Scratchpads of removed worktrees | 105 du, a few GiB phys (M on the top 3: 11 GiB) | Claude Code's, OUT |
| `_builders` checkouts | 92 du | T3 worktrees, Edo's rule, OUT |

Folder classes:

- **Scratch: IN.** Every lease and every run gets its own `TMPDIR` and log folder, deleted at shed.
- **Data: IN, but only inside a composite** (a Postgres data folder, a runtime's state home), deleted when its lease is deleted.
- **Cache: OUT.** Each tool owns its cache. `lease` never evicts one.
- **Views: OUT.**

### 3.3 Rulings on the remaining items

- **Playwright install lookup:** OUT (above).
- **Tool caches:** OUT.
- **Public links:** process lease, not a kind.
- **Quiet slots:** IN, as one exclusive grant that heavy work started through `lease` waits behind. It never gates on outside load, because outside load can stay above 30 for hours (incidents.md). Every result gets a load stamp.

## 4. What a request must be able to say

| Field | Why: the evidence of a wrong or missing value |
|---|---|
| `kind` (provider or recipe) | |
| `version`: Postgres major or exact image; VM arch | PG17/18 against CI's 16 in 28 sessions; PG16 has no pgvector. The major is always an input, never a default (Edo's rule). amd64 is emulated, and Node crashed under it |
| `extensions` | `vector` missing in 6 sessions |
| `size`: VM CPU, memory and disk; Postgres `max_connections`; process `mem` | The VM was resized 15 times to smaller sizes, and an OOM followed; `too many clients` in 19 sessions; the runaway test |
| `seed`/`template`: recipe and stage, keyed by inputs, never by commit | Hand migrations in 26 sessions; silent skips in 18; the seed cache missed on every commit at least 7 times |
| `serves`: checkout and commit | A PASS against Edo's stack on another branch; e2e runs against another worktree's server |
| `ports`: names only (`site`, `api`) | 51 sessions with bind clashes; spec defaults reset another agent's stack |
| `lifetime`: `call`, `owner` (thread), `root` (outlives its creator), or `pinned` (human) | Links to Edo dying with a builder; Edo's review stack down 6 times |
| `sharing`: private by default, or attach to another's lease (may restart, never destroy) | "Only its owner can start it" in 5 sessions; one sandbox per checkout serialised proofs |

An agent never supplies:

- port numbers, instance numbers, paths or socket folders;
- its own identity, which `lease` reads from the environment.

`lease` must never impose:

- a default Postgres major;
- a global heavy or start queue, or a wait on outside load;
- a timer or TTL;
- a default memory cap without Edo's go;
- a resize of the shared VM on request (the provider places the lease on a VM that fits, or makes a private one);
- a second evictor on any runtime's cache;
- a refusal of an agent's own raw commands, except kills of another owner's processes;
- a blocking wait past the Bash limit without handing back a handle;
- a cold rebuild where a stop and resume would do.

## 5. What the v1 design carries that is out of scope by this standard

Each item is v1's section and the reason:

1. `browser`, warm browsers, the `exec` verb and the Playwright toolchain pins (6.8): friction only. Replace them with the GC setting and a pinned skill install.
2. `cache` store API for tools (6.11): one tool. Use the tool's own cap.
3. `view` and the standalone `scratch` kind (6.10).
4. Disk floor, reclaim order, physical accounting, `durable` and external store registry, and Claude scratchpad reclaim (7.3 to 7.6): no host `ENOSPC`.
5. `start` slots (6) and `heavy` slots (3) (8.1, 8.2): no measured benefit, and they risk slowing agents.
6. Memory-demand stops of cold idle leases (8.3): no measured exhaustion from idle leases. The RAM alarms were `fseventsd` and one runaway test.
7. Default per-process caps of 8, 2, 4 and 3 GB (8.4): borderline evidence, and an imposed limit.
8. `link` named tunnels (6.9): no failure left once the process is supervised.
9. The built-in `check-demo` runtime and logbook environments in the core (6.13): project recipes, outside the core.
10. `lease-proxy`, the per-lease Docker socket (5.7): the leaks are of containers `lease` would create and label itself. A proxy for raw `docker` calls has no measured failure of its own (I).
11. Bridges to Academy `slot.mjs` and the daedalus render lock (8.6): keep only the quiet bridge.

## For the architects

- The core has three primitives (an inherited-marker process tree, a port the OS allocates with a verified listener, and folders a lease owns) plus holders and grades. Nothing else is core.
- Track process trees by an inherited marker, not by the parent's group: Playwright's Chrome leads its own group, and eve's services descend through `pnpm` and `node` chains.
- Two providers pass the bar: Docker/VM (`--data`, `rm -fv`, no `currentContext`, a fixed size) and Postgres (major and extensions by absolute path, a short socket path, `max_connections`, template clones).
- Browser, link, view, cache and scratch are not kinds. Each is a primitive or a tool fix, and the threshold is in section 0.
- No disk reclaim machinery: zero host `ENOSPC`. Delete only what `lease` created, when its owner ends.
- Capacity is one opt-in exclusive quiet grant plus a load stamp. No heavy or start queues and no load gate. The memory ceiling is a request parameter, and a default backstop is Edo's call.
- Requests carry version, extensions, size, template inputs, `serves` (checkout and commit), port names, lifetime and sharing. Never port numbers, instance numbers or paths.
- Never delete or evict a cache or seed store that belongs to a runtime or a tool. Count it at most.
- Every count here is a lower bound: 485 transcripts have been pruned since 29 Nov, and tool results are cut at 700 to 1,500 characters.
