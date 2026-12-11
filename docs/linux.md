# The Linux platform (unit L4)

`platform` holds §6's interface and the code both backends share: the membership rules (`Resolver`, over what a backend reads of each process), the kill loop (`Kill`), a call's kill targets (`CallTargets`), `CheckStep`, the signal table and `ExitOf`, `StepEnv` (TMPDIR set to the mark, and machine config's `[spawn] drop_env` removed; `lease-t3`'s installer puts `T3CODE_THREAD_ID` there), `Leftovers` and the idle check at activation (`AcceptNow`). Their tests have no build tag, so CI runs them on Linux too (`go test ./platform`). `platform/conformance` is the suite both backends pass. `platform/linux` is the backend for a systemd user manager: each step runs in `<prefix>-<key>-<step>.scope` inside `<prefix>-<key>.slice`, which is a child of `<prefix>.slice` because of the dash in its name. The prefix is `lease`; tests use `leasetest<pid>`, and `scripts/l5check` uses `leasel5`. This note lists what the daemon (L8) and the kinds (L5, L6) must hold to. `docs/design.md` §6 remains the source for every rule.

## Checks

| Check | Command |
|---|---|
| Conformance: marks, a step name a mark cannot carry refused, membership (closure, carriers, calls, skip), a non-dumpable process a member by the closure (rule 4), a call's child with its `TMPDIR` moved and its own session a member, its CPU counted and stopped with the call, verified kill, a member born during the grace stopped by its signal, `KillCall` with a recorded process group and a stale one spared, exit watch (one exit, the channel left open), pid reuse, `ListenerOf` against `ss` with 0 mismatches, also over every process, `Clone`; scope and slice naming; slice stop at delete; a stamp before a scope; `Peer` | `go test ./platform/...` (skipped without a user manager; `LEASE_REQUIRE_SYSTEMD=1` fails instead). CI runs it as a user service under lingering |
| T3's kills: a step spawned from inside an agent's scope in T3's agents slice, and one spawned from inside T3's own service, outlive the scope's stop, the slice's stop and the service's `KillMode=mixed` restart | `go test ./platform/linux -run TestT3KillsMissAStep` (in CI's platform step) |
| One membership scan of the machine | `go test ./platform/linux/ -run X -bench Members` |

## Measured on OVH (30 Nov 2026, two full runs, load 0.9–1.9 of 24, 19–25 GB free)

These came from `scripts/l4check`, a toy daemon since deleted. Socket activation, the idle exit and a `SIGKILL`ed daemon's adoption of its steps now run through the real daemon in `scripts/l8check` (legs `idle` and `faults`); T3's kills run in `TestT3KillsMissAStep`.

| What | Result |
|---|---|
| `ListenerOf`, 31 eve-shaped members (10 listeners × 7 sockets, 21 sleepers), 131 machine TCP rows, 3 × 1,000 calls | p50 0.359–0.380 ms, p99 0.64–0.71 ms, max 0.89 ms, 0 wrong answers in 6,000 |
| 100 back-to-back calls, each a fresh activation (100 daemons) | 0 failed, p50 8.6–8.9 ms, max 17.2–23.6 ms, socket active |
| 300 calls in 15 bursts of 20, fired at the idle exit (17 activations) | 0 failed, p50 8.5–21.7 ms, max 32.2–35.6 ms, socket active |
| T3's kills (the agent's scope stopped, the agents slice stopped, a `KillMode=mixed` service restarted), 3 rounds | step and daemon alive 3/3; the next `get` reused the step in 0.12–0.16 ms; after a daemon `SIGKILL` the service read `failed`, the step lived, and the next call reactivated in 17.7–25.2 ms and adopted it; `rm` left no step, no `leasel4-<key>.slice` and no daemon, 3/3 |
| `Members`, one scan of all 409 processes | 6.2 ms |
| Conformance suite | green in an agent scope (15/15 before review, 3/3 after) and as a user service |

The ListenerOf p50 is half of P1's 0.74–0.81 ms because the check stops at the first member that holds the port, where P1's tool read every member.

## For the daemon (L8)

