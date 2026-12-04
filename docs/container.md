# The container provider (unit L6)

`container` is the kind of `docs/design.md` §5.1: a generic Linux container, from Apple `container` on the Mac (`kinds/container/apple`) and the machine's `dockerd` on Linux (`kinds/container/docker`). `Kind.Lower` turns a need's params into a plan of scratch, an optional data folder, one band port per published port and one object step. `Kind.Start`, `Stop`, `Destroy`, `DestroyLease`, `Leftovers` and `Owner` are what the executor calls for that step. Both drivers pass one suite, `kinds/container/drivertest`, on their real engine. This note is what L8 must hold to; the design stays the source of every rule.

## Checks

| Check | Command |
|---|---|
| Params, refusals, the exact fields for I9, the plan, `Leftovers`, `Owner`, `DestroyLease` and the loopback probe, over a fake driver | `go test ./kinds/container` |
| The core expands an object's spec, and its outputs and `WARN` reach the exports and the reply | `go test ./core -run TestObjectSpecOutputsAndWarn` |
| The driver suite on Docker: create idempotent by mark, a destroy that rereads the label and spares an unlabelled look-alike (and one with another lease's mark), `List` and `Leftovers`, `Owner` for I8, stop keeping data, a lease's removal, an exiting container failing fast with its log tail, eight containers at once at their exact sizes, a build, `--platform` on every pull, run and build | `LEASE_DOCKER=1 go test ./kinds/container/docker -v` (CI runs it on the runner's Docker) |
| The same suite on Apple `container`, plus: the system stops only when no container at all runs, the builder stops when builds reach zero, the published-port fallback with its `WARN`, and the engine's memory back at removal | `LEASE_APPLE=1 CGO_ENABLED=0 go test ./kinds/container/apple -v` (the Mac) |

The suite makes only objects named `lease-<random key>-ctr` and look-alikes of those names, and removes them. With the label reread removed (`Object.Carries` always true), `DestroySparesLookAlike` fails: a create over the look-alike succeeds.

## Measured

Mac: macOS 27.0, 12 cores, Apple `container` 1.7.1 from Homebrew (installed for this unit; the research had removed it). Docker: a throwaway Lima VM, Ubuntu 26.04.1, kernel 7.0, Docker 29.10.1 rootful, 4 vCPUs and 4 GiB, deleted afterwards. Image `busybox:1.37`. Runs on the PR head.

| Check | Apple `container` | Docker |
|---|---|---|
| Eight containers started at once, sizes 1 to 4 CPUs and 256 to 704 MiB, each touching 60 MiB | wall 5.1 to 7.0 s; one or two containers 1.0 to 3.1 s, the rest 4.7 to 7.0 s (three runs) | wall 0.37 to 0.44 s, each 0.28 to 0.44 s (three runs) |
| Sizes as recorded | 8/8 equal to the ask: `cpus` and `memoryInBytes`, and the guest's `memory.max` and `cpu.max` | 8/8 equal: `memory.max` to the byte, `cpu.max` quota |
| `nproc` and `MemTotal` inside the guest | asked plus 1 vCPU and 83 to 95 MiB (256 MiB gives 351 MiB, 704 MiB gives 787 MiB): Apple adds its `cpuOverhead` and the VM's own memory around the cgroup | the VM's totals |
| Engine memory (`ri_phys_footprint` of every `container` service, runtime and VM) | +2,889 to +2,894 MiB with the eight running, back to the baseline after removal: 0 MiB twice, and 2,895 MiB once, which was the Lima VM running beside it. The eight sequential destroys took 5.6 to 11.2 s | not measured: `dockerd` keeps nothing per container |
| `Owner`, one call (lists every labelled object through the CLI) | 60 to 103 ms | 21 to 27 ms |
| A container that exits 2 s after its create fails its start | 5.2 s, with its last log line | 2.2 to 4.3 s, with its last log line |
| Build and start (`FROM busybox`, one `RUN`) | 6.7 to 6.9 s | 0.35 to 0.5 s, cached |
| `system status` / `system start` / `system stop` | 27 ms / 0.23 s / 0.12 s | none |

## For L8

- One `container.Kind` per daemon, built in `cmd/lease/kinds_<os>.go`: `{Driver: apple.New(…), Platform: "linux/arm64", CPUs, Memory: machine config's [container], Fallback: true}` on the Mac (machine config's `memory` is read as a request's, `core.MiB`, and its `cpus` must be 1 to the machine's cores, or `config.Load` refuses the file); `{Driver: docker.New(…), Platform: "linux/" + GOARCH}` on Linux; `NoEngine` when the engine's CLI is not on `PATH`, so a request is `unsatisfiable` with `next: lease setup container`, a start fails as `toolchain`, and a stop, destroy or scan finds nothing. The apple driver counts its operations and builds in flight, so it must be one value. The daemon reaches it only through the `kind` registry (`kind.Objects`, by the object step's `Driver`).
- `Lower`: for a `NeedKind{Kind: "container"}`, `Kind.Lower(ctx, params, kind.Machine{…})`, with the needing lease's checkout for a relative build context; `kind.Lowered{Plan, Ident, Asked}` and a fresh key, or a `*core.Refusal`: bad params as `refused`, an image the engine cannot pull as `unsatisfiable`. Its exact fields are `image`, `platform`, `cpus` and `memory`. It pulls a named image with `--platform` and freezes its digest, so the first use waits for the pull: bound it.
- `StartStep` of an `Object`: `Kind.StartObject(ctx bounded by Within, key, mark, step.Spec)` gives the `ObjectUp`, or a `*kind.Failed` whose `Cause` and `Tail` (the container's last eight log lines) feed `StartFailed`. A failed start, a create cut short by its bound included, has stopped what carries the mark. `StopStep`: `Kind.StopObject`. `DeleteStep`: `Kind.DestroyObject`. `RemoveLease`: `Kind.DestroyLease(key, id)`. None of them touch the data folder; the core removes it.
- The reconcile `Scan.Leftovers`: `Kind.Leftovers` over what `platform.Leftovers` returned. It adds every running labelled object's key and step, from its name `lease-<key>-<step>`, when its label names that step.
- I8: when `ListenerOf` finds no member on a checked port, ask `Kind.Owner(127.0.0.1:port)`. Apple's published port is served by `container-runtime-linux`, Docker's by `docker-proxy`; neither is a member.

## Gaps L8 must close

- **`Owner` is slower than a ready `get`'s budget.** 60 to 103 ms on the Mac and 21 to 27 ms on Docker, against p50 ≤ 10 ms. It lists through the CLI. A cache of the daemon's own objects' published ports, refreshed when a start or stop returns, answers in microseconds; the CLI read stays for adoption.
- **A fallback address is not checked (I8).** The core's `checkedPorts` reads loopback ports only, so an export on a container's own address, after the fallback, is never checked. `Kind.Owner` already answers for an object's address; `CheckListeners` needs to carry addresses.
- **Apple must be set up.** `brew install container`, then once `container system start --enable-kernel-install`; the driver starts the system with `--disable-kernel-install`. `lease setup` should do both, and `lease doctor` should report a missing kernel.

## Beyond the design's text

- **OOM priority on Docker** (design §6). Every `docker run` carries `--oom-score-adj <[memory] oom_score_adj>` (1000 by default); dockerd, as root, sets it on the container's processes, so the kernel kills a container lease starts before an agent. Apple `container` has no such setting: a container's memory is its VM's size. Containers a command starts itself through the engine are dockerd's, and keep its score (design §6). Test: `LEASE_DOCKER=1 go test ./kinds/container/docker -run TestOOMScore`, in CI.

- **The driver interface differs from §5.1.** Every call names the object by the lease's key and mark, since the core's `StopStep`, `DeleteStep` and a rebuilt lease's runs carry the mark, not always a handle. `Owner`, `Leftovers` and `DestroyLease` are the kind's, over the driver's `List`. `List(all false)` reads only running objects and never starts an engine, so on a machine with nothing containerised, or no engine installed, the reconcile pass and I8 start nothing. `Resolve` (pull and pin) and `Logs` are added. `Start` is folded into `Create`, which converges.
- **Create converges by mark and spec.** Each object carries `lease.spec=<hash of its spec>`. A create over an object of the same mark and spec keeps it, starting it if stopped, so a retried start never makes a second one. One of another spec, such as after a port move, is replaced. An object of that name without the mark is refused, never touched. The decision is one function for both engines, `container.Decide` (`TestDecide`); each driver only carries it out, through `container.CLI`, the engine's tool run once.
- **The core expands an object's spec.** A string of the JSON spec that is exactly one template, such as `"${port.web}"` or `"${dir.data}"`, is expanded before the start and escaped as JSON. Every other string stays as written, so a shell's `${PORT}` in a container's `cmd` or `env` reaches the container. An object's driver outputs (`addr.<port>`, `id`) live in `ObjectUp.Out`, read by `${out.…}`, so `addr.api` follows a fallback. `Object.ReadyWithin` bounds its start (default 600 s, as for procs; the core's old 60 s fallback stays for objects that set none).
- **The `WARN` is printed with every reply while it applies,** including through a need, not only the first time: a lease that serves on its container address keeps doing so for its life.
- **Readiness, then one loopback probe.** A start waits for every published port on the container's own address, the `ready` port by its HTTP path when it has one (a 2xx or 3xx, the rule a proc's probe follows too), and rechecks each second that the container still runs. Then it probes each published loopback port once. A TCP connection closed at once counts as no answer: that is what Apple's forwarder does when its own connection to the container fails ("No route to host").
- **The system stops only when nothing runs.** `container system stop` stops every running container. The driver stops the system after its last operation only if `system status` reports 0 running containers just before. A container started by hand in the milliseconds between the two would be stopped (accepted).
- **`container build -q` never returns in 1.7.1.** The driver builds with `--progress plain` instead, and every CLI call has `WaitDelay` so a helper holding its pipes cannot hang it.
- **Alpine 3.22's busybox has no `httpd`;** the suite uses `busybox:1.37`. A container may not mount a tmpfs (no `CAP_SYS_ADMIN`), so the memory check fills the guest's 64 MiB `/dev/shm`.
