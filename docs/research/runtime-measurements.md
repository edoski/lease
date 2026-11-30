# Container runtimes for lease on Edo's Mac (measured 30 Nov 2026)

Goal: pick the container runtime that best fits lease's on-demand model. Lease starts a resource only when an agent needs it, stops it when none does, and keeps it cheap and fast.

Machine: M2 Max, 12 cores, 96 GB, macOS 27.0 (26A428). Load average during the rounds was 3 to 20; the harness waits whenever the 1-minute load is above 24 or memory pressure is critical, and it did wait during the disk phase.

Versions:
- **Colima** 0.10.3: profile `lease-exp-colima` with vz, virtiofs, 4 CPUs, 8 GiB, Docker 29.5.2.
- **OrbStack** 2.2.5: set to 4 CPUs and 8 GiB, `setup.use_admin=false`, `docker.set_context=false`, data moved to `~/.orbstack/exp-data` so its disk could be measured. Docker 29.8.2.
- **Apple `container`** 1.7.1: Homebrew formula, kernel installed by `container system start --enable-kernel-install`, no sudo. Default container size is 4 CPUs and 1 GiB; the 4 GiB test used `--memory 6g`.

## Verdict

**Recommendation: Apple `container`, driven through `socktainer` when a caller needs the Docker API or Compose.** Runner-up: **OrbStack**. Colima comes last for on-demand use.

The numbers that decided it (medians of 5 runs unless marked as one run):

| | Apple `container` | OrbStack | Colima |
|---|---|---|---|
| Host memory with nothing running | **18 MiB** (no VM exists) | 645 MiB | 1,145 MiB |
| Memory after a 4 GiB container exits | **back to 20 MiB at +0 s** | held 4.8 GiB at +10 s, back to 596 MiB at +60 s | **held 5.2 GiB at +180 s, never returned** |
| Service start / stop | **0.28 s / 0.14 s** | 2.03 s / 2.04 s | 12.7 s / 2.2 s |
| Host disk after removing 3 images | **reclaimed at +0 s** | reclaimed by +60 s | **never reclaimed, even after `fstrim`** |
| Postgres+pgvector to ready (warm image) | 1.73 s (includes booting its VM) | 2.62 s | 0.89 s |
| Docker API, Compose, Testcontainers socket | via `socktainer`: all worked (1 run) | native | native |

Why Apple `container` fits on-demand best: each container is its own small VM. When no container runs, nothing runs. Memory and disk go back to macOS the moment a container or image is removed, and lease never has to stop or size a shared VM. It costs a slower per-container start: about 0.65 s for a warm container, against 0.16 to 0.25 s inside an already-running Docker VM. Lease pays that per lease, not per command.

Why OrbStack is the runner-up: it is the best shared-VM option. It starts in 2 s, idles at 645 MiB, hands memory back within 60 s and disk within 60 s, and has the full Docker API natively. Against it:
- It is a GUI app. Its windows appeared on Edo's screen, and quitting the app stops the VM, which happened twice during setup.
- Its first launch edited `~/.zprofile`, `~/.ssh/config` and `~/.docker/cli-plugins`.
- Commercial use needs a paid licence.

Why not Colima: it starts slowest (12.7 s), idles at 1.1 GiB, and never gives memory or disk back to macOS. A lease-managed VM would grow until it is stopped or deleted. It does have the fastest Postgres (0.89 s) and Compose (1.78 s), because its disk doesn't pay for fsync (see "Limiters").

What must be true before lease adopts Apple `container`:
1. Always pass `--platform linux/arm64`, or set `CONTAINER_DEFAULT_PLATFORM`. Without it, `container image pull` fetches and unpacks every platform of a multi-arch image: 33.8 GiB for three images instead of 4.3 GiB.
2. Stop the BuildKit builder after a build with `container builder stop`. It stays up afterwards and holds 612 MiB until stopped.
3. Port publishing to localhost failed at first with `connect failed: No route to host` from `container-runtime-linux`, and worked 100 minutes later in all 7 tries. The likely cause (a guess) is macOS Local Network privacy for the helper, approved on screen in between. Lease should check a published port once at startup and fall back to the container IP, which always worked.
4. There is no Compose in `container`. `socktainer` 1.6.1 (Homebrew, no sudo) served `docker compose up --wait` to healthy in 4.05 s (one run).
5. npm inside a `container` VM was slower: `npm i playwright` took 6.4 s, against 1.4 s on the other two (one run each). This was not profiled; network or DNS in the VM is a guess.

