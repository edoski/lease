# The macOS platform (unit L3)

`platform/darwin` is §6's platform on macOS, behind the interface and suite in `platform` and `platform/conformance` (`docs/linux.md`). Each step's processes lead their own sessions (`setsid`). Membership comes from stamps, `TMPDIR` read through `KERN_PROCARGS2`, and the closure. Kills go by verified stamp, exits are watched by kqueue, `ListenerOf` reads each process's own sockets, and `Clone` is `clonefile`. Activation comes from a LaunchAgent's socket, with the idle check at activation (`platform.AcceptNow`) and a 1 s floor under the exit. This note lists what L5, L6 and L8 must hold to on the Mac. `docs/design.md` §6 remains the source for every rule.

## Checks

| Check | Command |
|---|---|
| The shared membership rules and kill loop, the stamps' bookkeeping and the `KERN_PROCARGS2` parser, pure (Linux CI runs them too) | `go test ./platform && go test ./platform/darwin -run 'Remember\|ParseArgs\|Peer'` |
| The shared suite, plus the Mac's own cases: the closure over hidden environments (own session, a shell's child, an orphan, a restarted daemon) and over a readable environment without `TMPDIR`, a member born during a stop, `INT`, and `ListenerOf` against every listener `lsof` shows | `CGO_ENABLED=0 go test ./platform/darwin` |
| E1 from Go: a launcher spawned by `Spawn`, members checked against a 5 ms lineage watch, a `ps` closure and `lsof`. For eve's sandbox: `LEASE_E1_DIR=<eve>/apps/server LEASE_E1_UP="node scripts/sandbox/cli.ts up --pg --api --instance 61" LEASE_E1_DOWN="node scripts/sandbox/cli.ts down --wipe --instance 61" LEASE_E1_ENV="BUN_INSTALL_CACHE_DIR=$HOME/.bun/install/cache"` | `CGO_ENABLED=0 go test ./platform/darwin -run E1 -v` |
| P5 under the test label `dev.lease.test.l3`: 3 × 40 calls, a 300-call burst, zero processes after the idle exit, a `SIGKILL`ed daemon's child adopted 3/3. It loads its own agent from `~/.lx/l3d`, then unloads and deletes it | `LEASE_LAUNCHD_TEST=1 CGO_ENABLED=0 go test ./platform/darwin -run Launchd -v` |
| The darwin code vets and compiles on Linux | CI: `GOOS=darwin CGO_ENABLED=0 go vet ./platform/...` |

The backend uses no cgo. libproc, `launch_activate_socket` and, for the pg kind, `semget` and `semctl` (`darwin.Semget`, `darwin.Semctl`) are called through libSystem trampolines, the way Go's `syscall` and `x/sys/unix` call libSystem, so the build needs no C toolchain. On this Mac, cgo links only against SDK 26.5; P1 hit the same `tapi` error with SDK 27.

## Measured (Mac, macOS 27.0, 12 cores, load 5.2 to 13.4 with other agents running; the last run at the PR head)

| Check | Result |
|---|---|
| E1 from Go, five runs (the last at the PR head; three on the same backend before it moved onto the shared interface) | eve `up --pg --api` took 17.3 to 23.1 s. Each run found all 24 live members, with 0 extra and 0 missed: 10 by a readable `TMPDIR`, 14 by stamp or closure. The `ps` closure was equal. `ListenerOf` against `lsof`: 135 to 163 machine ports, 10 of them the lease's, 0 mismatches. After `down --wipe` and `Kill`: 0 members, and SysV ids unchanged |
| Shared suite and Mac cases | All pass. `lsof`: 150 machine ports, 3 of them the lease's, 0 mismatches. A mutation that removes the parent rule fails `TestClosure`: the child in its own session is lost |
| P5 bench, 3 × 40 calls, gaps of 0 to 2.5 s | 120/120 ok; 17, 22 and 27 activations; p50 0.39, 14.5 and 15.8 ms; max 27 to 34 ms; 0 over 100 ms |
| P5 burst, 15 rounds of 20 parallel calls, 0.95 to 1.15 s after a call | 300 calls, 0 failed, max 26 ms, 10 activations |
| Idle exit | 0 daemon processes 1.05 s after the last call, which is the floor |
| Daemon `SIGKILL`, 3/3 | The child (`/bin/sleep`, whose env is unreadable) lived. The next call relaunched the daemon, which adopted the child from its persisted stamps in 37 to 41 ms. `rm` then left 0 processes. The test waits 1.1 s before each kill, because launchd delays the relaunch of a job killed sooner after its launch, by up to 1 s |
| Process table scan, 1,276 processes | warm: 0.50 to 0.67 ms. Cold, the first scan after launch: 6.6 to 7.6 ms with 8 readers, 15 to 16 ms with one |

