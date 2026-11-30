# The macOS platform (unit L3)

`platform/darwin` is §6's platform on macOS, behind the interface and suite in `platform` and `platform/conformance` (`docs/linux.md`). Each step's processes lead their own sessions (`setsid`). Membership comes from stamps, `TMPDIR` read through `KERN_PROCARGS2`, and the closure. Kills go by verified stamp, exits are watched by kqueue, `ListenerOf` reads each process's own sockets, and `Clone` is `clonefile`. Activation comes from a LaunchAgent's socket, with the idle check at activation (`platform.AcceptNow`) and a 1 s floor under the exit. This note lists what L5, L6 and L8 must hold to on the Mac. `docs/design.md` §6 remains the source for every rule.

## Checks

| Check | Command |
|---|---|
| The membership rules, pure (Linux CI runs them too) | `go test ./platform/darwin -run 'Resolve\|Remember'` |
| The shared suite, plus the Mac's own cases: closure without a readable `TMPDIR` (own session, Apple binary, orphan, restarted daemon), a member born during a stop, `INT`, and `ListenerOf` against every listener `lsof` shows | `CGO_ENABLED=0 go test ./platform/darwin` |
| E1 from Go: eve's sandbox spawned by `Spawn`, members checked against a 5 ms lineage watch, a `ps` closure and `lsof` | `LEASE_E1_EVE=<eve>/apps/server CGO_ENABLED=0 go test ./platform/darwin -run E1 -v` |
| P5 under the test label `dev.lease.test.l3`: 3 × 40 calls, a 300-call burst, zero processes after the idle exit, a `SIGKILL`ed daemon's child adopted 3/3. It loads its own agent from `~/.lx/l3d`, then unloads and deletes it | `LEASE_LAUNCHD_TEST=1 CGO_ENABLED=0 go test ./platform/darwin -run Launchd -v` |
| The darwin code vets and compiles on Linux | CI: `GOOS=darwin CGO_ENABLED=0 go vet ./platform/...` |

The backend uses no cgo. libproc and `launch_activate_socket` are called through libSystem trampolines, the way Go's `syscall` and `x/sys/unix` call libSystem, so the build needs no C toolchain. On this Mac, cgo links only against SDK 26.5; P1 hit the same `tapi` error with SDK 27.

## Measured (Mac, macOS 27.0, 12 cores, load 5.4 to 13.4 with other agents running)

| Check | Result |
|---|---|
| E1 from Go, four runs (the last on this branch; three on the same backend before it moved onto the shared interface) | eve `up --pg --api` took 17.3 to 18.5 s. Each run found all 24 live members, with 0 extra and 0 missed: 10 by a readable `TMPDIR`, 14 by stamp or closure. The `ps` closure was equal. `ListenerOf` against `lsof`: 135 to 147 machine ports, 10 of them the lease's, 0 mismatches. After `down --wipe` and `Kill`: 0 members, and SysV ids unchanged (13 segments, 126 sets) |
| Shared suite and Mac cases | All pass. `lsof`: 140 machine ports, 3 of them the lease's, 0 mismatches. A mutation that removes the parent rule fails `TestClosure`: the child in its own session is lost |
| P5 bench, 3 × 40 calls, gaps of 0 to 2.5 s | 120/120 ok; 17, 22 and 27 activations; p50 0.31, 14.9 and 24.0 ms; max 25 to 36 ms; 0 over 100 ms |
| P5 burst, 15 rounds of 20 parallel calls, 0.95 to 1.15 s after a call | 300 calls, 0 failed, max 23 ms, 10 activations |
| Idle exit | 0 daemon processes 1.03 s after the last call, which is the floor |
| Daemon `SIGKILL`, 3/3 | The child (`/bin/sleep`, whose env is unreadable) lived. The next call relaunched the daemon, which adopted the child from its persisted stamps in 31 to 37 ms. `rm` then left 0 processes. The test waits 1.1 s before each kill, because launchd delays the relaunch of a job killed sooner after its launch, by up to 1 s |
| Process table scan, 1,204 processes | warm: 0.65 to 1.1 ms. Cold, the first scan after launch: 5.3 to 7.1 ms with 8 readers, 15 to 16 ms with one |

An activation costs 15 to 36 ms, as in P5. An earlier build scanned the table in `New`, so every activation read it cold, and activations cost 40 to 75 ms. `New` now reads nothing, and only an activation that asks about a process pays the cold scan; an adoption costs 31 to 37 ms. A ready `get` pays one warm scan of about 1 ms, plus `ListenerOf`.

## For L8

- `darwin.New(Config{Root, DropEnv, Skip, IDOf})`, once per daemon. `IDOf` works as on Linux. `New` reads no process.
- `darwin.Listener()` takes the agent's socket. Call `platform.AcceptNow` once at activation. Exit only when idle and at least `darwin.Floor` (1 s) after launch, as the daemon in `launchd_test.go` does.
- `darwin.Agent{Label, Program, Socket, Stderr, Env}.Install(dir)` writes `<dir>/<label>.plist` and bootstraps it into `gui/<uid>`. `lease setup` passes `~/Library/LaunchAgents`. The plist carries P5's settings: `Sockets`, `ThrottleInterval` 1, `AbandonProcessGroup`, `ProcessType Interactive`, and no `KeepAlive`. `Uninstall` boots it out and deletes the plist and the socket.
- Stamps persist in `<root>/stamps.json`, written by rename without fsync. `Spawn` writes the stamp before it returns. If the write fails, `Spawn` kills the process and fails, so a restarted daemon can adopt everything spawned.
- `Watch` gives the exit code or signal of a process this daemon spawned. For an adopted process, macOS gives the status only to the parent, so `Code` is -1. `OOM` is never set on the Mac.
- `Kill` rereads the stamp before each signal. It rescans every 5 ms, so members born during the stop get the signal too. It sends `KILL` once the grace has passed, and fails if a member still lives 5 s later.
- **A call's leftovers cannot be killed through the ten operations.** `Kill` takes a lease key, and `core.StopCall` needs "everything carrying the call's mark". `MemberOf` names a call's processes. A call's command whose shell hides its env is named through the call's CLI, which is its parent (the call id is the CLI's handle, from `<root>/c/<call>/`). L8 must choose how to stop them: an eleventh operation, or a `Kill` that takes a mark. The same gap exists on Linux.

## For L5

- Stop a cluster with `Kill(k, step, "INT", 60*time.Second)`.
- `Clone` is `clonefile` (`cow`) and keeps modes and links. A volume that cannot clone is refused, not copied: lease's root and templates live on the Mac's APFS volume.

## Beyond the design's text

- **No `TMPDIR` to read means the closure applies,** whether the env is unreadable or simply has no `TMPDIR`. A readable `TMPDIR` anywhere outside the root names nothing, and no closure overrides it.
- **A call's CLI is a closure root.** The call id is the CLI's handle, so the parent of `lease run -- sh -c …` names the call even when the shell's env is hidden.
- **A dead leader still names its group.** A stamp is kept while any live process is in the group it led, because a pid stays reserved while its group exists. A Postgres backend whose postmaster died between scans therefore stays a member.
- **Skip by executable path, ancestors included.** A shared daemon a member started carries the lease's `TMPDIR`, so the skip check comes before every rule.
- A process born and orphaned into its own session between two scans, with no readable `TMPDIR`, is missed (risk 4). E1 found none in eve's sandbox.
