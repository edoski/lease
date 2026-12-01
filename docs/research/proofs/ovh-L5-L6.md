# OVH. The Postgres provider's Linux leg (L5) and the docker driver suite on native Docker (L6) (measured, 1 Dec 2026 06:37–06:40)

**Questions.**
- L5's check on Linux (design §14): `get pg major=17 extensions=vector` ready; `major=16` refused as `unsatisfiable`; a `SIGKILL` then delete leaves 0 ids (1 per cluster on Linux); one template build per key, waiters served; GC keeps three per family; template clones on ext4 timed below 321 MB. Plus the riskiest assumption: the ids recorded at ready are exactly this cluster's.
- L6's OVH leg: the `kinds/container/drivertest` suite on this box's own `dockerd`, run as CI's `kinds/container` step runs it, touching only what it creates.

**Verdict.**
- **L5: VERIFIED.** All seven checks and the leak check pass on PR #7's head. A `SIGKILL`ed cluster keeps its 1 id until the delete removes it; the other lease's id and a stray cluster's stay. Template clones on ext4 are plain copies (no reflink): 50–124 ms p50 from 38 to 303 MB, and `get` to ready 184–265 ms p50. `ipcs` is identical before and after.
- **L6: VERIFIED.** The driver suite passes on Docker 29.10.0 (all 8 subtests, `TestBuild`, the unit tests). `docker ps -a` matches before and after (0 containers both times). `docker images` matches after removing `busybox:1.37`, which the suite pulled and leaves behind; its 20 kB build-cache entry was removed too.

## Machine

- OVH box: 24 cores, 31 GB, kernel 7.0.0-44-generic. Home on `/dev/md3`, ext4 (`rw,relatime,stripe=256`), RAID0 over two NVMe (as in `ovh-L2-L4.md`).
- Load: quiet. 1-minute load 0.14 before L5, 0.57 after; 0.44 before L6, 0.39 after. Memory in use 5 GB.
- Go 1.26.11 linux/amd64 in `~/.local/go`.
- PostgreSQL 17.12 (`postgresql-17` 17.12-1.pgdg26.04+1) and pgvector 0.8.7 (`postgresql-17-pgvector` 0.8.7-1.pgdg26.04+2) from the PGDG packages, already installed. No PostgreSQL 16 package.
- Docker 29.10.0, rootful, cgroup v2, overlayfs storage, apparmor and seccomp default profiles.

## L5. `scripts/l5check` on PR #7's head

**Probe.** On `t3/lease-l5-postgres` at `62a27946485a2639fb2edf8101488a9a4d599cf2`, exactly:

```
go build -o /tmp/l5check ./scripts/l5check && systemd-run --user --pipe --wait -p WorkingDirectory=$PWD -E PATH=$PATH -E HOME=$HOME /tmp/l5check
```

It ran as a transient user service (27.3 s, 9.3 s CPU, peak memory 1.8 GB), under `~/.lx/l5`, and exited 0. `ipcs` was taken before and after.

**Results (measured).**

| Check | Result |
|---|---|
| Riskiest | Two leases started at once beside a stray cluster, all three `SIGKILL`ed, one deleted (103 ms): exactly its 1 id gone; the other lease's 1 and the stray's 1 stayed. Each lease's recorded key is its `data/pg` inode (0x280b15, 0x281011) |
| `vector` | `pg major=17 extensions=vector` ready in 1.116 s, template built, clone 50 ms by copy; `vector` 0.8.7 answers, `max_connections` 100 |
| `unsatisfiable` | `major=16` refused before anything starts: `unsatisfiable: pg major=16: this machine's packages give 17; next: lease get pg major=17` |
| `kill-delete` | 1 id at ready, 1 still there after `SIGKILL`, 0 after the delete |
| `one-build` | 4 concurrent gets of one new key: 1 build, 3 served from it (each waited 1.016 s) |
| `gc` | After 4 builds in one family the store keeps the newest 3; a lease cloned from the evicted template still serves |
| `no-leaks` | All 37 ids the check's clusters made are gone |

**Template clones on ext4 (five clones per size):**