- `linux.New(Config)` needs the daemon to run under the user manager (`lease.service`). It reads the manager's cgroup from its own, and it talks to the manager over `$XDG_RUNTIME_DIR/systemd/private`, as `systemctl --user` does. `IDOf` maps a key to its lease id. Fill it from the state, then from `plan.json`, so that `MemberOf` and `Leftovers` see a lease whose records are lost. A key with neither is a stray: the platform touches nothing of it, and the daemon removes its folder only when it holds no file and nothing live carries its mark.
- The lease binary must dispatch `lease shim` to `linux.Shim()` before anything else (`Config.Shim` defaults to `os.Executable()`).
- `linux.Listener()` takes the activation socket. Call `platform.AcceptNow` once at activation, and exit if nothing is pending and nothing is supervised.
- `linux.Units{Name, Socket, Exec}` writes `lease.socket` with `TriggerLimitIntervalSec=0` and `lease.service` with `StartLimitIntervalSec=0`. `lease.slice`'s `CPUWeight` (`[linux] slice_weight`, which `config.Load` takes only in systemd's 1 to 10000) is not written yet.
- The reconcile scan's platform part is `platform.Leftovers(p, dirs.Folders())`.
- `Peer` reads a client by `SO_PEERPIDFD`, which needs Linux 6.5 (OVH runs 7.0); on an older kernel it fails with that reason.
- `Kill(key, "", …)` stops the lease's slice, so only the delete may call it. A shed kills step by step and leaves the empty slice active, which costs nothing. The parent `lease.slice` stays active for good.
- `CPU` reads `/proc/stat`'s `cpu` line (idle is `idle` and `iowait`) and counts its `cpuN` lines; `CallUse` scans once, then reads each member of the calls' `/proc/<pid>/stat` `utime`, `stime`, `cutime`, `cstime` and `rss` (times the page size), checked against its start time. Inferred until CI: compiled and its parsing unit-tested, not run on Linux.
- `Watch` reports one exit and never closes its channel. It reports the real exit code of a process this daemon spawned, even when the Watch comes after the exit; one a signal killed reads 128 + the signal's number, with its name, as on macOS and in a shell. A process adopted after a restart reports code -1, because only a parent can read an exit status. OOM is read from the scope's `memory.events` (`oom_kill`, which counts machine-wide OOM kills too).

## For the kinds (L5, L6)

- `Clone` reflinks each file where the filesystem can (`FICLONE`) and copies it otherwise. On OVH's ext4 it reports `copy`. It refuses an existing destination and a source that is itself a link, never follows a link, sets folder modes last (so read-only folders clone), and removes a half-made clone.
- A Postgres step is one `Spawn`. Its `INT` stop is `Kill(key, step, "INT", grace)`, which then runs `cgroup.kill` on the scope.

## Beyond the design's text

- **Scopes are `Delegate=yes`.** systemd refuses `AttachProcessesToUnit` on a scope that is not delegated, and a second process in a running step needs that call: a launcher rerun over its leftovers, or an `exec` beside it. With delegation, a spawn into an existing scope attaches instead of failing on `UnitExists`.
- **Step names are escaped in unit names**, as `systemd-escape` does: every byte outside `[A-Za-z0-9:_.]` becomes `\xNN`. So `exec-123@456` is `lease-<key>-exec\x2d123\x40456.scope`. Without the escape, `@` would read as a template and `-` as nesting.
- **Start times count since boot** (`/proc/<pid>/stat` field 22, at 10 ms resolution). `btime` moves with clock adjustments, which would break `Same` across daemon restarts.
- **`cgroup.kill` runs only when every process in the cgroup is a member.** A `[members] skip` daemon that a member started in its scope is killed by verified `SIGKILL` per member instead, never by the cgroup. A delete leaves the slice running while such a daemon still lives in it.
- **One resolver applies the four rules** for `Members`, `Kill`, `KillCall` and `MemberOf`, the one darwin runs (`platform.Resolver`), reading each process once per scan and only when a rule needs it, so `MemberOf` reads a process and its ancestors, never all of `/proc`. The stamp comes before the scope, as the design orders them. Only the spawn's and the closure's (rule 4) stamps are remembered until the process exits. A TMPDIR under the root or a scope is read again each time, so a process that execs with another call's or step's TMPDIR moves with it, unless the closure stamped it first, between its fork and its exec. A process whose readable TMPDIR names no mark (outside the root, unset, or a folder under it that is no lease's or call's) goes to the closure, as on the Mac (`TestConformance/MovedTmp`).
- **A `lease run` CLI is the reaper of its command's orphans** (`PR_SET_CHILD_SUBREAPER`, `linux.Subreap`, set just before the command starts). What the command detaches by a double fork or `setsid` is reparented to the CLI instead of init or the user manager, so the closure's first link, a parent that is an open call's CLI, names it however it detaches and whatever environment it has, and the call's end stops it. While its command runs, the CLI waits for it by `wait4(-1)` (`linux.WaitReaping`), reaping each adopted orphan that exits; what the call's end stops after that stays a zombie until the CLI exits a moment later. An adopted process sees the CLI as its parent, so one that polls `getppid() == 1` to learn that its parent died waits for the call's end instead. A failed `prctl` warns and leaves the old behaviour. Tests: `go test ./platform/linux -run TestSubreap`, `go test ./cmd/lease -run TestRunChildAdoptsOrphans`.
- **A step name holds no `/`, and is not `.` or `..`** (`platform.CheckStep`): `MarkOfTmp` would read its TMPDIR back as another step.
- **The closure skips other users' processes** (real and saved uid both foreign, such as a `sudo` child). lease could not signal them, and counting them would make every delete fail.
- **A restart that lands while systemd still holds the emptied scope** retries `StartTransientUnit` for up to 5 s. 40 back-to-back kill-and-spawn restarts on OVH never hit that window, so the retry is a guard, not a measured fix.
- **A call that fails on its connection to the manager, not on the manager's answer, dials again and runs once more** (`manager.call`). A re-exec of the user manager (`SIGRTMIN+25`, which a systemd upgrade sends) closes every connection on its private socket, before a call or during one, on the write side or the read side. Without the redial, every later start and stop failed with `dbus: connection closed by user` until the daemon restarted: on OVH on 9 Dec 2026 an upgrade at 06:41 left two leases deleting, and 383 calls refused, for three hours. A manager's answer (`UnitExists`, `NoSuchUnit`) is never repeated. A dial that finds no manager yet fails that one call, and the next dials again; CI's re-exec step logs how long that lasts. Each method lease calls is safe to repeat. `Close` ends the redials. Tests: `go test ./platform/linux -run TestManagerOutlives` (a closed connection; one a relay cuts mid-call; the real re-exec only with `LEASE_TEST_REEXEC=1`, which CI's last real-OS step sets).
- **A just-forked process carries its parent's environment until it execs**, so `MemberOf` can call it no member for that instant. A rule-1 stamp or the scope covers anything lease spawns, so this affects only TMPDIR carriers started from outside.