## 1. Cold start and stop (seconds, n=5, median (min to max))

| Runtime | stopped to API answering | stop until VM process gone |
|---|---|---|
| Colima | 12.70 (9.99 to 15.00) | 2.24 (2.20 to 2.27) |
| OrbStack | 2.03 (1.31 to 2.14) | 2.04 (1.91 to 2.19) |
| Apple `container` | 0.28 (0.19 to 0.74), until `container system status` answers | 0.14 (0.14 to 0.20) |

Apple's number starts only the API services; no VM boots until a container runs. A container's VM boot is part of every per-container time below.

## 2. Idle host memory, no containers (MiB, physical footprint, n=5)

| Runtime | VM process | all runtime processes |
|---|---|---|
| Colima | 1,044 (1,019 to 1,342) | 1,145 (1,116 to 1,444) |
| OrbStack | 645 (640 to 650) | 645 (640 to 650) |
| Apple `container` | 0 (no VM) | 18 (18 to 18) |

Measured 30 s after start as `ri_phys_footprint` from `proc_pid_rusage`. It matches `footprint -p` to within 1 MiB on Colima's VM process, and `footprint` itself cannot open OrbStack's hardened helper. The processes counted:
- **Colima:** the `com.apple.Virtualization.VirtualMachine` process whose open files include the profile's disk, plus `limactl hostagent` and `usernet`.
- **OrbStack:** `OrbStack Helper vmgr` (the VM runs in that process) and the GUI app.
- **Apple `container`:** every `com.apple.container.*` launchd job, `container-runtime-linux`, and any VM process holding `com.apple.container` files.

## 3. Memory return after a 4 GiB container exits (MiB, all runtime processes, n=5)

| Runtime | before | peak during | +0 s | +10 s | +60 s | +180 s |
|---|---|---|---|---|---|---|
| Colima | 1,145 | 5,238 | 5,238 | 5,238 | 5,238 | 5,226 |
| OrbStack | 645 | 4,814 | 4,816 | 4,817 | 596 | 488 |
| Apple `container` | 18 | 3,960 | 20 | 20 | 20 | 20 |

Every run printed `touched 4096 MiB`, which proves the allocation happened. The peak column is sampled every 0.5 s and can miss the true peak on Apple, where the job ends in about 2 s. Answer: Apple returns everything as soon as the container exits. OrbStack returns it between 10 and 60 s. Colima never does within 180 s, and its VM kept growing across later jobs, to 5.9 GiB after Playwright.

## 4. Postgres 16 + pgvector, `run` to accepting connections from the Mac (seconds, warm image, n=5)

| Runtime | run to `pg_isready` OK | endpoint |
|---|---|---|
| Colima | 0.89 (0.77 to 1.38) | 127.0.0.1 published port |
| OrbStack | 2.62 (2.37 to 2.75) | 127.0.0.1 published port |
| Apple `container` | 1.73 (1.62 to 1.82) | container IP (localhost publishing was failing then) |
| Apple `container`, later | 1.69 (1.62 to 1.74) | 127.0.0.1 published port |

Each run then ran `CREATE EXTENSION vector; SELECT '[1,2,3]'::vector <-> '[1,2,4]'::vector` and checked the result was `1`.

## 5. Compose, postgres + redis, `up -d --wait` to healthy (seconds)

| Runtime | n=5 rounds | through job (e), 1 run |
|---|---|---|
| Colima | 1.78 (1.75 to 1.96) | 1.77 |
| OrbStack | 3.87 (3.46 to 4.06) | 3.47 |
| Apple `container` | unsupported natively | 4.05 via `socktainer` |

## 6. Host disk used by the runtime (GiB allocated on APFS, n=5)

Three images: `node:22`, `python:3.12` and `golang:1.23`. Each run first removed all images, then pulled the three, removed them and ran `image prune -a`.

| Runtime | before | after 3 pulls | after prune, +0 s | +60 s |
|---|---|---|---|---|
| Colima (disk + datadisk) | 2.10 (1.83 to 2.44) | 5.92 | 5.92 | 5.95 |
| OrbStack (`data.img.raw`) | 0.20 | 3.78 | 4.06 | 0.20 |
| Apple, all platforms (default) | 0.99 | 33.79 | 0.99 | 0.99 |
| Apple, `--platform linux/arm64` | 0.99 | 5.30 | 0.99 | 0.99 |

