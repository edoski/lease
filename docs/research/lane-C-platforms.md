# Lane C: the two platforms, and how owners show up on each (30 Nov 2026)

Labels: **measured** (read or counted it this session), **code** (read in T3's shipped bundle, `/Applications/T3 Code (Nightly).app/Contents/Resources/app.asar`, Mac build 0.1.10-nightly.20261113), **documented** (OS or kernel documentation, not run here), **inferred**, **guess**. Nothing ran on the OVH box. Its facts come from T3 thread history read through the linked environment, the 22 Nov setup transcript (`~/.claude-3/projects/-Users-edo--t3-worktrees-journal-t3-428bee0b/fc3098be-….jsonl`) and the journal memory `cloud-box.md`.

## 0. The five things that matter most

1. **On Linux, T3 already kills everything an agent starts when the agent's session ends (code).** T3's `AgentScope` runs every agent process in a transient systemd user scope `t3code-<name>-<rand8>.scope`, inside the slice `app-t3code-agents-<sha12(stateDir)>.slice`. When the session's runtime closes, a finalizer runs `systemctl --user stop` on the scope. At server start, `stopLeftoverAgents` stops the whole slice. A cgroup catches `setsid`, `nohup` and double forks, so no detach trick survives. That explains the OVH setup report "the sandbox shut down whenever the session that started it ended" (measured). On Linux, `lease` therefore *must* start leased processes from its own daemon, in its own systemd units. It cannot fork them from the agent's call.
2. **T3 caps agents' memory on Linux, but not what agents launch elsewhere (code).** The agents slice gets `MemoryHigh = max(total−6 GiB, total/2)` and `MemoryMax = max(total−4 GiB, 0.75·total)`. On OVH's 31.2 GiB that is about 25.2 and 27.2 GiB (computed). Their parent slice `app-t3code.slice` has `CPUWeight=10 IOWeight=10 TasksMax=25%`. Anything `lease` runs outside those slices is not bounded by them. The OVH box ran out of memory repeatedly on 23 and 24 Nov (section 2). So `lease`'s own slice needs a `MemoryMax`, and the two budgets together must fit in RAM.
3. **Clones: APFS has them everywhere, and OVH probably has none (inferred).** OVH's root is `/dev/md3`, a 934 GB mdraid RAID 0 (measured). Its filesystem type was never printed. Ubuntu's OVH template is ext4 (inferred), and ext4 has no reflink. Agents there already use `cp --reflink=auto` (measured), which silently does a full copy on ext4. This is the one primitive where the Mac is strictly better, unless Edo gives the box an XFS or btrfs volume.
4. **T3 now exposes helper (subagent) lifecycle, so the hook is not the only route (measured).** A parent thread's `pendingBackgroundTasks` lists `{taskId: <Claude agent_id>, kind: "subagent", childThreadId: "thread:subagent:<16hex>"}`. This lane appears there as `afe44b79c88f51147` ↔ `thread:subagent:436cf2fbc0160b5b`. A helper's end is its entry leaving that list. The agent id is still absent from the agent's shell environment (measured), so only a hook can stamp it on a call.
5. **Thread ids come in at least six shapes, and parent links stop at machine borders (measured).** On OVH, 23 of 23 `mcp:launch:` threads have `parentThreadId: null`, including the builders that a Mac thread launched. An OVH-side `lease` cannot see a Mac root's settle.

## 1. Platform layer

### 1.1 Primitive by primitive

| Primitive | macOS (Edo's MacBook: macOS 27.0, 12 cores, 96 GiB, APFS, measured) | Linux (OVH: Ubuntu 26.04.1, kernel 7.0.0-43, cgroup v2, systemd, measured) | Strictly better on Linux? |
|---|---|---|---|
| **Supervisor** | A user LaunchAgent (`~/Library/LaunchAgents`, gui domain), `KeepAlive`, `ProcessType=Interactive` (a `Standard` job gets "light resource limits", per the v1 design's reading of `launchd.plist(5)`), and `AbandonProcessGroup=true` so a daemon restart does not kill its children. It starts at login, not at boot (documented). T3 on the Mac is not a service: `t3 status` says "Service not installed", and the server (pid 65298) is a child of the Electron app under launchd, started on 19 Nov 11:45 (measured). | A systemd user service `lease.service` under the user manager. Linger is on for `edo` (`loginctl enable-linger edo`, measured), so user units run at boot with nobody logged in. T3 itself runs as user unit `t3code.service` with `KillMode=mixed`, `OOMPolicy=continue`, `Restart=always`, `MemoryLow=1536M`, `ManagedOOMPreference=avoid` (code). On OVH, `t3 service protect` added drop-ins: `app.slice MemoryLow=1536M`, `init.scope MemoryLow=256M`, `t3code.service OOMScoreAdjust=-900` (measured). | Equal for supervision. Linux is better for boot-time start. |
| **Where a leased process lives** | Its own session (`setsid`), as a child of the daemon. There is no kernel container for a process tree. | One transient unit per lease in a `lease.slice` (`systemd-run --user --unit=lease-<id> --slice=lease.slice`, or D-Bus `StartTransientUnit` directly). The alternative is a `lease.service` with `Delegate=yes` that makes child cgroups itself. Either way, keep leases **outside** the daemon's own unit, so that upgrading or restarting the daemon never kills them. T3 does exactly this with its `survivesRestart` slice (code). | **Yes.** The cgroup is a record of membership that cannot go stale. |
| **Finding the whole tree** | No kernel set. Use the process group and session id, and stamp `(pid, start time)` from `proc_pidinfo(PROC_PIDTBSDINFO).pbi_start_tvsec` (documented). Children that call `setsid` or `setpgid` themselves escape the group: Playwright launches browsers as group leaders (v1 design A2), and Postgres's postmaster is a single leader with children (documented). So also stamp an env nonce (`LEASE_ID=…`) and find carriers with `sysctl KERN_PROCARGS2`, which works for same-uid processes (documented). `kqueue NOTE_TRACK` is not supported on modern macOS (documented), so finding descendants means scanning. T3 itself kills Mac process trees by repeated ppid discovery passes with identity checks: SIGTERM ×4, a 1 s grace period, then SIGKILL ×4 (code, "ACP process tree … retained owned processes"). | `/sys/fs/cgroup/<unit>/cgroup.procs` is the exact set. Nothing escapes except through an explicit `systemd-run` into another unit, which is what eve's practice host does (measured, `hostMemory.ts`). | **Yes** |
| **Killing safely** | `kill(-pgid)` plus nonce carriers, each re-stamped right before the signal. A pid reused between the stamp and the kill is a narrow but real race (inferred). | `echo 1 > cgroup.kill` (kernel ≥5.14; OVH runs 7.0, measured) kills the whole set atomically, with no reuse race. Use `pidfd_send_signal` for the leader. T3 uses `cgroup.kill` first and falls back to `systemctl --user kill --signal=SIGKILL` (code). | **Yes** |
| **Exit notification** | `kqueue EVFILT_PROC NOTE_EXIT` on each leader. Re-stamp after registering, because the process may already be gone (v1 design A27). There is no "tree empty" event. | Leader: `pidfd` plus poll. Whole tree: inotify on `cgroup.events`, where `populated 0` means everything is gone. OOM: `memory.events` `oom_kill` (T3 reads both, code). Using units, systemd's `Result=oom-kill` names the cause. | **Yes** (a "tree empty" event and a named OOM cause) |
| **Memory accounting** | Poll `proc_pid_rusage(RUSAGE_INFO_V4).ri_phys_footprint` per process and sum it per lease (documented). For machine pressure, use the Dispatch memory-pressure source, which is event-driven, and `host_statistics64` (documented). | `memory.current`, `memory.stat` (anon vs file), `memory.peak` per cgroup. This is exact and counts tmpfs pages the lease wrote. For pressure, use PSI (`/proc/pressure/memory`) with poll triggers, plus `MemAvailable`. eve already reads the cgroup chain (`apps/server/scripts/sandbox/memory.ts`, measured). | **Yes** |
| **Memory hard cap** | None. `RLIMIT_AS` and `RLIMIT_RSS` are not enforced on macOS (documented). The only cap is polling and killing at the threshold, which is slow and approximate. eve's practice host does nothing here on the Mac ("Elsewhere (macOS, no cgroup) nothing is read and every copy fits", measured). | `MemoryMax`, `MemoryHigh` (throttles before the cap), `MemorySwapMax=0`, `OOMPolicy=stop|continue`. eve's practice host already does `systemd-run --user --scope -p MemoryMax=… -p OOMPolicy=continue` (measured). | **Yes, decisively** |
| **CPU** | `setpriority` or nice, `taskpolicy -b` (background QoS), launchd `ProcessType`. No quota (documented). | `CPUWeight`, `CPUQuota` (cpu.max hard), `IOWeight`, `TasksMax`. T3 gives agents `CPUWeight=10` (code). So a lease slice left at the default weight of 100 outranks every agent 10 to 1. Choose this on purpose. | **Yes** |
| **Admission signal** | Free plus purgeable plus compressor numbers, and the pressure level (documented). The 29 Nov research measured load above 24 on 12 cores in 1,054 of 3,052 readings. | PSI `some/full avg10` and `MemAvailable` capped by the tightest cgroup ancestor. eve's `cgroupChain` does this already (measured). | **Yes** |
| **Disk clones** | `clonefile(2)` clones a file or a whole directory tree in one call (documented). `cp -c`. Postgres 18's `file_copy_method=clone` works on APFS (prior art in REPORT 7). | Reflink (`FICLONE`, `copy_file_range`) only on XFS (`reflink=1`), btrfs or bcachefs (documented). **ext4 has none.** OVH root `/dev/md3` is 934 GB with 883 GB free (measured), filesystem type not measured, ext4 inferred. Overlayfs gives copy-on-write per directory. Copy-up copies the whole file on first write, so it suits read-mostly trees (`node_modules`, build outputs, seed templates) but not Postgres data folders. The kernel allows unprivileged overlay mounts in a user namespace (documented). | **No. Strictly worse on OVH** unless Edo adds an XFS or btrfs volume. One option is a loop-mounted XFS image on the free RAID space; edo has passwordless sudo (measured). Decision for Edo. |
| **Scratch and temp** | `/tmp` → `/private/tmp` sits on APFS, on disk (measured). | **OVH `/tmp` is a RAM tmpfs with a per-user quota** (measured: "/tmp's per-user quota was full", "/tmp, which here sits in RAM", 3.4 GB of Daedalus masters left there). tmpfs pages count as memory and are not freed when the writer exits. A reboot wipes them: on 23 Nov, "the scratchpad is gone … my seeded data wiped" (measured). | Worse by default. `lease` must put scratch on disk (`~/.local/state/lease/…` or `/var/tmp`) on Linux. |
| **Docker** | Colima, a Lima VM (`default` is stopped, aarch64, 2 CPU, 4 GiB, 100 GiB, measured). A shared VM meant 75 starts at a median of 17 s, resize wars, and context switches that hit other agents (REPORT 4–5). | Native `dockerd` is present (`/usr/bin/docker`, measured). Each container is its own cgroup scope under `system.slice`, with real `--memory` and `--cpus` caps visible from the host. There is no VM and no start cost. Not measured: whether `edo` is in the `docker` group, the storage driver, and rootless Docker. A throwaway Docker Postgres was used there on 24 Nov (measured). Container memory sits outside `lease.slice`, so `lease` must cap each container and add its `memory.current` to the lease. | **Yes** |
| **VMs** | Only as the Docker host (Colima), plus an occasional sized private VM for a heavy job (REPORT 3). | None needed. No OVH thread mentions qemu or KVM (measured: search returned nothing), and no failure in the evidence needs a VM on Linux. A "private sized Docker daemon" ask becomes cgroup caps per container. Lima, QEMU and Firecracker solve no measured problem here. | **Yes** (the primitive goes away) |
| **Ports** | Ephemeral range 49152–65535 (measured). BSD semantics: a bind to `127.0.0.1:P` *with* `SO_REUSEADDR` can succeed while another socket holds `*:P` (documented). So a probe bind must set no reuse option and must test the wildcard address and both loopbacks, v4 and v6. | Ephemeral range 32768–60999 by default (documented; OVH value not measured). `net.ipv4.ip_local_reserved_ports` can fence a range off from ephemeral use (one root sysctl). `SO_REUSEADDR` on Linux never allows a second listener (documented). systemd socket activation (`LISTEN_FDS`) can hand over a bound socket, which removes the race for servers that accept it (most dev servers do not). | Slightly. A reserved-ports sysctl exists. |
| **Shared port policy** | One range below 32768, for example 20000–32767, sits outside **both** ephemeral ranges, so the kernel never hands a leased port to someone's outgoing connection on either OS (inferred from the two ranges). Hold each port with a listening socket in the daemon until the process binds, then confirm the listener's pid or cgroup belongs to the lease. Port clashes did happen on OVH: "on P3's app by a port clash" (measured). | | |
| **Socket paths** | `sun_path` is 104 bytes (documented). A Claude scratchpad path for a socket here is 141 bytes (measured). Use `/tmp/l/<id>/`. | `sun_path` is 108 bytes. Use `$XDG_RUNTIME_DIR/lease/<id>/` (`/run/user/<uid>`: a tmpfs kept by linger and cleared at reboot, the right lifetime for sockets). Abstract sockets exist on Linux only. | Equal |
| **Caller identity from the kernel** | `LOCAL_PEERPID` on the daemon's Unix socket, then walk ppid to the `claude` process (measured: each Bash call is its own process group, PGID 80928, under `claude` pid 73096). | `SO_PEERCRED` pid, then `/proc/<pid>/cgroup` names the caller's `t3code-*.scope`. This is unforgeable: it proves the call came from *some* T3 agent session. Mapping a scope to a thread lives only in T3's memory (`scopeByThread`, code). | Yes, for proof of origin. Neither OS can name the thread. |

### 1.2 The narrow platform interface

The core needs eleven operations. Everything else (registry, ports, owners, release rules, recipes) is the same pure code on both OSes. Signatures are illustrative:

```ts
interface Platform {
  spawnGroup(id: LeaseId, cmd: Argv, env: Env, limits: Limits): Handle   // mac: fork+setsid+nonce; linux: transient unit in lease.slice
  members(h: Handle): Pid[]                                              // mac: pgid ∪ nonce scan, stamp-checked; linux: cgroup.procs
  killAll(h: Handle, grace: Ms): void                                    // mac: TERM→KILL by stamp; linux: cgroup.kill
  onEmpty(h: Handle, cb: (cause: "exit" | "oom" | "killed") => void)     // mac: kqueue NOTE_EXIT on leader + rescan; linux: cgroup.events, memory.events
  usage(h: Handle): { memBytes: number; cpuMs: number }                  // mac: summed phys_footprint (sampled); linux: memory.current, cpu.stat
  capsEnforced: { memory: boolean; cpu: boolean }                        // mac: false/false; linux: true/true. The core asks, never assumes
  pressure(): { memAvailable: number; level: "ok" | "warn" | "critical" } // mac: dispatch source + vm stats; linux: PSI + MemAvailable
  clone(src: Path, dst: Path): "cow" | "copy"                            // mac: clonefile; linux: FICLONE if supported else copy (reported, never silent)
  holdPort(range): HeldPort                                              // same code on both (bind v4+v6, no reuse flags); differs only in range
  socketDir(id: LeaseId): Path                                           // mac: /tmp/l/<id>; linux: $XDG_RUNTIME_DIR/lease/<id>
  adopt(): Handle[]                                                      // after a daemon restart. mac: registry + stamps; linux: list lease-*.service / cgroups
}
```

Two rules keep the surface honest:

- **`clone` reports what it did.** An agent that asked for a copy-on-write clone and got a 2 GB copy on ext4 must see `CLONE=copy`. Today `--reflink=auto` hides it (measured).
- **`capsEnforced` is false on the Mac.** The core then enforces memory by admission plus a polling killer, and it says so in `lease ls --status`. One protocol, with honest differences.

## 2. The OVH box (`amoreg-ovh`)

| Fact | Value | Label |
|---|---|---|
| Hardware | OVH RISE-3: Ryzen 9 5900X (12 cores, 24 threads), 32 GB RAM (`free`: 31 GiB), about 950 GB NVMe in RAID 0 with no redundancy. Amir set it up and gave it to Edo on 22 Nov. | measured |
| OS | Ubuntu 26.04.1 LTS, kernel `7.0.0-43-generic`, x86_64, timezone Europe/Rome | measured |
| Disk | `/dev/md3` mounted on `/`, 934 G, 3.3 G used at setup. Filesystem type never printed. | measured; ext4 inferred |
| Swap | 1 GB, full during the 23 Nov rounds | measured |
| `/tmp` | RAM tmpfs with a per-user quota | measured |
| Docker | Installed (`/usr/bin/docker`), native. Group membership and driver not checked. | measured / unknown |
| T3 | `t3` 0.1.12-nightly.20261122 at `~/.local/bin/t3`. User systemd service, linger on, `t3 service protect` applied. Serves on `127.0.0.1:3773`, published only through Tailscale Serve (`amoreg-ovh.tail9e686f.ts.net`). T3 Connect off. Linked from the Mac as environment `25bbb5e7-…` with full access, expiring 22 Dec 2026. | measured |
| Access | Edo uses T3 only. ufw allows 22/tcp and tailscale0. The box is tagged `tag:agents` with no grants, so it reaches none of Edo's devices. `/Users/edo` is a symlink to `/home/edo`, so Mac paths in briefs work. | measured |
| Agents | The same four Claude accounts as the Mac. 301 threads by 29 Nov. Of the newest 100: 28 `thread:delegated-task`, 23 `mcp:launch`, 44 `thread:subagent`, 5 user threads, and 70 of the 100 are settled. Worktrees live under `/home/edo/.t3/worktrees/<repo>/…`. A Mac thread cannot `delegate_task` with worktree isolation into a linked environment, so builders there are `t3_thread_launch` threads with no parent link, which the launching thread must settle itself. | measured |
| What runs there | The journal (learnharness) builders. Hawk (a daily systemd user **timer**, running from its own copy of eve's main at `~/.local/share/hawk/amoreg-eve`, plus its build and fix threads). The Academy council rounds r0–r5: judges, reproducer and fix builders, the eve sandbox, the practice host, the Academy site and Postgres 17 from Ubuntu's packages. The apt install started a default Postgres cluster as a system service; an agent stopped and disabled it. | measured |
| How stacks survive there | The council moved the sandbox and site into their **own systemd user units**, because they died with the starting session. The practice host runs in `amoreg-practice-host-<pid>.scope` with `MemoryMax`, outside the council's stack scope. | measured |

**Resource problems so far (all measured, from OVH thread history):**

- **Out of memory, repeatedly.** 23 Nov r2: 13 kernel kills between 14:19 and 14:39, memory peaking at 30.9 of 31.2 GB, 8 practice copies dropped, "21 OOM kills since 14:00 in the journal". r3: 5 episodes between 21:47 and 22:49, killing judge agents and their browsers, and "the OOM killer fired 4 times this round, killing agent processes rather than the stack". 24 Nov 12:08–12:14: "came from another thread's renders". About 2.4 GB sat idle "with no measured cause".
- **The OOM wedged the box.** "Processes stuck in the kernel, the box-wide test lock can't move, any fresh app seed hangs". It was rebooted on 23 Nov, which wiped scratchpads and seeded data and stopped servers.
- **tmpfs quota.** Copies were dropped with `ENOSPC` while `/tmp`'s per-user quota was full. The fix moved scratch to disk.
- **Hand-rolled coordination.** A box-wide test lock was once held by a stuck script and freed only by messaging its owner. A port clash put one builder on another builder's app. Agents measured memory "by cgroup/PSS" by hand each round, and a fix added per-round load sampling.
- **Agents' work died with its session** (point 1 of section 0).

**Unknown, to ask or to measure by a T3 thread on the box:** the filesystem type of `/dev/md3`, whether `edo` is in `docker`, Docker's storage driver, `/dev/kvm`, the ephemeral port range, the size of `/tmp`'s quota, and whether the 22 Nov T3 build (newer than the Mac's 13 Nov bundle read here) still has `AgentScope` (inferred yes, since the OVH symptom matches it).

## 3. Owners on each machine

### 3.1 What an agent shell has (measured here, on the Mac, inside a background helper)

`T3CODE_THREAD_ID` is the **parent's** id (`mcp:launch:bc34…`), not this helper's. `T3CODE_CLI_PATH`, `CLAUDE_CODE_SESSION_ID` (the parent's session, shared), `CLAUDE_PID` (the parent's process, shared: helpers run inside it), `CLAUDE_CODE_CHILD_SESSION=1`, `CLAUDE_CODE_SESSION_ATTENDED=0`, `CLAUDE_CODE_ENTRYPOINT=t3-code`. **No agent id and no `T3CODE_WORKTREE_PATH`** (the latter appears only in project scripts; the bundle names `T3CODE_WORKTREE_PATH` and `T3CODE_PROJECT_ROOT`, code). OVH shells: same server code, so inferred the same.

### 3.2 Thread id shapes (measured)

`<uuid>` (user thread), `mcp:launch:<64hex>` (from `t3_thread_launch`), `mcp:<uuid>` (OVH journal builders), `thread:delegated-task:command%3Amcp%3A…`, `thread:subagent:<16hex>` (current helper threads), and `thread:provider:claudeAgent:native-thread:…:a<16hex>` (older helper threads; the tail is the Claude agent id). `lease` must treat ids as opaque strings and must never parse them for meaning.

### 3.3 Lifecycle events

| Event | How T3 represents it | Observable locally (Mac) | Observable on OVH | Notes |
|---|---|---|---|---|
| Thread settled, unsettled | `settled`, `settledAt` | `t3 thread show <id> --json` (0.28 s, measured); `statev2.sqlite` (25 GB plus a WAL, written at least every 2 s per the v1 design) | Same CLI on the box; the same DB under `/home/edo/.t3/userdata` (inferred) | No push API. `t3 thread` has only `list`, `start`, `send`, `show` (measured). |
| Archived, deleted | `archived`; "not found" | same | same | |
| Turn end | A run's `completedAt`. The Stop hook fires. | hook, CLI | hook, CLI | Turn status lies for owners. The parent reads `status: completed` while 4 helpers run (measured), and a helper thread reads `status: idle` with `runCount: 0` while it works (measured). |
| Helper (subagent) end | The parent's `pendingBackgroundTasks` entry `{taskId, childThreadId}` disappears. The SubagentStop hook fires. | CLI or DB poll of the parent; hook | same | Measured for background helpers. Foreground helpers: not checked (guess: listed too). |
| Delegated task end | The child thread settles (rule 8), with terminal run status | CLI | CLI | OVH `t3_thread_launch` builders have no parent link (measured). |
| Usage-limit pause | Run `failed`, then a hidden armed resume. The next turn runs in a new provider process (Edo's CLAUDE.md). | CLI shows `failed` | same | It must not count as owner gone. **On Linux the provider session ending stops its scope** (code), so whatever the agent started itself dies at the pause. `lease`-owned processes do not. |
| Provider process recycled | `claude` pids live per session, not per thread. The Lease thread from 29 Nov runs in a process started 30 Nov 11:41 (measured). | `CLAUDE_PID` and kqueue | `CLAUDE_PID` and the scope's `cgroup.events` | Never an owner-gone signal |
| Worktree removed | `storageCleanup`: 7 days idle, 1 day after settle, on merge, on delete. Hourly sweep (tooling.md, measured). OVH copied the same settings (measured: the `storageCleanup` key was carried over at setup). | `fs.watch` plus `git worktree list` | same | The strongest gone signal. It never fires for scratch or main-checkout threads. |
| T3 server restart | Mac: server pid 65298 started 19 Nov 11:45 (measured), the day "every process sessions had started" died. The bundle kills each provider's tree by discovery (code). | WAL recreated, server pid changes | `stopLeftoverAgents` stops the whole owned agents slice at start (code), so every agent-started process dies, with certainty | Processes under `lease`'s launchd agent or systemd unit are outside both mechanisms (inferred from the code paths; prove it with one real restart). |
| Box reboot | none | n/a (Mac reboots are rare) | Happened on 23 Nov (measured) | `lease` restarts at boot through linger. Every lease is found stopped, `/tmp` and `/run/user` are empty, and the registry on disk is the truth. |

### 3.4 Across machines

Each machine's `lease` sees only its own T3. A Mac thread that launches OVH builders is not their parent on OVH (measured), so OVH roots are the OVH-local threads. A cross-machine root needs either the launching thread to settle its OVH children (the memory's rule today, which held for 70 of the newest 100 threads) or a link carried in the launch (T3 has `delegatedFrom` at launch time; not seen on the thread record, guess). The Mac's linked-environment link expires on 22 Dec, and the box answers T3 calls only while linked. An OVH `lease` must never depend on reaching the Mac.

### 3.5 T3-independent fallbacks, and where each breaks

| Fallback | Gives | Breaks when |
|---|---|---|
| `CLAUDE_CODE_SESSION_ID` | A session for terminal or `claude -p` use | Helpers share it with their parent (measured). An account switch or resume may change homes (`~/.claude-N`), and whether the id survives is a guess. |
| `CLAUDE_PID` liveness | The end of a terminal or `-p` session | In T3 the process is recycled across turns (measured), so it means nothing for thread owners. Helpers share it (measured). |
| Process tree (ppid to the agent) | Which session started a call (Mac: `LOCAL_PEERPID`) | Detached children reparent to pid 1. Helpers share the tree. |
| Linux cgroup of the caller (`SO_PEERCRED` → `/proc/pid/cgroup`) | Unforgeable proof that the call came from a T3 agent scope, and that scope's lifetime | Linux only. The scope dies with every session recycle, and the scope-to-thread map is private to T3. |
| Hook stamping (PreToolUse injects `agent_id` and `session_id`) | Helper identity | The hook is Claude-only. It misses Monitor-run commands (v1 design), and Codex has no equivalent. Install the hook on each machine. |
| Checkout gone (`git worktree list`) | Any agent tool | Scratch and main-checkout threads never lose their checkout. |

## For the architects

1. On Linux, T3 stops an agent's systemd scope when its session ends and stops the whole agents slice at server start. Every leased process must therefore be started by `lease`'s own systemd unit, outside `app-t3code*.slice`. A fork from the CLI call dies with the agent (code; OVH symptom measured).
2. `lease.slice` needs its own `MemoryMax`, sized together with T3's agents slice (`MemoryMax ≈ RAM−4 GiB`, `CPUWeight=10`), or the box overcommits again. OVH OOMed at least 4 times in 2 days and wedged into a reboot (measured).
3. The platform seam is about eleven operations (spawn, members, killAll, onEmpty, usage, capsEnforced, pressure, clone, holdPort, socketDir, adopt). Everything above them is shared, pure code.
4. The Mac cannot cap memory (no cgroups, and `RLIMIT` is not enforced). The core must handle `capsEnforced=false` through admission and a polling killer, and must report it.
5. Copy-on-write clones are free on APFS and probably absent on OVH (ext4 inferred). `clone()` must report `cow` or `copy`. Whether OVH gets an XFS or btrfs volume is Edo's call.
6. OVH `/tmp` is RAM with a quota and is wiped at reboot. Scratch goes on disk, sockets go in `$XDG_RUNTIME_DIR`, and state goes in `~/.local/state`.
7. Leased ports come from one range below 32768, outside both OSes' ephemeral ranges. Probe binds use no reuse flags and test both families plus the wildcard address.
8. Helper identity exists only in hook input and in the parent's `pendingBackgroundTasks` (`taskId` = Claude agent id ↔ `childThreadId`). Shell env carries only the parent's thread, session and pid.
9. Thread ids are opaque, in six shapes. On OVH, launched builders have no parent, so each machine's roots are local and `lease` never calls across machines.
10. Docker needs no VM on Linux: native `dockerd` with per-container cgroup caps and owner labels. Colima's lifecycle stays a Mac-only concern.