- **OOM priority** (design §6). `linux.Config.OOMScoreAdj`, from `[memory] oom_score_adj` (1000 by default), is written to the shim's `/proc/<pid>/oom_score_adj` while it waits on its pipe, before the scope and the exec, by `RaiseOOMScore`, which raises and never lowers. `lease run` raises its own CLI the same way just before it starts the command (`cmd/lease/oom_linux.go`). The value is absolute: agents run at 800 (T3 sets it on `claude`), and work started from T3's server or over ssh on OVH at -900, from their protection drop-ins; either way the run reads 1000. Tests: `go test ./platform/linux -run 'RaiseOOMScore|SpawnRaisesTheOOMScore'` and `scripts/l8check`'s `memory` leg, which reads 1000 from a run's command, a leased server and an exec's command, in CI's real-OS job.
- **Memory** is `MemAvailable` from `/proc/meminfo` (`Platform.Memory`), swap not counted.

### For an install on OVH (4 Dec)

As `edo`, reinstall from a checkout at the merged `origin/main` as `docs/l9.md` ("Reinstalling from `origin/main`", OVH) says: build both binaries beside the live ones, move them over, `systemctl --user stop lease.service` (a daemon restart touches no lease or call, I13; the socket starts the new one at the next call), `lease doctor`. Then check:

1. `lease ls --all | grep '^memory:'` prints `memory: <MemAvailable> available, floor 3.1 GiB` (10% of 31 GiB), its first number within a few hundred MiB of `grep MemAvailable /proc/meminfo`.
2. `cat /proc/self/oom_score_adj` in an agent's shell prints 800 (T3's server and ssh sessions read -900); `lease run -- cat /proc/self/oom_score_adj` prints 1000.
3. The suite's `memory` leg, on its own root and units (nothing of `~/.lease` is touched): `go build -o /tmp/l8check ./scripts/l8check && systemd-run --user --pipe --wait -p WorkingDirectory=$PWD -E PATH=$PATH -E HOME=$HOME -E GOCACHE=$(go env GOCACHE) -E GOMODCACHE=$(go env GOMODCACHE) /tmp/l8check -legs idle,memory` prints `PASSED`: a run's command, a leased server and an exec's command at 1000, the suite's own inherited score beside them, and a `1T` floor holding a new run with `lease: waiting: memory: … floor 1024.0 GiB …`.
4. `systemctl status systemd-oomd` is active and `oomctl` lists `lease.slice`: the floor and oomd sit side by side, neither replacing the other.

## Not built here

The manager's D-Bus calls carry no timeout.
`lease.slice`'s `CPUWeight`, and its `memory.current` and `memory.events` in `lease ls --all` (L8). The genuine T3 restart on OVH (L9). `sock_diag` has not been measured at thousands of rows on OVH (P1's VM: flat up to 12,389).