| Rows | Template | Build | Mode | Clone p50 (min–max) | `get` to ready p50 (min–max) |
|---|---|---|---|---|---|
| 0 | 38 MB | 1.17 s | copy | 49.6 ms (49.0–51.2) | 183.7 ms (179.1–199.3) |
| 50,000 | 135 MB | 1.37 s | copy | 78.4 ms (75.4–79.4) | 224.2 ms (207.1–243.6) |
| 100,000 | 232 MB | 2.9 s | copy | 104.4 ms (101.7–106.2) | 241.3 ms (230.8–256.0) |
| 140,000 | 303 MB | 1.68 s | copy | 124.1 ms (123.9–124.2) | 264.8 ms (244.3–320.6) |

**`ipcs` before and after:** identical, and empty both times: no message queues, shared memory segments or semaphore sets. `~/.lx/l5` was removed by the check.

**Reading.**
- On ext4 a clone is a copy, about 0.25 ms per MB on this RAID0, so a 300 MB template adds about 125 ms to a `get`. The rest of `get` to ready (about 135–140 ms) is Postgres starting on the clone.
- No other cluster held SysV ids on the box during the run, so "no other cluster's ids changed" rests on the check's own stray cluster, whose id stayed, and on `ipcs` being equal before and after, not on a foreign cluster that was running.

## L6. The docker driver suite on native Docker, on `main`

**Probe.** On `main` at `d975e9e38a9f8569a0936d78c0decedcdd2180ff` (the L6 merge, also in PR #7's head), as CI's `kinds/container` step:

```
LEASE_DOCKER=1 go test ./kinds/container/... -count=1 -v
```

`docker ps -a`, `docker images` and `docker images -a` were listed before and after.

**Results (measured).**

| Test | Result |
|---|---|
| `kinds/container` unit tests (10) | pass, 0.31 s |
| `kinds/container/apple` | `TestParse`, `TestNoEngine` pass; the four engine tests skip off the Mac, as in CI |
| `TestSuite` on Docker | pass, 60.4 s: `CreateIdempotentByMark` 14.0 s, `DestroySparesLookAlike` 3.5 s, `ListAndLeftovers` 13.0 s, `Owner` 2.1 s, `StopKeepsData` 11.8 s, `DestroyLease` 2.7 s, `ExitFailsFast` 3.3 s, `EightAtOnce` 10.0 s |
| `TestBuild` | pass, 1.5 s |

- `Owner`: **34.0 ms per call** over 20 calls.
- An exiting container failed its start in 2.4 s, with its tail `["boom-42"]`.
- Eight at once, 1–4 CPUs and 256–704 MiB: wall 0.72 s, start p50 0.65 s, max 0.72 s. 8/8 sizes exact: `memory.max` to the byte, `cpu.max` quota N×100000/100000. Inside each guest `nproc` 24 and `MemTotal` 31,978 MiB (the host's), `/dev/shm` 60 MiB filled.
- `--platform` on every pull, run and build: 20 pulls and 17 runs in the suite, 1 build and 1 run in `TestBuild`.

**Docker state before and after.**
- `docker ps -a`: 0 containers before and after. Match.
- `docker images`: 7 images before (eve's sandbox templates, eve, `pgvector/pgvector:pg16`, `postgres:16`). After the run one more, `busybox:1.37` (`a7dbc319b143`), which the suite pulled and does not remove. No container used it; it was removed with `docker rmi busybox:1.37`, after which `docker images` and `docker images -a` match the lists before.
- Build cache: `TestBuild` left one 20.63 kB entry (`echo built > /built`), removed with `docker buildx prune --filter id=…`. The build cache's total is unchanged (1.561 GB, all from earlier work).

**Reading.**
- `Owner` at 34 ms is above `docs/container.md`'s 21–27 ms from the Lima VM, and further over a ready `get`'s 10 ms p50. That confirms the gap L8 must close with its own cache of published ports.

## For L8

- On Linux a pg lease's `get` to ready costs 184–265 ms p50 up to 303 MB, of which the ext4 copy is 50–124 ms. There is no reflink on this box's ext4.
- Docker's `Owner` costs 34 ms per call on OVH: I8 must answer from the daemon's cache, as `docs/container.md` says.
- The driver suite leaves its pulled `busybox:1.37` and one build-cache entry on a long-lived machine. That is harmless in CI's throwaway runner; on OVH they were removed by hand.

Cleanup: `/tmp/l5check` and the clone `~/scratch-lease-ovh` removed; `~/.lx/l5` removed by the check. `~/.local/go` and the PostgreSQL packages stay.
