# The CLI and daemon (unit L8)

`cmd/lease` is lease's one binary: the agent's eight verbs (§4.1), the daemon, `lease setup`, `lease doctor`, and the internal verbs (`owns`, `api`, `shim`, `exec-wrap`, `state`). `daemon/` is the daemon: one goroutine, the loop, owns the executor (`world`) and the requests' state, the socket serves the CLI and `lease-client/1`, owner sources are its children, and it exits when it supervises nothing. `daemon/machine` runs each effect off the loop on the platform and the kinds and returns its completion, reading no state: one runner per step type (`dir.go`, `proc.go`, `job.go`, `template.go`, `object.go`) starts, stops and deletes it, and `Start`, `Stop` and `Delete` apply the bound, the log tail and the failure mapping (`fail.go`) around them once; a stop hook, a job, a cmd probe and a pg build run through one spawn, wait and bound (`platform.RunToExit`), which KILLs the unit on overrun for a hook and a job and leaves it to the start's failure for a probe, so a converging launcher keeps its leaves, and to the build's INT stop for pg; the processes it supervises report their exits through `machine.Events`, which the daemon posts to the loop. `daemon.New(daemon.Deps)` takes everything it runs on: the root, the machine config, its own binary, the platform, the kinds, the journal and what it replayed, the listener, a clock, the idle exit's floor, a log and the fault points. `cmd/lease/daemon.go` wires one activation to the machine (`config.Root`, the activation socket, the build-tagged platform over `machine.IDs`, `journal.Open`, and `cmd/lease/kinds.go`'s kinds: `pg`, and `container` over the platform's driver), then runs `Serve` until the idle exit. The daemon imports no `kinds/` package and dispatches on the `kind` registry (design §5.1); owner sources, named by the config, are its children. `daemon/plan` makes a get's or a need's frozen plan off the loop: it freezes the caller's recipe, lowers a kind through the registry, resolves programs on the caller's PATH and hashes a job's inputs through their stat cache. `daemon/view` renders a copy of the state for the verbs that only read (`ls`, `why`, `logs`, `owns`, the suite's `state` and `doctor`'s daemon half), off the loop. `wire/` is what crosses the socket, `config/` the machine config, `probe/` readiness: one attempt of a tcp or http probe, and `probe.Until`, the one retry loop. `scripts/l8check` is L8's real-OS suite. `docs/design.md` stays the source of every rule; this note is what L9, E3 and G1 must hold to.

## Checks

| Check | Command |
|---|---|
| The core, journal, executor and simulation, with L8's core changes (`need`, `Busy`, plan env and login, a rebuilt call's re-attach) | `go test ./core/... ./journal/... ./world/... -count=1`, `DST_SEEDS=10000 go test ./dst/`, `go run ./scripts/guards` |
| The CLI's, daemon's, config's and wire's units; the daemon run whole in-process (`daemon/rig_test.go`: `daemon.New` over a temp root, a socket of its own, the real journal and `platform/fake`, driven by wire requests as the CLI sends them): a pg-shaped and an object-shaped lease from `get` to the idle exit; `why`, `owns`, `ls [--all]`, `logs` and `doctor`'s daemon half; a failed stop's line and `rm`'s retry; a call's end killing its recorded process group and sparing one whose leader is not the recorded one, over the fake's processes (the conformance suite kills real groups) | `go test ./cmd/... ./daemon/... ./config/... ./wire/... ./probe/...` (no root, systemd or Postgres) |
| The kill by a call's mark, in the shared platform suite | `go test ./platform/...` (Linux: under the user manager, as CI runs it) |
| The real-OS suite: idle exit, `drop_env`, a shed port, a CLI killed mid-exec, E3's two (a release keeps the lease ready, `rm` deletes a need's child), shadow mode, the daemon `SIGKILL`ed at every fault point, Daedalus's quiet check, the ready `get` bench; eve and gtm with their checkouts | `go run ./scripts/l8check` (`-legs …`, `-eve DIR`, `-gtm DIR`; on Linux as a user service) |
| A machine's state, read-only | `lease doctor [--strays]` |

`l8check` builds `lease` and `lease-t3` into `~/.lx/l8c-bin`, installs them under the root `~/.lx/l8c` and the label `dev.lease.test.l8c` (Linux: units `leasel8c.socket`, scopes under `leasel8c.slice`), and removes all of it at the end. Every helper it starts carries the run's token, so it finds and stops only its own processes.

## Install