Answer: OrbStack and Apple hand space back to macOS, and Colima does not. Colima's "before" value grows from run to run. A manual `sudo fstrim -av` in the guest trimmed 116 MiB, and the host file did not shrink by a byte. Image sources:
- Colima and OrbStack pulled from `public.ecr.aws/docker/library`.
- Apple pulled the same images from `mirror.gcr.io/library`, because ECR Public returned `429 Too Many Requests` to it. Those failed runs are kept in `raw/disk-container-ecr-429.jsonl`.

Apple's "before" value of 0.99 GiB is the stopped BuildKit container and volume left from job (b).

## 7. Testcontainers-compatible Docker API socket

| Runtime | socket | `_ping` | `docker run` | `-P` random port + `docker port` |
|---|---|---|---|---|
| Colima | yes, `~/.colima/lease-exp-colima/docker.sock` | OK | OK, 0.17 s | OK |
| OrbStack | yes, `~/.orbstack/run/docker.sock` | OK | OK, 0.22 s | OK |
| Apple `container` | no native socket; yes through `socktainer` | OK (API 1.51) | OK, 6.34 s (first run) | OK |

## Real agent jobs, identical on all three runtimes (1 run each, so treat as ballpark)

| Job | Colima | OrbStack | Apple `container` |
|---|---|---|---|
| (a) `ubuntu:24.04` + bind mount: warm start of `run --rm … true` | 0.16 s | 0.25 s | 0.65 s (5.6 s on the first run of a new image, while it unpacks) |
| (a) bind mount read and write-back | OK for folders under `~` only; `/private/tmp` is not shared by default | OK | OK |
| (a) memory before → peak → +10 s (MiB) | 1,129 → 1,152 → 1,152 | 2,272 → 3,094 → 1,902 | 41 → 44 → 36 |
| (b) `build --no-cache` linux/arm64 | 3.4 s | 3.2 s | 16.0 s (includes booting the builder VM and pulling its image) |
| (b) `build --no-cache` linux/amd64 | 2.7 s, prints `x86_64` (qemu) | 2.5 s, `x86_64` (Rosetta) | 3.3 s, `x86_64` (Rosetta) |
| (b) memory peak → after (MiB) | 2,279 → 2,279 | 2,136 → 2,026 | 671 → 671; 38 after `builder stop` |
| (c) Playwright v1.63.0 Firefox script | OK: launch+page 880 ms, whole run 2.8 s | OK: 892 ms, 3.0 s | OK: 925 ms, 8.4 s (npm 6.4 s) |
| (c) memory before → peak → +10 s (MiB) | 1,152 → 1,761 → 1,793 | 5,058 → 6,180 → 4,238 | 33 → 1,317 → 33 |
| (d) publish to `127.0.0.1` and `0.0.0.0`, curl from the Mac | HTTP 200 in 0.23 s | HTTP 200 in 0.23 s | HTTP 200 in 1.24 s (failed earlier, see verdict) |
| (e) Docker API, Compose, Testcontainers socket | native, all OK | native, all OK | through `socktainer`, all OK |

Colima's first pass of (a) and (c) used a job folder under `/private/tmp`. Colima doesn't share that folder, so the mount came up empty and the Playwright script was missing. The table shows the rerun from `~/.lease-exp-jobs`, which passed.

## Limiters (why the numbers are what they are)

- **OrbStack's slow Postgres is the fsync in initdb.** The host saw Postgres ready within 0.05 s of the guest's own "ready" log line on both Docker runtimes, so the port forward isn't the cost. In-guest initdb took 2.1 s on OrbStack and 0.4 s on Colima. With `POSTGRES_INITDB_ARGS=--no-sync`, OrbStack fell from 2.29 to 2.43 s to 0.54 to 0.56 s (4 runs each, alternated). Colima's speed most likely comes from its disk not forcing writes to the host (inferred). For throwaway dev databases, lease can pass `--no-sync` everywhere.
- **Apple's per-container cost is the VM boot,** about 0.6 s (`run` returns after 0.57 to 0.75 s). That is why its Postgres takes 1.7 s, against Colima's 0.9 s.
- **Colima's memory stays because the guest kernel keeps freed pages and the VM never hands them back.** Its VM footprint only grows.
- **Apple's disk blow-up is multi-platform unpacking.** `python:3.12` listed 16 variants, and 11 snapshots of about 1.2 GiB each existed for two images.

## Safety and restore

