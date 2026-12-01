# The CLI and daemon (unit L8)

`cmd/lease` is lease's one binary: the agent's eight verbs (§4.1), the daemon, `lease setup`, `lease doctor`, and the internal verbs (`owns`, `api`, `shim`, `exec-wrap`, `state`). `daemon/` is the daemon: one goroutine owns the executor (`world`), every effect runs on the platform and the kinds, the socket serves the CLI and `lease-client/1`, owner sources are its children, and it exits when it supervises nothing. `wire/` is what crosses the socket, `config/` the machine config, `probe/` the readiness hooks' one HTTP request. `scripts/l8check` is L8's real-OS suite. `docs/design.md` stays the source of every rule; this note is what L9, E3 and G1 must hold to.

## Checks

| Check | Command |
|---|---|
| The core, journal, executor and simulation, with L8's core changes (`need`, `Busy`, plan env and login, a rebuilt call's re-attach) | `go test ./core/... ./journal/... ./world/... -count=1`, `DST_SEEDS=10000 go test ./dst/`, `go run ./scripts/guards` |
| The CLI's, daemon's, config's and wire's units | `go test ./cmd/... ./daemon/... ./config/... ./wire/... ./probe/...` |
| The kill by a call's mark, in the shared platform suite | `go test ./platform/...` (Linux: under the user manager, as CI runs it) |
| The real-OS suite: idle exit, `drop_env`, a shed port, a CLI killed mid-exec, shadow mode, the daemon `SIGKILL`ed at every fault point, Daedalus's quiet check, the ready `get` bench; eve and gtm with their checkouts | `go run ./scripts/l8check` (`-legs …`, `-eve DIR`, `-gtm DIR`; on Linux as a user service) |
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

## Measured

TODO

## For L9

- **Shadow mode.** `lease-t3` runs as the daemon's child and answers every batch. A source whose scheme `[owner] acting` does not list is in shadow mode: its answers go to `<root>/shadow.jsonl`, one line per owner per batch (`at`, `batch`, `owner`, `phase`, `fresh`, `why`, and `leases`, the leases it owns and, as `held:<id>`, holds), and the core reads those owners as unknown. L9's shadow window reads that file: zero `ended` for an open thread, and every settled thread's leases named under an `ended` answer. Grades act once `[owner] acting = ["t3"]`; that is L9's one-line switch.
- Batches go out on every CLI connection, every `changed` hint and every lease transition, off the command path. No timer asks anything.
- `lease owns <pid…>` prints `<pid> <lease-id> <owner>` per leased pid, a call's lease naming its call's owner, and nothing on any failure, as the kill guard expects.
- With nothing leased the daemon exits; shed leases need no daemon and their owners are asked at the next activation.

## For E3 (eve's `lease` adapter)

- `lease-client/1` is `lease api <method> '<json>'` from a member, or JSON lines on `~/.lease/d.sock` (`{"id":1,"op":"api","method":"…","body":{…}}`). The caller is whichever lease its peer pid is a member of.
  - `hello` → `{protocol, lease, step, dir, dirs:{name:path}, methods, added:{name:{kind, state, port|pid|lease}}}`.
  - `port {name}` → `{port}`; `spawn {name, argv, cwd, env:{}, ready, ready_within, stop, stop_within, stop_signal}` → `{pid}` once ready, `argv[0]` absolute, `ready` as a recipe's (`tcp:<port name or number>`, `http:<port>/<path>`, `cmd:<argv>`); `need {name, kind, params}` (or `recipe` with string params) → `{exports}` once the child lease is ready; `release {name}` → `{}`.
  - A `need`'s child is `<lease>.<name>`, held by the lease. Its `release`, and the lease's delete, delete the child when nothing else holds it: an explicit removal, like `rm`, outside I5's two reads.
