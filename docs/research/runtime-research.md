# Container and VM runtime under `lease`: what the field recommends (30 Nov 2026)

Goal: pick the best-practice runtime under `lease` on Edo's MacBook (M2 Max, 96 GB, macOS 27.0) and on the OVH box (Ubuntu 26.04, 24 threads, 31 GB, native Docker 29.10). Resources should start and stop cheaply on demand, with no always-running monolith.

Labels: **measured** (I or a cited lane counted or ran it), **documented** (a primary source, linked, with its date), **secondary** (a third-party write-up, linked, method weak or unknown), **inferred**. Installed on the Mac today (measured, read-only): Colima 0.10.3, Lima 2.2.1, Docker CLI 29.9.2, Compose 5.6.1. The `default` profile is stopped: VZ, virtiofs, 2 CPU, 4 GiB, 100 GiB. No OrbStack, Docker Desktop, Podman or Apple `container`.

## 1. Recommendation

| Platform | Pick | Runner-up | What would flip it |
|---|---|---|---|
| **Mac** | **Keep Colima (VZ + virtiofs), driven by `lease` as an on-demand VM:** start on the first lease that needs it, stop 10 min after the last lease ends, keep the disk. Use the `lease` profile with `--activate=false` and an explicit `DOCKER_HOST`. This is what `ideal-design.md` §5.1 already says. Add one thing: the 10-minute grace. | **OrbStack** ($8 per user per month). The VM returns unused memory to macOS and starts in about 2 s, so it could simply stay up. | (a) Agents' cold-start waits become a felt cost; (b) Colima stalls or breaks on macOS 27 (the fallback there is Lima directly, not a switch of product); (c) a Testcontainers suite fails on Colima only (then Docker Desktop, the only Mac runtime Testcontainers actively tests). Details in §4. |
| **OVH** | **Keep native rootful Docker 29**, with the daemon always up (it is a process, not a VM). `lease` starts and removes containers on demand with `--memory`/`--cpus`, labels, and optionally `--cgroup-parent=lease-docker.slice`. | Rootless Docker, if a non-root daemon ever becomes a requirement. | Agents stop having passwordless sudo, or untrusted code (not Edo's own agents) runs on the box. Then rootless Docker comes first, and a microVM layer (Kata with Cloud Hypervisor or Firecracker) after it. |
| **microVM per workload** | **No, on either machine.** | — | `lease` grows a kind that isolates the *agent* (not the agent's databases), or runs code from someone other than Edo's agents. |

Why keep Colima: the measured Docker failures (docker.md F1 to F13) are ownership and lifecycle failures. Any runtime with one shared VM and a global context has the same ones, and `lease` fixes them above the runtime. A switch buys three things: a faster cold start, memory returned while the VM runs, and paid support. None of them answers a measured failure. Colima is also the only candidate that is installed, free for a business, headless and CLI-first, runs an unmodified `dockerd`, and has profiles for the rare private sized VM (docker.md F4).

## 2. macOS runtimes, compared

| | Colima 0.10.3 (on Lima, VZ) | Lima 2.3.0 directly | OrbStack 2.2.5 | Docker Desktop 4.100.1 | Apple `container` 1.7.1 | Podman 6 machine (libkrun) | Rancher Desktop 1.2x |
|---|---|---|---|---|---|---|---|
| **Latest release** | 4 Jun 2026 ([releases](https://github.com/abiosoft/colima/releases)), documented. Nothing in almost 6 months; 385 open issues ([repo](https://github.com/abiosoft/colima)) | 6 Nov 2026 ([releases](https://github.com/lima-vm/lima/releases)); CNCF Incubating since 14 Oct 2025 ([CNCF](https://www.cncf.io/blog/2025/11/11/lima-becomes-a-cncf-incubating-project/)), documented | 23 Oct 2026 ([notes](https://docs.orbstack.dev/release-notes)); 2.2.4 fixed being "stuck at Starting on macOS 27", documented | 23 Nov 2026 ([notes](https://docs.docker.com/desktop/release-notes/)), documented. 4.100.x has a known issue that hides containers and images | 6 Nov 2026 ([releases](https://github.com/apple/container/releases)); 1.0 was June 2026, documented | 6.0.x in July 2026: libkrun is the Mac default, Intel dropped (secondary, [RC notes](https://github.com/podman-container-tools/podman/releases/tag/v6.0.0-rc1)) | Lima-based. VZ default since 1.20 (secondary); a 2.0 rewrite was announced in June 2026 |
| **Cold start (VM)** | Median **17 s**, max 69 s, over 20 timed starts at load average 35 to 61 (measured, docker.md). Unloaded is likely lower (inferred) | Same VZ path as Colima (inferred) | "1 to 2 s" (secondary, no method; [roundup](https://www.bitdoze.com/best-docker-desktop-alternatives/)) | Waking from Resource Saver takes **3 to 10 s** ([docs](https://docs.docker.com/desktop/use-desktop/resource-saver/), documented) | A VM per container. Boot is "comparable to containers running in a shared VM" ([overview](https://github.com/apple/container/blob/main/docs/technical-overview.md), documented); about 0.9 s per run (secondary) | No primary data | No primary data |
| **Warm `docker run`** | About 150 ms on all the shared-VM tools (secondary, Kiri benchmark). It does not decide anything here | ″ | ″ | ″ | ″ | | |
| **Memory returned to macOS while running** | **No.** Apple's VZ balloon never negotiates free page reporting, and Lima never inflates it ([lima#4220](https://github.com/lima-vm/lima/issues/4220), maintainer reply on 17 Oct 2025; an independent measurement on Colima 0.10.3 and Lima 2.1.3 in [nagstaku](https://github.com/nagstaku/macos-container-vm-memory), 2026). Stopping the VM is the only reclaim | No, same reason | **Yes**: "unused memory is automatically returned to macOS" ([efficiency](https://docs.orbstack.dev/efficiency)); improved in 2.2.4, 12 Oct 2026, documented. Users report exceptions ([#2251](https://github.com/orbstack/orbstack/issues/2251), [#2767](https://github.com/orbstack/orbstack/issues/2767)) | Partly. 4.73 (11 May 2026) improved returning freed memory on the VZ backend. Docker VMM (still **Beta**, 4.86, 10 Aug 2026) "returns idle memory to the host" ([VMM docs](https://docs.docker.com/desktop/features/vmm/)). Resource Saver stops the VM after 5 min with no running containers, freeing "2 GBs or more". All documented | Removing the container frees its VM. Apple says VZ ballooning is only "partial", so long-lived containers may need restarts (documented). Thoughtworks says it returns RAM on removal ([Radar vol. 35](https://www.thoughtworks.com/radar/tools/apple-container), 4 Nov 2026) | Not yet in a shipped stack. libkrun 1.19.8 (6 Nov 2026) added macOS free page return as an opt-in mode ([releases](https://github.com/containers/libkrun/releases)). krunkit 1.3.2 (3 Jul 2026) predates it ([releases](https://github.com/containers/krunkit/releases)). Documented, with the gap inferred | Same as Lima |
| **Idle CPU** | Not measured | | About 0.1%, "often dropping to 0%" (documented) | Resource Saver: none while stopped | | | |
| **Disk** | A sparse data disk, separate since 0.9.0 (documented). Space comes back only after an in-guest `fstrim` (secondary, Lima maintainer). Deleting a profile keeps the data disk unless `--data` is passed (measured, docker.md F5) | Same | Sparse `data.img` that "automatically shrinks" ([FAQ](https://docs.orbstack.dev/faq), documented) | Reclaim exists; 4.44 fixed corruption during it on Docker VMM (documented) | 1.7.1 excludes snapshots from Time Machine (documented) | | |
| **Bind-mount speed** (`npm install`, mean of 3; [Mainardi, Jan 2025](https://www.paolomainardi.com/posts/docker-performance-macos-2025/)) | ≈ Lima | **8.99 s** | **4.22 s** | VZ 9.53 s, VMM 8.47 s, paid sync 3.88 s | — | — | ≈ Lima |
| **Docker API, Compose, Testcontainers** | An unmodified `dockerd`. Testcontainers documents Colima's env vars but does not actively test it ([TC docs](https://java.testcontainers.org/supported_docker_environment/)) | Same, via the `docker` template | An "unmodified Docker engine"; CLI and Compose work (documented). Not listed by Testcontainers | **The only Mac runtime Testcontainers actively tests** (documented) | **No Docker API.** Socktainer is a partial shim, Ryuk is unsupported ([socktainer](https://socktainer.github.io/tutorial/testcontainers)), and there is no native Compose (secondary) | Docker-compatible socket. Testcontainers documents it, not actively tested; Ryuk caveats in rootless mode (documented) | Testcontainers documents it (documented) |
| **Private sized VM** (F4) | Profiles | Instances | One engine. Per-machine limits since 2.2.0 apply to Linux machines, not the engine (documented) | One VM | A VM per container, sized with `--memory` | Machines | One VM |
| **Licence for a small business** | Free, open source | Free (Apache-2.0, CNCF) | **Paid**: $8 per user per month for any business use, no size threshold ([pricing](https://orbstack.dev/pricing), documented) | **Free for a business with fewer than 250 employees AND less than $10 M revenue** ([terms](https://docs.docker.com/subscription/desktop-license/), documented) | Free (open source) | Free | Free |
| **Many parallel containers** | No primary data. `lease`'s peak is small: 3 Postgres containers at once (measured, docker.md F8) | | Claims "dozens of machines" (vendor) | 4.99 fixed resets under bursts of connections on Docker VMM (documented) | Each container is a VM, so memory adds up per container (inferred) | | |

The agent-specific option on the Mac is **Docker Sandboxes (`sbx`)**. It gives each agent session its own microVM with a private Docker daemon, on Docker's own VMM over Hypervisor.framework ([Docker blog](https://www.docker.com/blog/why-microvms-the-architecture-behind-docker-sandboxes/), 16 Apr 2026; documented). It is built to hold the *agent* away from the host, not to serve containers to an agent running on the host. Docker's own comparison says so: containers are for the software, sandboxes are for the agent ([page](https://www.docker.com/products/docker-sandboxes/vs-containers/), about Oct 2026). Edo's agents run on the host in T3, so `sbx` does not fit `lease`'s Docker kind (inferred).

## 3. What experts and the community recommend (2026)

- **Apple Silicon local development.** No neutral authority ranks these tools in 2026. The signals:
  - Thoughtworks called Colima "our go-to alternative to Docker Desktop on macOS" (Adopt, Sep 2023). It is not on the current edition ([page](https://www.thoughtworks.com/radar/platforms/colima)).
  - Thoughtworks put Apple `container` in **Assess** in Nov 2026 (vol. 35). It pitches it as a lighter alternative to shared-VM managers, paired with Socktainer for Testcontainers.
  - OrbStack was in Assess in 2023 and is no longer on the radar.
  - Mainardi (Jan 2025) recommends Lima for a fast, stable, open-source setup, and OrbStack or Docker's paid sync for top speed.
  - DDEV's maintainer called OrbStack "essentially already equivalent" to the fastest and "just so good" (May 2024, [ddev#5599](https://github.com/ddev/ddev/discussions/5599)).
  - The blog consensus (secondary) is OrbStack for the best experience if you pay, Colima or Lima if it must be free and open source, and Docker Desktop where policy or support needs it.
- **Hosts running many parallel AI-agent workloads.** The providers are multi-tenant, so each puts a kernel boundary between customers:

| Provider | Underneath | Idle model |
|---|---|---|
| E2B | Firecracker. One microVM per sandbox, restored from a pre-booted snapshot, memory loaded lazily through userfaultfd ([runtime repo](https://github.com/e2b-dev/runtime), documented) | Pause and resume |
| Fly Sprites, Vercel Sandbox | Firecracker (vendor comparisons) | Sprites pause after about 30 s idle |
| Blaxel | Firecracker since its "Mark 3.0" runtime (vendor blog) | Standby after seconds, about 25 ms resume (vendor, unverified) |
| Modal | gVisor by default; a full-VM runtime was added in SDK 1.6.0 ([docs](https://modal.com/docs/guide/sandbox-networking), documented) | No pause |
| Northflank | Kata with Cloud Hypervisor; gVisor for GPUs ([Upstash survey](https://upstash.com/blog/ai-agent-sandbox-providers-compared-2026), secondary) | Scale to zero |
| Daytona | Containers by default, with Linux and Windows VM classes ([docs](https://www.daytona.io/docs/en/isolation), documented). An academic study found its runner uses runc in privileged mode ([arXiv 2606.08433](https://arxiv.org/html/2606.08433), Jun 2026) | Stopped sandboxes pay disk only |
| Cloudflare Sandbox | A container inside a VM (secondary) | Sleeps when idle |
| Morph (Infinibranch), boat.dev | Hypervisor not published. Morph claims snapshot and branch in under 250 ms; boat sells persistent Ubuntu VMs (documented that it is unstated) | |

The same arXiv study found that Firecracker and Cloud Hypervisor each published escape-class CVEs in 2026. A microVM is a boundary that needs patching, not a free one.

- **What carries over to `lease`, and what does not.**
  - The kernel boundary does not carry over. On Edo's machines the agents already are the user (on OVH with passwordless sudo, per lane C), and a microVM around their Postgres protects nothing an agent cannot already reach (inferred).
  - The idle model carries over: scale to zero with a cheap resume. That is what the Mac VM lifecycle in §4 and the `pg` template clone in `ideal-design.md` already do.

## 4. The lifecycle question

**Mac: event-driven, with a 10-minute grace. Not always up.**

Demand is bursty. Lane A counts Docker in 39 of 498 sessions, on 15 of 33 days. The 29 Nov timeline across all four Claude homes has 631 daemon-needing commands on 37 of the 50 days it spans (measured). I replayed that timeline against stop-after-grace policies (`scratchpad/runtime-work/grace_sim.py` and `grace_sim_hold.py`, rerunnable). Two proxies bound the demand: each Docker command alone (lower), and each session holding the VM from its first to its last Docker command (upper).

| Grace after last release | Cold starts in 50 days | VM up (hours) | Agent waiting at 17 s per start |
|---|---|---|---|
| 0 | 103 to 581 | 4 to 65 | 29 to 165 min |
| **10 min** | **93 to 156** | **38 to 81** | **26 to 44 min (43 to 72 s per day with demand)** |
| 30 min | 81 to 114 | 82 to 110 | 23 to 32 min |
| 60 min | 73 to 87 | 130 to 148 | 21 to 25 min |
| Always up | 1 | about 1,200 | 0 |

These are inferred from measured timestamps. The upper proxy is closer to how leases will hold the VM.

- **Why not always up.** Under VZ the guest's memory footprint only grows until the VM stops. Freed guest pages and page cache stay charged to macOS (documented and independently measured, §2). A 16 GiB VM left up 1,200 hours will sit near its high-water mark for most of them. That high-water mark is a guess, because no idle footprint was measured. Stopping is the only reclaim Colima has.
- **Why a grace.** Zero grace thrashes on agents that work in rounds: 17 sessions started Colima 2 to 10 times, one restarted 4 minutes after stopping (measured, docker.md F9). Past 10 minutes, each extra hour of uptime saves only a few starts.
- **Precedent.** Docker's own default is the same shape. Resource Saver stops the VM after 5 minutes with no running containers, keeps the disk, and wakes on the next command (documented). The agent clouds pause after seconds to a minute (§3).
- **A cheap improvement.** `lease get` starts the VM in the background as soon as a recipe declares a Docker need, so part of the 17 s overlaps the lease's other steps (inferred).

**Where this flips.** If the Mac's runtime returns memory while running (OrbStack today, Docker VMM in Beta, Colima's `krunkit` VM type once krunkit ships libkrun 1.19.8 or later), the main cost of staying up goes away. Then a grace of hours, or always up, is the better trade, and only battery and idle CPU remain. Re-run the simulation and measure the idle footprint before changing it.

**OVH: no change of runtime and no VM lifecycle.**
- `dockerd` is a daemon on the host kernel. A stopped container costs only its disk, and a running one is a cgroup that `docker rm -fv` frees at once (documented by kernel and Docker semantics). Keep `docker.service` up, so no start cost ever lands on an agent.
- **Recommended (accounting):** pass `--cgroup-parent=lease-docker.slice` on containers `lease` creates. With the systemd cgroup driver, the value must be a slice name, and it defaults to `system.slice` ([dockerd ref](https://docs.docker.com/reference/cli/dockerd/), documented). One `memory.current` then covers all leased containers, beside T3's agents slice.
- **Optional (cap):** a `MemoryMax` on that slice needs one root drop-in. That is the same "prove need first" call `ideal-design.md` §6 makes for `lease.slice`. Edo decides.
- **Not recommended:**
  - **Rootless Docker.** It protects only against a user who cannot escalate, and `edo` has passwordless sudo and is in `docker` (lane C, measured). It costs a second daemon and image store (inferred), slower user-mode networking, and no source IP by default ([rootless troubleshooting](https://docs.docker.com/engine/security/rootless/troubleshoot/), documented).
  - **Podman with quadlets.** It solves service supervision, which `lease`'s systemd units already own. Testcontainers does not actively test it.
  - **nerdctl.** It has no Docker API socket, so it cannot serve Testcontainers or Compose (inferred).
  - **Firecracker.** It needs `/dev/kvm` read-write, so `edo` would need the `kvm` group, plus a jailer in production ([getting started](https://raw.githubusercontent.com/firecracker-microvm/firecracker/main/docs/getting-started.md), documented). Nothing measured needs it.

**When a microVM per workload is worth it** (inferred from §3 and the vendors' own framing):
1. The code is untrusted, or belongs to another tenant.
2. A workload needs its own Docker daemon without host privileges (the Docker Sandboxes case).
3. You need to snapshot and fork a running memory state for sub-second resume (E2B, Blaxel, Morph).

None of these is in lane A's evidence.

On gVisor: it costs most on syscall-heavy and small-operation workloads, such as Redis-style requests and static file serving ([gVisor performance](https://gvisor.dev/docs/architecture_guide/performance/), documented). Postgres tests and `pnpm` builds are in that class (inferred), so it is a poor fit here.

## 5. Flip conditions, concretely

1. **Mac → OrbStack.** Trigger: a measured agent wait at the 10-minute grace above about 2 min per demand day, or Edo choosing always-on. OrbStack's documented memory return and about 2 s start would remove the lifecycle entirely for $96 per user per year. Check first with one day of OrbStack's measured idle host footprint, plus eve's DB suite and one compose recipe through `DOCKER_HOST`. Cost: it is closed source and single-vendor, and has one engine (no private sized VM; size it large instead, since unused memory comes back; inferred).
2. **Mac → Lima directly (same VZ VM, no Colima layer).** Trigger: Colima breaks on macOS 27, or goes another release cycle without fixes. Lima is CNCF Incubating, released on 6 Nov 2026, and is what Colima wraps. `lease` would call `limactl` with the `docker` template and read the socket path itself (inferred).
3. **Mac → Docker Desktop.** Trigger: a Testcontainers or Compose behaviour that differs on Colima and costs real time. Docker Desktop is the only actively tested Mac runtime, it is free for a small business, and Resource Saver gives the same on-demand lifecycle built in. Costs: one VM only, and a GUI app with a known 4.100 regression. It also has a licence cliff at 250 employees or $10 M revenue.
4. **Mac → Colima `--vm-type krunkit`.** Trigger: a krunkit release built on libkrun 1.19.8 or later that enables the free page return mode. Colima then keeps its interface and gains memory return. Re-run §4 after the switch.
5. **Mac → Apple `container`.** Trigger: a Docker Engine API, native or a Socktainer with Ryuk and Compose. It fits "one VM per workload, freed on removal" best, but today it fails the Docker API need that Testcontainers, Compose and CI images have.
6. **Smaller than any switch.** Most Mac Docker demand is Postgres 16 with pgvector (23 sessions, docker.md §1). A native Postgres 16 with pgvector on the Mac, through `ideal-design.md`'s `pg` provider, would remove most VM starts outright (inferred). This is the cheapest lever on cold starts. Whether to install it is Edo's call (the fences forbade installing it here).

## Gaps

- No measured idle host footprint for a running Colima VM on this Mac, and no unloaded Colima cold start. The 17 s median was taken at load 35 to 61.
- Most 2026 Mac start-time and memory figures are secondary blogs without methods. Only Docker's 3 to 10 s wake, Mainardi's file-I/O runs and the nagstaku memory measurements state a method.
- No primary source rates stability under many parallel containers for any Mac runtime.
- The grace simulation uses Docker command timestamps. It cannot see containers that sat idle between commands, which is why both proxies are given.