```
go build -o ~/.local/bin/lease ./cmd/lease
go build -o ~/.local/bin/lease-t3 ./cmd/lease-t3
lease setup                 # the activation, ~/.lease/config.toml, lease-t3 in shadow mode
lease setup pg 17           # Homebrew or PGDG PostgreSQL 17 with pgvector, named in [pg.bin]
lease setup container       # Mac: Apple container and its kernel; Linux: checks dockerd
lease doctor
```

`lease setup` installs the LaunchAgent `dev.lease` (Mac) or `lease.socket` and `lease.service` (Linux) with P5's settings, writes the machine config if it is missing, and, when `lease-t3` sits beside the binary, runs `lease-t3 install --config` and adds it to `[owner] sources`. `LEASE_ROOT` and `--label` make a test install beside the real one.

`lease doctor --strays` lists a container as a stray when it has no `lease.mark` label, or when its mark names a lease the daemon no longer holds (edoski/lease#13), each with `next: container rm -f <name>` (`docker rm -f` on Linux).

## Measured

On this Mac (macOS 27.0, 12 cores, Homebrew 17.11, eve at `origin/dev` 9d1a564, gtm at `origin/main` b8d299e), `l8check` at the PR head:

| Leg | Result |
|---|---|
| The ready `get` of eve's sandbox, whole CLI processes, 3 × 300 | p50 4.98 to 5.05 ms, p99 5.73 to 6.83 ms, max 6.97 ms, load 4.5 to 5.1 of 12. Before the start-cost fix, at load 9.2 to 9.7: p50 8.3 to 8.7 ms, p99 13.9 to 17.2 ms. Riskiest assumption, run first |
| eve's recipe in a scratch checkout | ready in 8.3 to 9.2 s warm (19.9 s on its first start); shed, then resumed in 5.0 to 5.5 s on the same ports; its server killed: the next `get` exits 5, the one after runs eve's stop hook, then `up`, and is ready in 15.8 to 16.6 s, with a sentinel in eve's home kept (3/3) |
| gtm's recipe | fails in gtm's own `netstat` check on the Mac (For G1) |
| The daemon `SIGKILL`ed at every fault point | the scenario passes 148 points (34 appends before the write, 34 after it, 32 inputs, 24 effect starts, 24 completions), with a `lease run` and an `exec` holding a lease while a launcher lease is got, shed, resumed and removed; killed at each point in turn: every CLI succeeded, each command started once and ran to its end, the held server kept its pid, nothing was left (148/148) |
| A CLI killed mid-exec | its command and the command's background `sleep` gone 68 to 150 ms after the kill |
| A shed port | refused 20/20, slowest 0.23 ms |
| `[spawn] drop_env` | `T3CODE_THREAD_ID` and a second listed variable absent from a step's, an exec's and a client spawn's environment, the recipe's own env present |
| Shadow mode | `lease-t3` answered `ended` ("deleted thread") for the lease's owner; the lease stayed ready |
| Daedalus's quiet check | a 4-minute `lease run --quiet` whose tree ran a `lease get`, a nested `lease run`, headless Chrome and ffmpeg took 4m0s; a plain `lease run` started as it ended; a command outside lease ran in 21 ms |
| Zero processes with nothing leased | the daemon exits 1 s after its last work; no process of the install is left |
| Activation | 25 to 70 ms to recover at each start; a lease `get` relaunching after an idle exit pays it once |

On the OVH box (Ubuntu, kernel 7.0, 24 cores, PGDG PostgreSQL 17 and 18.7 with pgvector 0.8.7, eve at `origin/dev`), `l8check` at e876b1f under `systemd-run --user`, 1 Dec 2026, run while E2's harness lock was held so nothing else benched:

- The platform suite, the kill by a call's mark included: passed, nothing skipped.
- idle, dropenv, shedport (refused 20/20, slowest 0.09 ms), execkill (cleared in 96 ms), shadow (`ended` for a settled thread on the box): passed.
- The daemon `SIGKILL`ed at every fault point: 148/148.
- Daedalus's quiet check: 4m0s, passed.
- eve's recipe: first start 23.1 s, resumed in 6.3 s on the same ports, recovered in 12.4 s with its data.
- The ready `get` of eve's sandbox, 3 × 300: p50 4.68 / 4.74 / 4.70 ms, p99 6.24 / 5.76 / 6.40 ms, at load 1.3 to 1.7 of 24. The full run's bench found no recipe, because it ran before the eve leg copied it; the bench leg now copies it itself, and these numbers are from the leg run alone.
- gtm's recipe: moved to G1's check (decided 1 Dec). Today's gtm finds PostgreSQL 18 only through `--pg-bin`, its recorded cluster, Homebrew's path or `initdb` on `PATH`, not PGDG's `/usr/lib/postgresql/18/bin`; with that on `PATH` it fails with "no job output api_url", since the recipe exports `API` and `WEB` while a plain `sandbox up` starts only the server. Both are in the code G1 deletes, and G1's check runs gtm under `lease` on both machines, as it does on the Mac, where `netstat` stops it.

## For L9

The Mac's install, the window's checker (`scripts/shadowcheck`), the acting switch's exact lines and the OVH install steps are in `docs/l9.md`.

- **Client spawns' env in the journal.** The journal records each client `spawn` whole, its `env` included, credentials and all (a 0600 file, same user). No crash-respawn needs it: a restarted daemon never respawns an added proc (`Recover` marks a dead one down, and the launcher's rerun spawns it again with the env it sends then). Its one reader after a restart is the proc's own `stop` hook, which runs with the spawn's env (gtm's server hook, `sandbox-cli stop`, does). Proposal: journal the proc without its `env` and keep that in memory only; a stop after a daemon restart runs the hook with the plan's env, and a client whose hook needs more passes it in the hook's argv. Before it lands, G1's check that gtm's stop works from the plan's env alone.
- **Shadow mode.** `lease-t3` runs as the daemon's child and answers every batch. A source whose scheme `[owner] acting` does not list is in shadow mode: its answers go to `<root>/shadow.jsonl`, one line per owner per batch (`at`, `batch`, `owner`, `phase`, `fresh`, `why`, and `leases`, the leases it owns and, as `held:<id>`, holds), and the core reads those owners as unknown. L9's shadow window reads that file: zero `ended` for an open thread, and every settled thread's leases named under an `ended` answer. Grades act once `[owner] acting = ["t3"]`; that is L9's one-line switch.
- Batches go out on every CLI connection (`ls`, `why` and `logs` included), every `changed` hint and every lease transition, off the command path, and the idle exit waits for a batch in flight. No timer asks anything. A source that died starts again when a batch or an `ancestors` lookup next needs it, and the daemon keeps only the answers for owners the batch asked, in shadow mode too.
- `lease owns <pid…>` prints `<pid> <lease-id> <owner>` per leased pid, a call's lease naming its call's owner, and nothing on any failure, as the kill guard expects.
- With nothing leased the daemon exits; shed leases need no daemon and their owners are asked at the next activation.

## For E3 (eve's `lease` adapter)

- `lease-client/1` is `lease api <method> '<json>'` from a member (a body that is no JSON is refused, `refused: bad params`), or JSON lines on `~/.lease/d.sock` (`{"id":1,"op":"api","method":"…","body":{…}}`). The caller is whichever lease its peer pid is a member of.
  - `hello` → `{protocol, lease, step, dir, dirs:{name:path}, methods, added:{name:{kind, state, port|pid|lease}}}`.
  - `port {name}` → `{port}`; `spawn {name, argv, cwd, env:{}, ready, ready_within, stop, stop_within, stop_signal}` → `{pid}` once ready, `argv[0]` absolute, `stop_signal` one of `TERM` (the default), `INT`, `QUIT`, `HUP` as in a recipe and anything else refused, `ready` as a recipe's (`tcp:<port name or number>`, `http:<port>/<path>` ready on a 2xx or 3xx, `cmd:<argv>`); `need {name, kind, params}` (or `recipe` with string params) → `{exports}` once the child lease is ready; `release {name}` → `{}`.
  - A `need`'s child is `<lease>.<name>`, held by the lease. Its `release`, and the lease's delete, delete the child when nothing else holds it: an explicit removal, like `rm`, outside I5's two reads. A recipe's `needs` child goes with its parent's delete the same way.
  - A `release` of a running proc leaves the lease's state as it was, whichever of the proc's exit and its stop's answer reaches the daemon first.
- Every step and every exec's command gets the caller's `PATH` and its `HOME`, `USER`, `LOGNAME`, `SHELL`, `LANG`, `LC_ALL` and `TZ` as they were at `get`, frozen in the plan, then the recipe's `env`, then `TMPDIR`. Postgres refuses to start without a locale, and launchd gives the daemon none (measured: "postmaster became multithreaded during startup").
- `lease exec` runs in the lease's unit with the recipe's `env` (eve's `XDG_STATE_HOME`), its exports and the CLI's stdio; the command's exit code comes back through `lease exec-wrap`, which records it in the exec step's folder, so a daemon restart mid-exec loses neither the command nor its code. A command that cannot start prints `lease: toolchain: <why>; next: install it, or fix PATH` and exits 127.
- A failed listener check of a ready lease (I8) marks its launchers down: the `get` answers `foreign` (exit 5), and the next `get` reruns the launcher, its stop hook first when `converges = false`. This is how a launcher's dead service is noticed, since no exit names a process the launcher's own code started. With E3 eve's services are client `spawn`s, each watched.

## For G1 (gtm)

- **macOS 27 hides the socket table from Go's descendants.** Every process descending from a Go-built binary sees `netstat -an` print nothing and `netstat -s` count zero packets; node, Python, the shell and a plain LaunchAgent see the whole table, and `lsof` and libproc work for all of them (measured on this Mac; neither a fresh session, nor the environment, nor the file limit, nor posix_spawn with responsibility disclaimed changes it). gtm's `host.ts` lists listeners with `netstat -anv -p tcp` on macOS and refuses to start without its PID column, so gtm's sandbox cannot start under lease on the Mac. G1 deletes that discovery; on Linux gtm uses `lsof`.
- `recipes/gtm.lease.toml` is gtm's `lease.toml` verbatim, from amoreg-gtm#679 at `fcb0ae0`. Its up takes every port, process and cluster through `lease-client/1`, so it sets no `XDG_STATE_HOME` and has no launcher `stop`.
- The seed template is a `need` with a pg `template`; its `inputs` are hashed through the daemon's stat cache.

## For the OVH leg

From a checkout of this branch on the box, as `edo`, with lingering on and nothing of the suite's left (`~/.lx/l8c` absent; it touches only its own root, units `leasel8c*` and processes carrying its token, so the box's own stacks and a real `~/.lease` stay untouched):

1. Scratch checkouts beside it: `git clone --shared` of amoreg-eve at `origin/dev` with `pnpm install --frozen-lockfile` in `apps/server`, and of amoreg-gtm at `origin/main` with `pnpm install --frozen-lockfile` at its root. eve and gtm need PGDG PostgreSQL 17 and 18 with pgvector (`lease setup pg 17`, `lease setup pg 18`, or the packages already there).
2. The platform suite with the kill by a call's mark: `systemd-run --user --pipe --wait -p WorkingDirectory=$PWD -E PATH=$PATH -E HOME=$HOME -E LEASE_REQUIRE_SYSTEMD=1 go test ./platform/... -count=1`.
3. The whole suite, once: `go build -o /tmp/l8check ./scripts/l8check && systemd-run --user --pipe --wait -p WorkingDirectory=$PWD -E PATH=$PATH -E HOME=$HOME -E GOCACHE=$(go env GOCACHE) -E GOMODCACHE=$(go env GOMODCACHE) /tmp/l8check -legs idle,dropenv,shedport,execkill,shadow,faults,quiet,bench,eve,gtm -eve <eve checkout> -gtm <gtm checkout> -shadow-owner t3:thread/<a settled or deleted thread on the box>`. It must print `PASSED`; the bench leg must show p50 ≤ 10 ms and p99 ≤ 20 ms for eve's sandbox, and the eve and gtm legs start, shed and resume.
4. Record in this file: the bench's three runs with the box's load, the fault leg's point count, eve's and gtm's start, resume and recovery times.

## Beyond the design's text

- **The binary links neither `net/http` nor sqlite.** `net/http` brings `crypto/x509`, which makes macOS load CoreFoundation and Security at every start, and `lease-t3`'s sqlite adds its own: `lease help` took 6.5 ms p50 against Go's 3.5 ms. Readiness probes send their GET through `probe`, whose `Until` is the one retry loop for a proc's, a job's and a container's probe, and `lease setup` runs `lease-t3 install`. A ready `get` went from 8.3 to 5.8 ms p50.
- **A first claim skips a band port something else listens on.** The core takes the lowest unclaimed port; the daemon probes the next candidates by a loopback connect before any request that may claim, and after a restart, and reports the busy ones (`core.Busy`). Two installs on one machine (the suite beside `~/.lease`) otherwise hand out the same port.
- **A call's command runs in its own process group**, recorded with its leader's start time in `<call>/.pgid`, and an exec's wrap leads its session. At the call's end the daemon stops what carries the call's mark, then the group, while it is still the recorded one: on macOS a leftover whose environment is hidden (an Apple binary) and whose shell exited carries no readable mark but keeps its group. On a terminal the command keeps the caller's group, so reading the terminal never stops it.
- **A JSON job's stdout is a file** in the lease folder, read at the job's exit. A pipe would pass to the launcher's leaves, and with the daemon gone their next write to it would kill them.
- **The CLI re-attaches** after the daemon drops its connection: it dials again (activation relaunches the daemon) and resends its request, an open first. A retried `rm` that the first send already ran answers `REMOVED`.
- **A call rebuilt from its mark** (its record lost with the daemon before the first write) takes up its owner and exec when its CLI re-attaches. The fault leg found an exec that otherwise never ran.
- **`--max` and readiness bounds are the only clocks**, besides the Mac's 1 s floor and heavy work's sampler. A probe retries with backoff inside `ready_within`; nothing polls a lease.
- **Heavy work** (design §4.4). `lease run --heavy [--work NAME]` sends `heavy` and `work` on its open; without `--work` the CLI names the work by the command's program, as `PATH` finds it, and its first argument. The daemon gives the call the demand `<root>/work.json` holds for that work, else the machine's every core. While a heavy call runs or waits, the sampler (`daemon/heavy.go`) reads `Platform.CPU` and one `CallCPU` over every running heavy call's tree once a second, off the loop, and delivers a `core.Capacity`; it stops when no heavy call is left, so it holds no busy token. At a heavy call's end the 90th percentile of its per-second use is written to `work.json` (a `.tmp`, then a rename). One sample costs 3 to 8 ms on this Mac over a call of 20 processes (`go test ./platform/darwin -bench Sample`; about 1,600 of this user's processes, load 15 on 12 cores): `CPU` 3 µs, `CallCPU` the rest, its process-table scan dominating. A `--heavy` call running `/bin/sh`, a Go busy loop and `/usr/bin/yes` had all three found as its members (the Apple binary by the closure) and learned their use (measured 3 Dec, a scratch run on a temp root).
- **A client need's lowering runs on the lease's client queue**, so a launcher waiting on its own `need` is not queued behind itself.
- **A restart whose kill of the step's leftovers fails starts nothing.** The get answers `lease: stop-failed: <id>: <step> <cause>; next: lease rm <id>` (exit 4) rather than run a second copy beside them.
- **A stop or delete that fails answers at once.** `lease stop` and `lease rm` wait for the shed or the delete; when a kill fails (a signal refused, processes that survive `KILL`, a stop hook's leftovers, the lease folder's removal) they answer `lease: stop-failed: <id>: <step> <cause>; next: lease rm <id>` (exit 4) instead of waiting for `--max`, and `lease ls` and `lease why` print the same line under the lease. A call whose stop fails ends anyway; its CLI prints `WARN=stop-failed: call <id>: <cause>; the next lease call retries`. The machine returns every such error to the core (`daemon/machine`), a container the engine did not stop or destroy included, and keeps the folder and `plan.json` when the lease-wide kill or the destroy of the lease's containers fails.
- **A failure is one `core.Refusal`** (design §4.2): the core's replies, the daemon's own refusals, the kinds' lowering and the CLI's argument checks all build one, the wire carries its fields, and `core.Refusal.Line` is the only place a failure's line is formatted: `printRefusal` in `cmd/lease` prints it, and `lease-t3`'s kill guard denies with it. Nothing reads a line back to learn its class. `go test ./daemon -run TestLines` runs the real CLI against the request handlers over a scripted machine and compares every error and warning line, with its exit code, to `daemon/testdata/lines.golden` (`-update` rewrites it). `run` and `exec` exit 125 for any refusal but `waiting` (3), the daemon's own included, since their other codes are the command's.
- **Fault points** (test only): with `LEASE_FAULT_CTL`, `cmd/lease` passes the daemon a fault hook (`Deps.Fault`, `cmd/lease/faults.go`), and the daemon numbers each journal append, effect start, completion and delivered input, and `SIGKILL`s itself at the one the control file names.

## Not built here

`pid:` owners (unknown, so they never end); I8 matches a listener by port, not address (a `[::1]` listener passes for a `127.0.0.1` URL); the port move with `WARN` when a foreign process took a shed lease's port (E3); I8 for a container's own address after the Mac's fallback (`CheckListeners` carries loopback ports only); `lease.slice`'s `memory.current` in `lease ls --all`; re-dialling systemd after a user-manager re-exec (L4's note); a rebuilt call's `--ports` claims. Daedalus's check runs a get, a nested run, Chrome and ffmpeg in the quiet tree, not `academy up`. `lease doctor`'s Linux checks have compiled, not run. From G1 (1 Dec), not built: a spawn's relative `cwd` was seen resolving against the lease folder rather than the checkout (inferred from G1's run; pass an absolute `cwd` until it is traced); `lease why` on a child lease's name answers "not leased" (it takes the id); steps get no `LEASE_ROOT`, so only a test install under another root needs its recipe to set it.