- Every step and every exec's command gets the caller's `PATH` and its `HOME`, `USER`, `LOGNAME`, `SHELL`, `LANG`, `LC_ALL` and `TZ` as they were at `get`, frozen in the plan, then the recipe's `env`, then `TMPDIR`. Postgres refuses to start without a locale, and launchd gives the daemon none (measured: "postmaster became multithreaded during startup").
- `lease exec` runs in the lease's unit with the recipe's `env` (eve's `XDG_STATE_HOME`), its exports and the CLI's stdio; the command's exit code comes back through `lease exec-wrap`, which records it in the exec step's folder, so a daemon restart mid-exec loses neither the command nor its code.
- A failed listener check of a ready lease (I8) marks its launchers down: the `get` answers `foreign` (exit 5), and the next `get` reruns the launcher, its stop hook first when `converges = false`. This is how a launcher's dead service is noticed, since no exit names a process the launcher's own code started. With E3 eve's services are client `spawn`s, each watched.

## For G1 (gtm)

- **macOS 27 hides the socket table from Go's descendants.** Every process descending from a Go-built binary sees `netstat -an` print nothing and `netstat -s` count zero packets; node, Python, the shell and a plain LaunchAgent see the whole table, and `lsof` and libproc work for all of them (measured on this Mac; neither a fresh session, nor the environment, nor the file limit, nor posix_spawn with responsibility disclaimed changes it). gtm's `host.ts` lists listeners with `netstat -anv -p tcp` on macOS and refuses to start without its PID column, so gtm's sandbox cannot start under lease on the Mac. G1 deletes that discovery; on Linux gtm uses `lsof`.
- `recipes/gtm.lease.toml` drops `--no-open`: today's gtm refuses it without `--dev` (`launch.ts`). `workos` has not run.
- The seed template is a `need` with a pg `template`; its `inputs` are hashed through the daemon's stat cache.

## For the OVH leg

TODO

## Beyond the design's text

- **The binary links neither `net/http` nor sqlite.** `net/http` brings `crypto/x509`, which makes macOS load CoreFoundation and Security at every start, and `lease-t3`'s sqlite adds its own: `lease help` took 6.5 ms p50 against Go's 3.5 ms. Readiness probes send their GET through `probe`, and `lease setup` runs `lease-t3 install`. A ready `get` went from 8.3 to 5.8 ms p50.
- **A first claim skips a band port something else listens on.** The core takes the lowest unclaimed port; the daemon probes the next candidates by a loopback connect before any request that may claim, and after a restart, and reports the busy ones (`core.Busy`). Two installs on one machine (the suite beside `~/.lease`) otherwise hand out the same port.
- **A call's command runs in its own process group**, recorded in `<call>/.pgid`, and an exec's wrap leads its session. At the call's end the daemon stops what carries the call's mark, then the group: on macOS a leftover whose environment is hidden (an Apple binary) and whose shell exited carries no readable mark but keeps its group.
- **The CLI re-attaches** after the daemon drops its connection: it dials again (activation relaunches the daemon) and resends its request, an open first. A retried `rm` that the first send already ran answers `REMOVED`.
- **A call rebuilt from its mark** (its record lost with the daemon before the first write) takes up its owner and exec when its CLI re-attaches. The fault leg found an exec that otherwise never ran.
- **`--max` and readiness bounds are the only clocks**, besides the Mac's 1 s floor. A probe retries with backoff inside `ready_within`; nothing polls a lease.
- **A client need's lowering runs on the lease's client queue**, so a launcher waiting on its own `need` is not queued behind itself.
- **Fault points** (test only): with `LEASE_FAULT_CTL` the daemon numbers each journal append, effect start, completion and delivered input, and `SIGKILL`s itself at the one the control file names.

## Not built here

`pid:` owners (unknown, so they never end); the port move with `WARN` when a foreign process took a shed lease's port (E3); I8 for a container's own address after the Mac's fallback (`CheckListeners` carries loopback ports only); `lease.slice`'s `memory.current` in `lease ls --all`; re-dialling systemd after a user-manager re-exec (L4's note); a rebuilt call's `--ports` claims. Daedalus's check runs a get, a nested run, Chrome and ffmpeg in the quiet tree, not `academy up`. `lease doctor`'s Linux checks have compiled, not run.