An activation costs 15 to 34 ms, as in P5. An earlier build scanned the table in `New`, so every activation read it cold, and activations cost 40 to 75 ms. `New` now reads nothing, and only an activation that asks about a process pays the cold scan; an adoption costs 37 to 41 ms. A ready `get` pays one warm scan of about 0.6 ms, plus `ListenerOf`.

## For L8

- `darwin.New(Config{Root, DropEnv, Skip, IDOf})`, once per daemon. `IDOf` works as on Linux. `New` reads no process.
- `darwin.Listener()` takes the agent's socket. Exit only when idle and at least `darwin.Floor` (1 s) after launch. Let only the accepting goroutine exit: when the daemon goes idle, wake it with `SetDeadline(now)` on the listener; under the daemon's lock it then runs `platform.AcceptNow` once and exits only if nothing is pending. That last accept is the idle check at activation too, and no accepted connection is lost to the exit. `launchd_test.go`'s daemon does exactly this.
- `darwin.Agent{Label, Program, Socket, Stderr, Env}.Install(dir)` writes `<dir>/<label>.plist` and bootstraps it into `gui/<uid>`. `lease setup` passes `~/Library/LaunchAgents`. The plist carries P5's settings: `Sockets`, `ThrottleInterval` 1, `AbandonProcessGroup`, `ProcessType Interactive`, and no `KeepAlive`. `Uninstall` boots it out and deletes the plist and the socket.
- Stamps persist in `<root>/stamps.json`, written by rename without fsync. `Spawn` writes the stamp before it returns. If the write fails, `Spawn` kills the process and fails, so a restarted daemon can adopt everything spawned.
- `Watch` gives the exit code of a process this daemon spawned; one a signal killed reads 128 + the signal's number, with its name, as on Linux and in a shell. For an adopted process, macOS gives the status only to the parent, so `Code` is -1. `OOM` is never set on the Mac.
- `Kill` runs `platform.Kill`, the loop Linux runs too. It rereads the stamp before each signal. While it waits, it checks the known members every 5 ms and rescans the table when one exits or every 100 ms, so members born during the stop get the signal too. It sends `KILL` once the grace has passed, and fails if a member still lives 5 s later (`platform.KillCap`).
- `KillCall` stops what a call left: everything carrying the call's mark, and every process of the call's recorded process groups (its command's and its exec wrap's), which catch a process whose env is hidden and whose parent exited before any scan. A group whose recorded leader's pid is another process now is spared (I3), as is another user's process; a retry after a failed stop takes from the groups only the processes that stop found (`platform.Groups`), since once a group has died whole a new process may take its id. Every process is signalled by its own verified stamp. A call's command whose shell hides its env is named through the call's CLI, which is its parent (the call id is the CLI's handle, from `<root>/c/<call>/`).
- `Peer` reads a client's audit token (`LOCAL_PEERTOKEN`): its pid and pid version, checked live through `proc_pidpath_audittoken` after the start time is read. macOS gives the token to a binary Go's linker signed ad hoc, as it signs lease's (measured on the test binary, 3 Dec).
- `CPU` is `host_statistics` `HOST_CPU_LOAD_INFO` (busy is user, system and nice ticks); its 32-bit counters wrap after about 41 days of busy time on 12 cores, and the daemon drops an interval that reads backwards. `CallUse` scans once, then reads each member of the calls by `proc_pid_rusage` `RUSAGE_INFO_V1`: its own and its reaped children's user and system time, in mach units converted by `mach_timebase_info`, and its physical footprint, the memory Activity Monitor shows. macOS answers both to a binary Go's linker signed ad hoc (measured on the test binary, 3 Dec). One sample over 20 members: 3 to 8 ms, the scan dominating.

## For L5

- Stop a cluster with `Kill(k, step, "INT", 60*time.Second)`.
- `Clone` is `clonefile` (`cow`) and keeps modes and links. A source that is a link is refused, as on Linux. A volume that cannot clone is refused, not copied: lease's root and templates live on the Mac's APFS volume.

## Beyond the design's text

- **Memory** is free plus file-backed pages (`vm.page_free_count` + `vm.page_pageable_external_count`, times the page size), XNU's own count of available memory for jetsam (`VM_CHECK_MEMORYSTATUS`, `osfmk/vm/vm_page.h`), not `kern.memorystatus_level`, which counts anonymous pages in use: 29% against 76% on this Mac on 4 Dec, and 27 GiB of 96 in `scripts/l8check`'s `memory` leg, where a `1T` floor held a new run with `waiting: memory: 27.2 GiB available, floor 1024.0 GiB; …` (measured). Test: `go test ./platform/darwin -run TestMemoryReadsTheMachine`.
- **No OOM priority.** macOS has no score a process may set for its children; `[memory] oom_score_adj` does nothing here, and nothing reports it (design §6).

- **The closure applies to every process with no readable mark,** as on Linux: one whose environment macOS hides (a `KERN_PROCARGS2` record with nothing after its arguments: Apple binaries, Postgres backends), and one whose readable `TMPDIR` lies outside the root or is unset. A `TMPDIR` under the root decides alone and names its step, lease or call. So a renderer's browser and encoder, started with `TMPDIR` moved to the renderer's own folder, are the call's through their parent: on 4 Dec, before this, an Academy timing run's four 4K renders (about 5,500 CPU-seconds) read 0 cores at the 90th percentile, and such a child in its own session outlived the call (`TestConformance/MovedTmp`).
- **An unmarked orphan born between two scans is lost** (design §6, risk 4): macOS has no subreaper, launchd adopts it, and no public interface keeps the parent it was forked from (`proc_pidinfo`'s unique-id flavour is private, and names only the parent, which a double fork has already lost). An Apple binary or a process with a cleared environment, put in its own session by a double fork and `setsid` within a scan, outlives the call (without `setsid` it keeps the command's group, which the call's end stops). Closing it needs a grant from Edo: the Endpoint Security entitlement, or a coalition per call, which `coalition_create` refuses a non-root process (`EPERM`, measured 5 Dec).
- **A call's CLI is a closure root.** The call id is the CLI's handle, so the parent of `lease run -- sh -c …` names the call even when the shell's env is hidden. On Linux it names the command when its `TMPDIR` is moved, and the orphans the CLI adopts.
- **Only a live group leader names its group.** A stamp is dropped once its process exits. Honouring an exited leader's stamp could adopt a stranger after its pid is reused.
- **A scan never prunes a stamp added after its table was read,** so a `Spawn` during a scan keeps its stamp.
- **The arguments cache is keyed by pid, start time, command name and the exec flag,** so a fork read before its exec is read again after it, and a failed read is never cached.
- **Skip by executable path, ancestors included.** A shared daemon a member started carries the lease's `TMPDIR`, so the skip check comes before every rule.
- A process born and orphaned into its own session between two scans, with its env hidden, is missed (risk 4). E1 found none in eve's sandbox.
