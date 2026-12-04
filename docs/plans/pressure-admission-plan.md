# Pressure admission for `lease`: when work runs in parallel and when it waits

Goal: decide, with no project knowledge, when `lease` runs work in parallel and when work waits. Edo's rule (3 Dec, `AGENTS.md`): parallel by default, and work waits only when evidence shows that waiting makes it finish sooner.

Labels: **measured** means run or read on this machine or in `docs/research/`. **documented** means a primary source says so, with a link. **inferred** means reasoned from measured or documented facts. **guess** means nobody has measured it. Every number in this plan is from 3 Dec 2026 unless it says otherwise.

## Landed on 4 Dec, and what stays for the experiment

On 4 Dec OVH froze for about an hour from memory exhaustion, with no OOM kill, and was hard-rebooted. Containers that commands under `lease run` started used memory `lease` never saw, and other runs were admitted however full the box was. Edo's ruling that day replaced "no memory logic", and one PR landed two of this plan's parts without waiting for the experiment:

- **A memory floor in admission** (design §4.4, I21). It is not section 3's Thrash reading, and it does not need section 5's learned peaks. It reads the machine's available memory: `MemAvailable` on Linux, and free plus file-backed pages on macOS, XNU's own count for jetsam, not `kern.memorystatus_level`, which this plan listed as headroom but which counts anonymous pages in use. Below `[memory] floor` (10% by default), and until a reading reaches a quarter above it, a new call from outside every running call's tree waits, bounded by its `--max`. Calls inside a running tree run at once, and nothing that runs is stopped. The reading is an input to the core, and the DST checks I21. That is this plan's I-numbering moved on: the pause invariants of section 6 become I22 onward.
- **OOM priority** (Edo's call of 3 Dec, below): everything `lease` starts on Linux runs at `oom_score_adj` 1000 by default, an absolute value. On OVH agents run at 800, as this plan assumed, but T3's server and sshd run at -900 and work started from them inherits it, and on 2 and 3 Dec the kernel killed journald, dockerd and logind before the jobs (66 OOM events, measured on OVH).

The box changed too. OVH now has 17 GiB of swap beside its 31 GiB of RAM, and `systemd-oomd` kills a cgroup at 50% memory pressure over 20 s on the agents' slice, `lease.slice`, ssh sessions and Docker containers. Section 1's third point and Edo's call on swap read against that: a pause can now free memory on OVH too, by swapping a paused tree out (inferred).

**Stays for the experiment:** learning each command's peak (P2) and admission by that estimate (P7, arm C), pressure readings in shadow (P3), and pausing running work (P4 to P6, arm B). The floor is the coarse, machine-wide guard those refine: it holds new work only once the machine is nearly full, whatever each command will need. P0's subtraction landed in #14.

## 1. Verdict on the direction

The direction holds on the Mac and fails on OVH as it stands. Four changes make it hold on both machines.

1. **Watch the machine, not the jobs: keep.** Memory is the one resource whose overcommit loses work. CPU, disk bandwidth and GPU time are shared by the OS without loss. Section 2 has the numbers.
2. **Learn per recipe and command key: keep, and extend #14's store.** PR #14 already learns CPU demand per work key in `<root>/work.json`. Add peak memory to the same record. The same process scan reads it at no extra cost (section 5).
3. **React rather than predict: keep on the Mac, and add a predictive guard on OVH.** A pause frees memory only when the kernel can move the paused pages somewhere. The Mac's compressor and swap can. OVH has 1 GiB of swap, and it is full (measured, `ovh-facts.md`). On OVH a pause stops a job's growth but frees none of its resident memory (inferred). On OVH, 33 of the 38 OOM kills hit the whole machine (measured). A reaction that frees nothing cannot prevent them. OVH needs one of two things. Either it gets swap, which is Edo's call, or admission checks the learned peak against free memory before work starts. The experiment in section 7 decides which.
4. **Only two declarations: keep, which means removing parts of #14.** PR #14 adds `--heavy` and `--work`, and its in-flight commits add "urgent". Those are three more declarations. Its heavy admission also makes work wait for free CPU, which Edo's rule rules out: "A busy CPU alone is never a reason to wait." Unknown heavy work asks for every core, so the first run of each new kind of work waits until all other heavy work has drained (measured in #14's code and its `skill/SKILL.md`). Two changes fix this. Keep #14's CPU sampler and its learning. Drop the CPU-fit wait, `--heavy` and `--work`.

**One more change: `--quiet` must stop blocking light work.** On 3 Dec, one quiet call held the grant for 3,223 s (14:43:38 to 15:37:21). Quiet calls queued behind other quiet calls waited up to 5,688 s. Twelve light calls lasted 2,800 to 6,777 s, which fits light work waiting at `--max 3600` (measured from `~/.lease/journal`; the last point is inferred). That day the journal holds 267 calls. Of them, 76 asked for quiet, from 19 owners (measured). The cause was the skill on `main`. It sends renders to `--quiet` (`skill/SKILL.md` line 37, measured), and #14 already moves them off it.

## 2. Failure classes: what makes parallel slower than sequential

### 2.1 The test every class must pass

Edo's rule compares the waiting work's own finish time, run now against queued.

A resource is **work-conserving** when the OS shares it with no loss: two jobs together take about as long as the two in sequence. CPU, disk bandwidth and GPU time behave that way. Borg calls them "compressible" resources: they "can be reclaimed from a task by decreasing its quality of service without killing it" (documented, [Borg, EuroSys 2015, §5.5](https://research.google.com/pubs/archive/43438.pdf)).

On a work-conserving resource, the job that would wait never finishes later by starting now. Take two equal 1-unit jobs on one core. Queued, the second finishes at 2. Started together, both finish at 2 (inferred, processor sharing). Starting now costs the job that was already running: it moves from 1 to 2. Edo's rule does not count that cost. Section 9 lists it as his call.

A resource is **non-work-conserving** when overcommit destroys throughput or work. Memory is one: Borg's "non-compressible resources … generally cannot be reclaimed without killing the task" (documented, same source). Queuing can then make every job finish sooner, the waiting one included.

### 2.2 The classes, with numbers

| Class | Does parallel lose? | Evidence | Verdict |
|---|---|---|---|
| **Memory overcommit to OOM** | Yes. A killed job loses all its work, and the kernel picks the victim | OVH: 38 OOM kills from 22 to 25 Nov, 33 machine-wide. Victims: 19 `claude`, 11 `MainThread`, 5 `tsgo`, and 1 each of `next-server`, `ffmpeg` and `bun`. Memory peaked at 30.9 of 31.2 GB, and on 23 Nov the box wedged and needed a reboot (measured, `ovh-facts.md`, `lane-C-platforms.md` §2) | **Justifies waiting** |
| **Memory thrash (swap or compressor churn)** | Yes, once working sets exceed RAM: each fault costs a disk read instead of a memory read | Mac: 84 GiB swapped out and 33 GiB swapped in over 36 days of uptime, 892 MiB of 2 GiB swap in use now, and compressor churn of 448 decompressions/s on average (measured, `vm_stat`, `sysctl vm.swapusage`). On 15 Nov, a runaway test reached 30 GB in 20 s (measured, lane A F9m). No measured makespan under thrash yet | **Justifies pausing**; the size comes from section 7 |
| **CPU oversubscription** | No for makespan (inferred, work-conserving) | Mac load is above 24 on 12 cores in 1,054 of 3,052 readings (measured, lane A F9). Load is 29.0 now (measured) | **Never a reason to wait** |
| **CPU slowdown past a deadline** (test timeouts, the agent's Bash limit) | Yes, when a slowed job fails and reruns | "Tests passing only alone" in 109 sessions; a seed took 804 s against a 141 s baseline (measured, lane A F9). The cause, CPU or memory, is unknown | **Unproven.** Section 7 measures it. If it is real, the fix is likely the test's own timeout. Lane A's bar sends a fix that fits in one tool to that tool |
| **Disk bandwidth** | No (inferred, work-conserving). Latency tails grow: journal fsync stalls of 100 to 216 ms under load (measured, E4-linux) | No failure in the evidence | **Never a reason to wait.** Swap I/O counts as memory |
| **A single hardware unit** (video encoder, GPU) | Only if a second user fails or falls back to software | The M2 Max has two video encode engines and two ProRes engines (documented, [Apple, Jan 2023](https://www.apple.com/newsroom/2023/01/apple-unveils-m2-pro-and-m2-max-next-generation-chips-for-next-level-workflows/)). No fallback or failure has been measured. OVH has no GPU (inferred) | **Unproven.** Section 7 has a small leg for it |
| **Timing fidelity** | The measurement loses accuracy, not speed | Daedalus timing runs (Edo, 30 Nov) | **Justifies a bounded wait**, which Edo's rule names explicitly |
| **Cache and memory-bandwidth contention** | A slowdown of a few to tens of percent; makespan is roughly unchanged (guess) | None | **Never a reason to wait** |

Nothing else justifies waiting: a busy CPU, a high load average, an unknown kind of work, a long queue, an agent's guess. On 30 Nov, lane A excluded heavy and start queues. "Nothing measured shows that queueing beats contention", and a slot cap of 3 cost a 46-minute wait (measured, lane A §3.1).

## 3. Signals per platform

| | Linux (OVH) | macOS (the Mac) |
|---|---|---|
| **Machine thrash** | `/proc/pressure/memory`: `some` is the share of time at least one task stalls on memory, and `full` the share in which all non-idle tasks stall at once. `avg10`, `avg60` and `avg300` are percentages, and `total` counts µs (documented, [kernel PSI](https://docs.kernel.org/accounting/psi.html)) | `kern.memorystatus_vm_pressure_level`: 1 normal, 2 warn, 4 critical (measured: reads 1 now; values match `DISPATCH_MEMORYPRESSURE_*` in the SDK's `dispatch/source.h`, documented). The rate of `swapins` and of `decompressions` from `host_statistics64` (`mach/vm_statistics.h`, documented) |
| **Headroom** | `MemAvailable` in `/proc/meminfo`; swap is 1 GiB and full | `kern.memorystatus_level`, the percentage available (reads 82 now, measured); `vm.swapusage` |
| **Per lease or call** | `memory.current`, `memory.peak` and `memory.pressure` per cgroup, for the daemon's own scopes only. A `lease run` command lives in T3's agent scope beside `claude`, so its tree has no cgroup of its own (measured, design §6) | `ri_phys_footprint` and `ri_lifetime_max_phys_footprint` from `proc_pid_rusage` (SDK `sys/resource.h`, documented) |
| **Event-driven option** | PSI poll triggers. An unprivileged trigger needs a window that is a multiple of 2 s; windows run from 500 ms to 10 s (documented) | `DISPATCH_SOURCE_TYPE_MEMORYPRESSURE`, which fires on level changes only (documented, header) |
| **Sampling cost** | A few µs per read of the PSI file (guess; measure on the box in unit P3) | `sysctlbyname` of the level: 1.6 µs per read (measured, 10,000 reads from Python). Per-call footprints come from the same `proc_pid_rusage` scan #14 already does for CPU: 4.2 to 7.7 ms per tick over about 1,600 processes (measured in #14) |
| **Latency to see thrash** | 2 s with an unprivileged trigger, or one poll interval if you poll `total` and `MemAvailable` (inferred) | One poll interval on the counters. The level is coarse, and its thresholds are kernel-internal (`kern.vm_pressure_level_transition_threshold` = 30, meaning not documented, measured) |
| **False positives** | `some` rises from page-cache refaults during large builds and scans, which is normal churn (inferred). System-wide `full` stays low on 24 cores while one cgroup thrashes (inferred) | Compressor churn is normal on the Mac: 448 decompressions/s on average with level 1 (measured). Edo's own apps, Chrome and `fseventsd` cause pressure no lease work owns. The 18 and 24 Nov RAM alarms were `fseventsd` (measured, lane A F9m) |

**What the Mac cannot see.** It shows no stall time, per process or per machine. Pressure cannot be pinned to the call that caused it, only footprints can be compared. It has no hard cap and no freezer. A container's memory is the size of its VM.

**What the controllers in production use.** systemd-oomd kills when a cgroup's PSI `full avg10` stays above 60% for 30 s. It also acts when memory and swap are both more than 90% used (documented, [oomd.conf(5)](https://man7.org/linux/man-pages/man5/oomd.conf.5.html)). oomd acts on `memory.pressure` "before an OOM occurs in kernel space" (documented, [oomd](https://facebookmicrosites.github.io/oomd/docs/overview)). senpai probes `memory.high` down by up to 1% and backs off by up to 10% to hold a small target pressure (documented, [senpai](https://github.com/facebookincubator/senpai)). A pause is cheaper than a kill, so `lease` should act well below systemd-oomd's 60% (inferred).

**Starting thresholds**, which section 7 tunes. A **Thrash** reading on Linux is `full avg10` ≥ 10%, or `MemAvailable` below the larger of 2 GiB and 5% of RAM. On the Mac it is level ≥ 2, or swap-ins above a rate taken from the experiment's baseline, held for 5 s. A **Calm** reading is `some avg10` below 2% on Linux, or level 1 with swap-ins near zero on the Mac, held for 10 s. All of these numbers are guesses.

## 4. Pause semantics and their risks

**The mechanism.** Use one mechanism on both machines: `SIGSTOP` to every member of a call tree, then a rescan until no member runs, and `SIGCONT` to resume. On Linux the cgroup freezer is atomic and invisible to the process. It also lets "processes in the frozen cgroup … be killed by a fatal signal" (documented, [cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html)). But a `lease run` command shares T3's agent scope with `claude`, and freezing that scope freezes the agent (measured: design §6, lane C). The freezer only fits if `lease run` moves its command into a scope of its own. That reverses the design's choice to keep commands under T3's memory cap, so it is Edo's call. Until he decides, use signals on both machines.

**What is paused.** The unit is a whole call tree: the call and every call opened inside it (#14's tree rule). The candidate is the tree whose memory grew most in the last window. Among equals, pause the newest. "Newest first" alone fails when an old tree is the runaway, as the 30 GB-in-20-s test was (inferred). Pause one tree per Thrash reading. Never pause the last running tree that can be paused, so the machine always makes progress.

**What is never paused:**
- a held quiet call, or anything in its tree, because the timing would be false;
- a lease's steps: servers, Postgres clusters, containers. Others hold them, and one row lock held by a stopped backend blocks every other client of that cluster (inferred);
- an `exec`, which an agent drives interactively (inferred);
- a tree that has reached its pause budget (see starvation below).

**Risks and their answers:**

| Risk | Answer |
|---|---|
| **Timers fire on resume.** Node timers run on a monotonic clock that keeps counting while a process is stopped. A test with a 5 s timeout that was in flight when paused fails on resume (inferred) | The experiment counts every spurious failure after a resume. Adoption requires zero (section 7) |
| **Network peers time out.** API calls, presigned URLs and CDP connections to outside processes drop (inferred) | The same count. Paused browsers sit inside the tree with their driver, so CDP between them survives (inferred) |
| **The agent's Bash limit keeps running** while its call is paused, and the agent kills it at 10 min (measured, lane A F2) | Bound each pause and each tree's total paused time. The CLI is never a member, so it stays awake and prints `lease: paused (memory pressure, 41s)` to stderr. The end line adds `paused=Ns` |
| **Postgres under SIGSTOP** | Never paused. Lease steps are excluded, and every cluster belongs to one lease (design §5.1) |
| **A stopped process ignores SIGTERM** until it gets SIGCONT, so a graceful stop of a paused tree hangs until the grace runs out (documented POSIX behaviour) | Every stop or kill of a paused tree sends `SIGCONT` right after the stop signal. The kill loop in `platform/kill.go` (#14) gets this step |
| **The daemon crashes while trees are paused** | Journal each pause before sending it. `Recover` resumes every journaled pause, and sends `SIGCONT` to every member of every call. A `SIGCONT` to a running process is harmless, so the step is idempotent |
| **A fork escapes the stop** between the scan and the signal | Rescan until no member runs. #14's membership resolver already finds new members |
| **Deadlock**: a paused tree holds a lock (git `index.lock`, a pnpm store lock) that a running tree waits for | The waiter sleeps. Its pressure falls, so Calm resumes the paused tree (inferred). The DST checks that a Calm reading always ends in a resume |
| **Outside pressure** from Edo's apps, Chrome or a render outside `lease`: pausing lease work cannot relieve it | Pause only while lease trees grew in the window, and stop at the pause budget. Pressure no lease tree caused is stamped on results, never acted on |
| **Starvation**: one tree paused again and again | Resume in admission order, oldest first. After a tree's total paused time reaches its budget, it is never paused again. The default budget is the smaller of 120 s and a quarter of its `--max` (guess). With it, a pause can never outlast the agent's Bash limit |

## 5. The learning store

- **Key**: #14's work key, `program as PATH finds it` plus its first argument, prefixed by the recipe name when the call has one. To stay project-agnostic, write the program path relative to its git top level. Then `node_modules/.bin/vitest` in two worktrees is one key (inferred). The core never parses the key. Drop `--work`.
- **Each record**: the number of runs, the time of the last run, CPU p90 in milli-cores (#14), peak memory in bytes, and the count of runs that were paused or OOM-killed.
- **Reading memory**: on the Mac, sum `ri_phys_footprint` over the tree on each tick, and keep the largest sum. The CPU scan already reads that field, so the extra cost is nothing (inferred, `rusage_info_v1` has the field). On Linux, sum RSS from `/proc/<pid>/stat`, which #14 already reads. Daemon-run steps use their scope's `memory.peak` (documented). A short-lived process that lives and dies between two ticks is missed. Builds, whose compilers are short-lived, are under-read (inferred).
- **Estimate**: the largest peak of the last 5 runs, plus 15%. Autopilot uses the peak statistic for memory, because a task is more sensitive to too little memory "(as it would terminate with an OOM) than CPU", a 10 to 15% safety margin, and a 48-hour half-life (documented, [Autopilot, EuroSys 2020, §3.2](https://research.google/pubs/autopilot-workload-autoscaling-at-google-scale/)). A "last 5 runs" window does the decay with no clock. Old peaks fall out as new runs arrive. A key not run in 30 days is deleted at the next write (guess).
- **The first run**: an optional `--mem <bytes>` estimate. Without it, the call is admitted at once and the reaction covers it. Only on a machine where admission checks memory (OVH, if section 7 says so) does an unknown key count as its declared estimate or as zero.

## 6. Data model and invariants

These additions to `core/types.go` come after #14 merges.

```go
type Bytes int64

// Pressure is the platform's reading, normalised; the core never sees PSI or levels.
type Pressure int // Calm | Tight | Thrash

type Reading struct { // an input, replacing #14's Capacity
	At       Instant
	Pressure Pressure
	Avail    Bytes                // headroom now
	Grew     map[CallID]Bytes     // each running tree's growth over the window
	Using    map[CallID]Milli     // #14's CPU use, kept for learning only
}

// Run is orthogonal to Admission: a paused call stays admitted.
type Run interface{ run() } // sealed
type Running struct{}
type Paused struct{ Since Instant; Spent Seconds } // Spent: total paused, for the budget

Call.Run   Run
Call.Est   Bytes // from the store or --mem, fixed at Open
Effects:   PauseTree{Call}, ResumeTree{Call} // on the call's client queue; answered by Paused, Resumed
```

`Admission` keeps `Light`, `QuietWaiting` and `QuietHeld`. `HeavyWaiting` and `HeavyRunning` go, with I17's fit clause.

New invariants, each with a `guard:` tag and a seed that fails without it (`docs/core.md`):

| # | Invariant |
|---|---|
| I18 | **Never paused**: a quiet call or its tree, a lease step, an `exec`, or a tree whose `Spent` has reached its budget |
| I19 | **Pause only under thrash, one at a time**: a `PauseTree` is emitted only on a Thrash reading, at most one per reading, and never for the last running tree that can be paused |
| I20 | **Calm resumes everything**: after a Calm reading, when no other input arrives, every paused call gets a `ResumeTree`, oldest admission first. The DST checks this as liveness once a run goes quiet |
| I21 | **An end resumes first**: a paused call's end, `--max`, CLI exit, kill or daemon `Recover` resumes its tree before or with its stop. No process stays stopped after its call is gone |
| I17′ | **Quiet stays bounded** (replaces I17): a held quiet blocks admission only of learned-heavy work, and only until its bound. This depends on the bound #14 is adding |

DST: fuzz `Reading`s (pressure and growth per tree), and inject a pause that fails, a daemon crash between the journaled pause and the signal, and a tree that ends while paused. The fake platform records stopped processes. L1 at quiescence gains one more check: no member of any call is still stopped.

## 7. The experiment that decides it, per machine

### 7.1 The claim to test, written before any run

"On machine M, with total working sets of 1.0× and 1.4× of free memory, pause and resume makes every job finish no later than all-at-once, with fewer OOM kills and zero spurious failures. It costs less than 2% when there is no pressure."

### 7.2 The harness: `scripts/pressurebench/` in `edoski/lease`

Unit P1 builds it. It is Go, with no lease code changes. It has three parts.

- `load` is the synthetic job, with a fixed amount of work, not a fixed time:
  - `mem` allocates and touches B GiB over R s, then rewalks every page K times;
  - `cpu` runs T threads for N fixed iterations;
  - `mix` combines the two;
  - `io` writes and fsyncs F GiB.

  Each run prints its own start, end, work count and checksum.
- `run` is the orchestrator. It starts a mix in one of the arms below, each job in its own process group, and records the pgid at spawn. It signals only those groups, and never matches processes by name or port. Every second it records the machine counters from section 3, the load, and each job's footprint. It writes one CSV per run and one summary line.
- `ctl` is a prototype of the pause policy outside `lease` (section 4: largest grower first, then newest; Thrash and Calm with hysteresis; the budget). It has two variants: B1 newest-first and B2 largest-grower-first.

**The real jobs**, from a scratch worktree at a pinned commit, never Edo's checkouts:
- one eve test package that uses Postgres, through `lease run test-db -- pnpm vitest run <pkg>`;
- `tsgo` over eve, a typecheck that was an OOM victim 5 times on OVH;
- one ffmpeg encode of a fixed 60 s clip, as `libx264` on both machines, and as `h264_videotoolbox -allow_sw 0` on the Mac;
- on the Mac only, one Daedalus render at a pinned input, if Edo names one.

**The arms**, interleaved A B C D A B C D … with 5 repetitions per mix:
- **A**: all at once;
- **B**: all at once, with `ctl` (B1 and B2);
- **C**: queued, admitted while the sum of the estimates fits free memory, using peaks from the solo runs;
- **D**, CPU mixes only: #14's CPU-fit queue, emulated.

**The mixes**, sized at the start of each run from free memory, never from total memory:
- 0.6× of free memory, the control;
- 1.0×;
- 1.4×;
- a CPU-only mix at 3× the cores;
- the real jobs, two of each at once.

The encoder leg runs 1, 2, 3 and 4 `h264_videotoolbox` encodes at once, against the same encodes in sequence.

**Solo baselines**: each job alone, 5 runs, before and after the session.

**Measures per run**:
- makespan, and each job's finish time and its slowdown against its solo median;
- OOM kills: `journalctl -k` on Linux, and `JetsamEvent-*.ips` reports on the Mac;
- swap-ins and swap-outs, the PSI totals, the pause count and the total paused time;
- the exit code of every job, its output checksum, and for the real jobs their pass and fail counts. These answer benchmark questions 4 and 7: did it error, and did the work happen.

### 7.3 Safety fences

- **Both machines**: the harness signals only the process groups it spawned. It never touches a lease it did not create. When it exits, by any path, it sends `SIGCONT` and then `SIGKILL` to every group it owns.
- **Mac**: runs only in a window Edo picks, with his work idle. Before each run, it checks that load is below 24 and `memory_pressure` shows at least 20% free. That is the rule in `experiments/SPEC.md`. A watchdog ends the run and frees everything at level 4, at swap use above 6 GiB, or at `memorystatus_level` below 15. A run it ends counts as a "fence" result and is never dropped silently. The 1.4× mix uses at most 1.4× of memory that was free, never memory Edo's apps hold.
- **OVH**: runs only from a T3 thread on the box, while the box is quiet. Quiet means a 1-minute load below 1.0, less than 8 GiB of memory in use, and no `t3code-claude-*.scope` other than the harness's own for 10 minutes. It runs inside `systemd-run --user --scope -p MemoryMax=12G -p MemorySwapMax=0 -p OOMPolicy=continue`. The scope's own `memory.pressure` stands in for the machine's: an OOM kills a synthetic job, not an agent, and the box cannot wedge as it did on 23 Nov. A new agent scope that appears mid-run marks the run void. The run is redone, never averaged in.

### 7.4 The decision rule, per machine

Read medians and ranges over the 5 repetitions. A gap counts only if it beats the run-to-run range. For a close call, use a rank-sum test.

- **Adopt pause (B)** when all of these hold:
  - in the 1.0× and 1.4× mixes, either B's makespan is at least 10% lower than A's, or A has an OOM kill in at least 3 of 5 runs and B has none;
  - no job finishes later in B than in A by more than the range;
  - the real-job mix in B has zero spurious failures;
  - in the 0.6× control, B is within 2% of A and pauses nothing.

  Choose between B1 and B2 on the same terms. When there is no clear winner, choose B1, which is simpler.
- **Add predictive admission (C)** only on a machine where B still has an OOM kill, and C has none with a makespan no worse than B's. OVH is the expected case (inferred). Section 9 asks Edo whether to add swap first, because swap would let B work there.
- **Keep #14's CPU gate (D)** only if, in the CPU mix, no job finishes later under A than under D. Section 2.1 predicts this fails, which means: delete the gate.
- **Add an encoder unit** only if 2 encodes at once take at least 10% longer than in sequence, or one fails or falls back.
- **Bound quiet against light work.** Use the solo benchmark, a fixed timing job, with 1 light job beside it and with 1 heavy job beside it. If the light job moves the benchmark's median by less than its range, quiet blocks only learned-heavy work.

Machine time is about 4 to 6 hours per machine (guess).

## 8. Units, in order

Every unit starts after #14 merges, so none rebases over it. Each ends in its check. Sizes are guesses in Go lines, tests excluded.

| # | Unit | Check | Touches what #14 adds | Size |
|---|---|---|---|---|
| P0 | **Subtract**: drop the CPU-fit wait, `--heavy`, `--work`, `HeavyWaiting` and `HeavyRunning`, and I17's fit clause. Keep the sampler and `work.json` learning, run for every call | The DST stays green over 10,000 seeds; `scripts/guards` passes; a call no longer waits on CPU in the in-process daemon test | `core/types.go` Admission, `daemon/heavy.go`, the skill | −400 |
| P1 | **The harness** (section 7.2). It changes no lease code | The harness's own run on the Mac at the 0.6× mix only: zero errors, every checksum right, a solo spread below 5% | none | 600 |
| P2 | **Learn memory**: `CallUsage` replaces `CallCPU` and adds a footprint sum; `work.json` gains the peak and the paused and OOM counts; the key is relative to the git top level | Conformance: a 2 GiB `load mem` call is learned within 10% of `/usr/bin/time -l` max RSS on the Mac and of `memory.peak` on Linux | `platform` CPU ops, `daemon/heavy.go` | 250 |
| P3 | **Pressure readings in shadow**: `Platform.Pressure()`, normalised to Calm, Tight and Thrash; the readings and the "would pause" decisions are journaled; nothing acts. `ls --all` shows them | On Linux CI, a scope with a low `memory.high` and `load mem` reads Thrash within 3 s; on the Mac, `memory_pressure -l warn` reads Thrash; the cost per tick is recorded | the sampler | 300 |
| — | **The experiment** on the Mac, then on OVH (section 7), with P3's shadow log as a third witness | The decision rule, written up in `docs/research/pressure.md` | — | — |
| P4 | **The core pause model**: `Run`, `Reading`, the effects, I18 to I21 and I17′, in the DST | 10,000 seeds; each new guard removed fails a seed | `core`, `dst` | 700 (400 core, 300 DST) |
| P5 | **Pause and resume in the platform**: STOP and CONT with a rescan; every kill sends CONT; `Recover` CONTs | Conformance: a paused tree uses 0 CPU over 5 s; a child forked during the pause is stopped; a SIGTERM to a paused tree ends within its grace; a crash during a pause leaves no process stopped | `platform/kill.go` | 350 |
| P6 | **Acting**, behind the machine config line `pressure = "act"` (default `"shadow"`), switched on per machine by the experiment's verdict | The real-job mix from section 7 rerun through `lease` with the same verdict as the prototype | the daemon | 150 + docs |
| P7 | **Only if C won on a machine**: memory admission by estimate, on that machine only | The 1.4× mix through `lease` has zero OOM kills | `core` admit walk | 200 |

Order logic: P0 removes the CPU gate before anything else builds on it. P1 to P3 measure and change no behaviour. P4 and P5 can run side by side once P3's readings exist. P6 waits for the verdict.

## 9. Risks, and what remains Edo's call

**Risks:**
- Pausing can turn thrash into a timeout failure. The zero-spurious-failures bar exists for this. If it fails, pause loses to plain thrash on the real jobs (inferred).
- The Mac's level is coarse and its thresholds are hidden. A swap-in rate is the better trigger, but its threshold depends on how the Mac behaves today (inferred).
- On OVH, measuring per call reads RSS, which counts shared pages more than once (inferred). The bias is toward pausing too early, which is the safe side.
- Measured memory misses short-lived processes, so builds are under-learned (inferred).

**Edo's calls**, each with my default:

1. **#14's CPU-fit gate, `--heavy`, `--work` and "urgent"**: drop them in #14 before merge, which is cheaper than unit P0. Default: drop the fit gate and the flags, and keep the sampler and the learning.
2. **"Finish sooner" means the waiting job, not the mean.** Under that reading, CPU never justifies waiting, even though queueing would lower the mean finish time at load 29 on 12 cores. Default: keep it per waiting job, as written.
3. **OVH swap**: a swap file on the NVMe, for example 16 GiB, would let a pause free memory there, and would turn OOM into slowdown. Default: test pressure admission first. Ask for swap only if C wins there.
4. **Steer the kernel's OOM victim**: an `oom_score_adj` of +500 on call trees would make the kernel kill a test rather than an agent, which is what happened 19 times. It is not a kill by `lease`, but it chooses one. Default: yes on OVH.
5. **A runaway that stays paused** (a 591 GB `node`) holds its memory on OVH for as long as it is paused. Default: pause, print it, and never kill. Edo decides whether a tree past twice its estimate and still growing may be killed.
6. **Moving `lease run` commands into their own scope** on Linux would allow the freezer and exact `memory.peak`. It would also take them out from under T3's cap. Default: no. Use signals.
7. **The pause budget** (120 s, or a quarter of `--max`) and **the quiet bound**. Default: as stated, aligned with whatever bound #14 lands.
8. **The experiment window on the Mac**, with his work idle. Default: one evening.

## Sources

- Kernel PSI: <https://docs.kernel.org/accounting/psi.html>
- cgroup v2 freezer, `memory.peak`, `memory.high`: <https://docs.kernel.org/admin-guide/cgroup-v2.html>
- systemd-oomd defaults: <https://man7.org/linux/man-pages/man5/oomd.conf.5.html>
- oomd: <https://facebookmicrosites.github.io/oomd/docs/overview>; senpai: <https://github.com/facebookincubator/senpai>
- Borg, EuroSys 2015, §5.5: <https://research.google.com/pubs/archive/43438.pdf>
- Autopilot, EuroSys 2020, §3.2: <https://research.google/pubs/autopilot-workload-autoscaling-at-google-scale/>
- Apple M2 Max media engine: <https://www.apple.com/newsroom/2023/01/apple-unveils-m2-pro-and-m2-max-next-generation-chips-for-next-level-workflows/>
- Apple SDK headers: `dispatch/source.h` (pressure flags), `mach/vm_statistics.h` (swap-ins), `sys/resource.h` (`ri_phys_footprint`, `ri_lifetime_max_phys_footprint`)
- Local: `~/.lease/journal` (the 3 Dec quiet timeline), `docs/research/` (`lane-A-scope`, `lane-C-platforms`, `ovh-facts`, `experiments/E4-*`), and PR #14 at `origin/t3/lease-audit-fixes` (`61a382c`, `e3b63bd`, `9691f05`, `491d3c5`)

## Scheduling the Mac experiment (Edo, 3 Dec)

Run it late at night, and only once the Academy thread has no running and no planned work: every builder finished and nothing queued in its plan. Check that thread before starting, not just the load.

## Edo's calls (3 Dec)

- **OOM priority on Linux: yes.** Processes `lease` starts get a higher `oom_score_adj` than the agents (T3 gives `claude` 800), so the kernel kills a test or build before an agent. This is a small unit of its own after #14, with a check on the OVH box that a leased process reads the raised score. Landed 4 Dec, as an absolute 1000: above any agent's 800, and the -900 that T3's server and sshd pass to work started from them (above).
- **More swap on OVH: only if the experiment shows pausing alone cannot stop the OOM kills.**
- **Killing runaways: no.** Pause only; revisit if the experiment shows runaways matter.