- **Baseline, before any change:** context `default`, `/var/run/docker.sock` absent, `DOCKER_HOST` empty, Colima `default` stopped.
- **During the run:**
  - OrbStack never touched the context or `/var/run/docker.sock`. Its config was pre-seeded before first start with no admin and no context.
  - Its first launch appended lines to `~/.zprofile` and `~/.ssh/config`. Both were restored from byte-identical backups within minutes.
  - It also created `~/.docker/cli-plugins/` with `docker-compose` and `docker-buildx` links into OrbStack.app. The Docker CLI searches that folder first, so while OrbStack was installed, every agent's `docker compose` ran OrbStack's copy. The folder was removed at the end, and `docker compose version` is back to 5.6.1 from Homebrew.
- **Removed:**
  - The `lease-exp-colima` profile (`colima delete --data`).
  - OrbStack (`brew uninstall --zap --cask`, plus `~/OrbStack`).
  - Apple `container` and `socktainer` (Homebrew), plus `~/Library/Application Support/com.apple.container`, `/opt/homebrew/var/run/socktainer` and `/opt/homebrew/libexec/container-plugins`.
  - Buildx refs and activity written by the experiment, and `~/.lease-exp-jobs`.
- **Restore diff:**
  - `docker context ls`, `docker context show`, `ls -l /var/run/docker.sock`, `$DOCKER_HOST` and `colima list` are identical to the first capture.
  - The Docker CLI config, contexts and plugins are identical too, and the dotfile checksums match.
  - The `default` Colima config hash is unchanged.
- **One leftover:** `~/Library/Group Containers/HUAQ24HBR6.dev.orbstack`. macOS privacy protection blocks deleting it from a shell, and Homebrew's zap couldn't trash it either. It holds OrbStack's first-start data from before the data folder moved. Edo can drag it to the Trash in Finder.

## Raw commands

Harness: `tools/bench.py`, with `tools/fp.py` for footprint, `tools/jobs.py`, `tools/pg_diag.py`, `tools/summarize.py` and `guard.sh`. Raw results are the JSONL files in `raw/`.

- **Colima:**
  - Create: `colima start -p lease-exp-colima --vm-type vz --mount-type virtiofs --cpus 4 --memory 8 --activate=false`.
  - Start and stop: `colima start -p lease-exp-colima --activate=false` / `colima stop -p lease-exp-colima`.
  - Ready: `docker --context colima-lease-exp-colima info`.
- **OrbStack:**
  - `~/.orbstack/vmconfig.json` was seeded with `{"setup.use_admin": false, "docker.set_context": false, "cpu": 4, "memory_mib": 8192}`, then `orb config set data_dir ~/.orbstack/exp-data`.
  - Start and stop: `orb start` / `orb stop`.
  - Ready: `docker -H unix://$HOME/.orbstack/run/docker.sock info`.
- **Apple `container`:**
  - Install: `brew install container`, then `container system start --enable-kernel-install`.
  - Start and stop: `container system start --disable-kernel-install` / `container system stop`.
  - Ready: `container system status`.
- **Memory (3):** `run --rm python:3.12-alpine python -c "b=bytearray(4<<30); b[::4096]=b'\x01'*(len(b)//4096); print('touched', len(b)>>20, 'MiB', sum(b[::1<<20]))"`, with `--memory 6g` on Apple.
- **Postgres (4):** `run -d --name lease-exp-pg -p 127.0.0.1:PORT:5432 -e POSTGRES_PASSWORD=pw pgvector/pgvector:pg16`, then poll `pg_isready -h HOST -p PORT -t 1` every 0.1 s, then `psql … CREATE EXTENSION vector …`.
- **Compose (5):** `docker compose -p lease-exp -f tools/compose.yml up -d --wait` (pg + redis, 1 s healthchecks), then `down -v`.
- **Disk (6):** `du -sk` of each runtime's disk files.
  - Pull with `pull -q IMG`; on Apple, `container image pull [--platform linux/arm64] IMG`.
  - Remove with `rmi -f`, `image prune -af` and `builder prune -af`; on Apple, `container image delete -f` and `container image prune -a`.
- **Socktainer (7e):** `HOME=/opt/homebrew/var/run/socktainer socktainer --no-docker-context --no-auto-start`. Then `curl --unix-socket … /_ping`, `docker -H unix://… version | run | run -d -P | port | compose up -d --wait`.
- **Order:** each of the 5 rounds ran start → 30 s settle → idle memory → 4 GiB job → Postgres → Compose → stop for one runtime at a time. The runtime order rotated each round, so warm-up and drift favour none of them.
