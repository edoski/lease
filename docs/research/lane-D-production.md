# Lane D: production safety, and whether the Academy split is required

Goal: find what the ideal `lease` needs from production, and keep Railway (the Academy), the academy-dev droplet and the cloud fixer running exactly as today unless a change is proven better.

**Verdict: the split is NOT REQUIRED. As a whole-host split it is NOT WORTH IT.** The production gains a split would bring can be had from two small in-place changes, each proven on a local container first. What the ideal `lease` does need is a *resource-grant seam* in eve's sandbox and practice host (Option 3 below), which production can adopt or ignore.

Sources: eve `origin/dev` `b3538e30f` (30 Nov 09:17) and the Academy's pin `EVE_SHA=5275c246b` (28 Nov, #1710; `deploy/railway/eve.env`), 181 commits apart, 12 of them in `apps/server/scripts/sandbox/`. amoreg-academy `origin/main` `593a8474`. The Academy's own evidence is in `~/dev/amoreg/reports/academy/` (`railway-usage-2026-11-28.md`, `warm-pool-study-2026-11-28.md`, `railway-hosting-trial-2026-11-24.md`). Scripts are in `scratchpad/laneD/` (`graph.py` builds the static import graph from `git show`, and `fnclosure.py` gives the function-level closure). Nothing was started, stopped or changed.

## 1. What production and the fixer run from eve's sandbox code today

### 1.1 Entry points (measured, read from the kits)

| Runtime | Calls into eve's sandbox code | Pinned? |
| --- | --- | --- |
| **Academy on Railway** (`deploy/railway/Dockerfile`, `kit/start.sh` → `kit/stack-up.sh`, `kit/deploy.sh`, `kit/down.sh`, `kit/publish-courses.sh`, `kit/sandbox-logs.sh`) | `pnpm -s sandbox academy up --instance 0 --lean --academy-jwks … --content … --host-flag=--pools/--idle=15m/--memory-budget/--public-base/--academy-origins[/--pool-hours/--pool-idle/--broker-token-file]`; `academy down --instance 0` (SIGTERM and heal); `academy-env --instance 0` (non-production `down.sh` and `publish-courses.sh`); `node scripts/sandbox/cli.ts practice lesson build --track …` (deploy); `import { codeFingerprint } from ./apps/server/scripts/sandbox/practice/builds.ts` (deploy) | Yes, `EVE_SHA` in `eve.env`, plus per-lesson pins |
| **academy-dev droplet** (`deploy/academy-dev/remote/stack-up.sh`, `deploy-root.sh`, `heal.sh`, `follow-stack.sh`, systemd units) | the same `academy up --instance 0 --lean`, with `--live-eve`; the same `practice lesson build` and `codeFingerprint` | Yes, `deploy.sh` resolves an eve ref |
| **Cloud fixer** (Railway Sandbox VM, `scripts/fixer/box/{Dockerfile,provision.sh,run.sh,sandbox.sh,judged.sh,bench.sh}`) | `pnpm -s sandbox up --pg --api --findings-next --seed --instance 1`, plus `down/status/world/doctor/restart --instance 1` and verify-eve's `repro.mjs`, **twice**: the fix checkout as `fixer-tests` and the base as `fixer-judge`, each with its own home | **No.** An incident run uses main's sha, and a `#hawk` request run uses **dev's head**. The box's own scripts are taken from main's sha (`run.sh`) |
| eve's production server (`apps/server/Dockerfile`) | none. The image copies `apps/server` (so `scripts/sandbox` ships inert), and the CMD runs `src/bin.ts`. No `src/` file imports `scripts/sandbox` | n/a |
| incident-dispatcher, cron-worker images | none (they copy `scripts/fixer` only) | n/a |
| Edo's Mac review stack (`academy up` under launchd) and agents' `academy up` on the Mac and OVH | the whole of it. These are agent-machine users, not production | the review stack is a pinned checkout |

The academy↔eve contract is everything the kits touch (measured). It covers the verbs and flags above, `$XDG_STATE_HOME/amoreg-eve-sandbox/practice/host.json` (`ports.door`, broker port), `…/practice/pgbouncer/pgbouncer.ini`, the env var `AMOREG_PRACTICE_PGBOUNCER_SUPERVISED=1`, the log layout `amoreg-eve-sandbox/<sandbox>/logs/<file>`, `/_practice/tls-ask`, `pools.json`, and the `parseDuration`/`parsePoolHours` grammars, which `kit.test.mjs` and `pool-env.sh` mirror. Any eve change must keep all of this until the pin moves.

### 1.2 What `academy up` actually runs (measured, `practice/academyStack.ts`)

It spawns eve's CLI for `practice status|down|up --web built|template|build`. It runs `up --pg --api --seed` on **instance 0**, then `park server web` (`--lean`) and `restart api`, and calls `academy-env`. On a seed-cache miss it brings up a **builder sandbox, instance 98** (`down --wipe`, `up --pg --api --findings-next --seed`, `scenario …`, `down --wipe`). The long-lived processes are the practice host daemon (`practice/host.ts`), its minter, pools of copies (server ×3, api ×3, fakes ×1) on the practice Postgres cluster behind PgBouncer, and instance 0's domain sandbox (`bun --watch` API, fake-eve, fake-gateway, fake-resend, fake-blob, egress sink, its own Postgres cluster).

### 1.3 Import graph and lines executed

Static graph (relative imports, `import type` excluded) from the entry points, in lines:

| Loaded by | at pin | at dev |
| --- | --- | --- |
| `cli.ts` alone (every `pnpm sandbox …` call loads it; it statically imports nearly everything) | 22,445 (56 files) | 22,471 |
| `cli.ts` + `practice/command.ts` + `practice/academyStack.ts` | 38,184 (103 files) | 39,144 (105) |
| practice host daemon `practice/host.ts` | 23,545 (74 files) | 23,684 |
| `practice/builds.ts` (deploy's import) | 296 (2 files) | 296 |

The host daemon at the pin breaks down as **10,150** lines of `practice/` runtime plus **13,395** dragged in from the dev sandbox: machine arbitration 1,811, project lifecycle (Postgres, seed store, services, env) 4,014, seeds and scenarios 1,894, fakes, gates and other dev features 5,167, and 509 outside `sandbox/`.

**Mechanism actually executed** (function-level transitive closure from the called symbols, `fnclosure.py`; approximate, since it follows names and not runtime branches):

| Path | process | ports and locks | registry and ownership | seed store | Postgres | total mechanism-ish |
| --- | --- | --- | --- | --- | --- | --- |
| practice host and `practice up/template/build` | `processes.ts` 173 | `lock.ts` 137, `services.ts` `allocatePorts` and spawn specs 178 | `state.ts` 185, `context` 19, `target` 15 | `seedCache.ts` 419 | `postgres.ts` 441 | **≈1,770** (all files ≈1,766) |
| `cli up/stop/down/park/restart/scenario` (instances 0 and 98) | 330 | 137 + `services.ts` 910 | `state` 522, `inventory` 109, `owner` 70, `context` 84, `resume` 37, `target` 125, `startSlots` 60, `memory` 67, `strayInstalls` 26, `checkoutDrift` 30 | 419 | 884 | **≈3,900** of an 11,082-line closure; the host's set is a subset of it |

The mechanism files are **byte-identical between the pin and dev** (measured `git diff 5275c246b origin/dev`). Only `services.ts` changed (+6). So today the Academy runs the same arbitration agents run.

## 2. Five facts that decide the design

1. **Production depends on eve's mechanism no matter what** (measured). The practice host itself calls `waitForLock(portsLockOf…)`, `portsTakenByOthers`, `allocatePorts(freePort…)`, `spawnService/stopService`, `startPostgres`, `clusterRunning`, `shiftDatabaseDates` and `seedStoreFor` (`practice/host.ts` 583-594, `pgbouncer.ts`, `copy.ts`, `template.ts`). Since `lease` is banned from production, *some* copy of process, port and Postgres mechanism must live in production code. A split moves that copy. It cannot remove it (inferred).
2. **The fixer, not the Academy, is the binding constraint** (measured, then inferred). It runs eve's sandbox **unpinned** (dev's head for `#hawk` requests), **without lease**, with **two sandboxes at once** (`bench.sh` `two-up-idle`), as two users. So even after an Academy split, eve's dev sandbox must still run complete without `lease` on the fixer box. The split therefore does not let eve's sandbox shrink to a pure recipe. Any eve PR that makes `up` need `lease` breaks the next request run on merge.
3. **Instance 0 is dead weight in Academy production** (measured as RSS by the 28 Nov audit; dollars inferred there). With `ACADEMY_PRODUCTION=1` the site, the heal probe (`down.sh` uses `EVE_API`), the course publish and the broker all talk to eve's real API, while `production.sh` still sets a JWKS "for the sandbox the stack still runs beside the copies". The domain sandbox's processes held **0.91 GB**, plus a share of the second Postgres cluster's 0.46 GB, out of ≈4.1 GB average, which the audit puts at **$6–9 a month of the $45 idle** (13–20%). The copies use their own fakes pool and the practice cluster (`pgbouncer.ts` `startPracticeCluster`), not instance 0's (measured). The builder instance 98 is needed only on a seed-cache miss.
4. **Agent-machine arbitration runs in production and causes work there** (measured code, inferred effect). The practice host re-picks its ports on every start (`reservePorts` and `allocatePorts` against the shared registry), so the kits carry a "Caddy follows the practice host" loop: 22 lines in `start.sh` plus 21 in `edge-inputs.sh` on Railway, and the 27-line `follow-stack.sh` on the droplet. They also accept a window of up to about 2 s after each host restart in which "a press shows a blank copy" (`start.sh` comment). `up` also takes a start slot sized from the host's cores and checks free memory against 3 GB a sandbox (`memory.ts`, `MemAvailable` on Linux). Inside Railway's 24 GB / 8 vCPU cgroup those guards read machine-level signals. Whether `/proc/meminfo` there shows the host or the cgroup is unknown (guess). No refusal appears in the saved production logs I searched (measured, 25-28 Nov evidence folders).
5. **`origin/main` has no `practice/`, `memory.ts`, `startSlots.ts` or `strayInstalls.ts`** (measured). The Academy runs dev-lineage pins, and an incident run on the fixer runs main's older sandbox. Two generations of the sandbox are live in non-agent runtimes at once.

## 3. The ideal end state for agents' machines, and three ways to get there

On agent machines `lease` owns the cross-agent concerns: who holds which ports, admission (start slots, memory), ownership by agent or thread, orphan and stray reaping, and cleanup at release. Each repo keeps a **recipe**: how to bring its stack up inside the resources it is granted. The split question is what happens to the production copy of mechanism.

### Option 1: no split, `lease` wraps eve's CLI (today's v1 baseline)

- **Moved or deleted:** about 0 lines in eve, plus a pass-through of `lease`'s grant (instance and env, tens of lines).
- **Production executes:** byte-identical code, with the pin unchanged.
- **Duplicated:** on agent machines two arbiters run: `lease` and eve's own `lock`/`state` registry, `startSlots`, `memory`, `owner`, `inventory` and `strayInstalls` (≈640 file lines of agent-only guards, plus the ≈1.8k-line arbitration set). Their decisions can disagree: eve's per-home slot cap against `lease`'s admission, and eve's memory refusal against `lease`'s budget.
- **Why that may be acceptable:** production and agents face different problems. Production has one tenant and fixed demand, while agents bring many tenants and bursts. The duplication is real, but it sits on agent machines, not in production.
- **Proof:** none is needed for production (no change). The agent path is proven by `lease`'s own tests.
- **Cost:** eve's sandbox never shrinks to a recipe, so agents keep paying for the double layer.

### Option 2: split, the practice host becomes a standalone service

- **eve:** move the 10.2k lines of `practice/` runtime into its own package. Cut its 13.4k lines of dev-sandbox imports down to the ≈1.8k it calls, rewritten container-native: fixed ports from env, its own cluster init, and supervision by the container. Those ≈1.8k lines are a *second copy*, because eve's dev sandbox keeps its own for the fixer and teammates (fact 2). Template builds (seeds, scenarios, the builder sandbox) leave the runtime and move to CI as artifacts, the way `ci/inputs.sh` already ships eve's web builds. That makes CI a *new* lease-less runtime user of eve's sandbox (inferred).
- **amoreg-academy:** rewrite `stack-up.sh` (25 lines). Rework `start.sh`'s stack, heal, PgBouncer and Caddy-follow sections (≈100 of 256 lines). Change `deploy.sh`'s lesson build and `ci/inputs.sh` to ship templates. Change the droplet kit to match, and update `kit.test.mjs`.
- **Production executes afterwards:** a new runtime, without instance 0, without dynamic ports and without the agent guards.
- **Risk:** high. Every lifecycle path changes at once (start, heal, SIGTERM, deploy, lesson builds, pins on multiple eve commits). The copies' security model (users, tokens, CSP, TLS ask, broker) must be re-proven, and Edo's Mac review stack and agents' `academy up` must move with it.
- **Cost (guess):** 4-6k lines touched across two repos and one to two weeks of agent time, plus a parity campaign.
- **Gain:** the same as Option 3's production follow-ups below, plus a cleaner package boundary.

### Option 3 (recommended): a resource-grant seam, with no repo split

- **The change:** eve's `up` and the practice host take their resources as one explicit input from their caller: a port set or range, a state root and a memory budget. When no caller supplies one, a tiny built-in self-grant applies: probe free ports and use your own `XDG_STATE_HOME`, as the fixer and Railway effectively do today. On agent machines `lease` is the caller. On Railway, the droplet and the fixer box, the kit or `sandbox.sh` is.
- **Lines:** add ≈60-120 in eve (guess). Once every agent path goes through `lease`, delete the agent-only guards (`startSlots` 102, `memory` 117, `strayInstalls` 42, `owner` 114, `inventory` 150, `checkoutDrift` 45, `resume` 67 = **637 file lines**, measured), plus their `cli.ts` callers (`autoInstance`, `ownedByThisThread`, `leastRecentlyUsedOfMine`, ≈50-100, inferred). Keep `lock`/`state`/`processes`/`postgres`/`seedCache`: the practice host, the fixer and Railway need them to allocate *within* a grant.
- **Teammates:** decide per guard whether their machines (no `lease`, inferred) still need the memory or slot guard. If they do, keep it and drop only the T3-owner parts.
- **Production executes afterwards:** the same mechanism minus guards that never fire with a single tenant, which the harness below must prove.
- **Production follow-ups:** each is independent, each gated on the harness, and each moves only with an Academy pin bump.
  1. **Production mode skips instance 0** (audit rec. 6): `--lean` in production starts no domain sandbox, and builder 98 starts only on a cache miss. Saves 0.6-0.91 GB and $6-9 a month, about 13-20% of idle (inferred from the measured RSS). First prove nothing calls it: the minter, the JWKS and `publish-courses` in production.
  2. **Fixed host ports in the container,** granted by the kit. This deletes the Caddy-follow loop (≈43 lines on Railway, 27 on the droplet, measured) and the blank-copy window after a host restart (inferred).
- **Proof:** run the harness below at pin versus candidate. For the fixer, run `bench.sh` with `summarise.py` on a locally built fixer box at base versus candidate, *before* merge, because the fixer is unpinned.

## 4. A parity harness: local, never Railway

- **Image:** `docker build -f deploy/railway/Dockerfile` of amoreg-academy, run under Colima with `--memory=24g --cpus=8`, which are Railway's measured limits (`memory.max` 24,000,000,000, 8 vCPU). Give it a named volume at `/opt/amoreg-academy`, and no egress except two sidecars: MinIO as the bucket, loaded by `ci/inputs.sh` with eve's `<sha>.git.tar.zst` and `<sha>.web.tar.zst` and the content release, and a stub "eve API" with `/api/v1/academy/me`, broker claims with the fixed token, practice-end posts and course publish. Run two modes: `ACADEMY_PRODUCTION=1` against the stub, and `0` (trial).
- **Arms:** before is the pin `5275c246b` with academy `main`. After is the candidate eve sha (through `eve.env`) and the candidate kit. Run each arm three times.
- **The same requests:** eve's `practice/soakDriver.ts` (built so "the two arms compare"), `academy measure` (claim policies), and the trial's `railway-soak.mjs` and `railway-proof.mjs` pointed at the local container. Response bodies are compared after eve's practice parity masks (`parityMasks.ts`, `parityText.ts`).
- **The same lifecycle, scripted:** cold start to `health ok`. A second start on the same volume fetches nothing. `kill -9` the practice host, then time the heal loop's recovery and count its restarts against the 3-an-hour cap. Stop the container with SIGTERM, then check `stack_down` leaves no live pids, no `postmaster.pid` and no copy databases. Close a copy after 15 minutes idle, end a practice through `/end`, follow the pool-hours on and off, and check a lesson pinned to another eve commit.
- **The same resources:** sample `snap.sh` every 5 s: cgroup `memory.current`/`memory.stat` (anon, file, kernel; Railway bills the whole cgroup), RSS by process role, CPU-seconds, the process tree, listening sockets, `pg_stat_activity` counts, databases against live copies, disk by directory and log growth a day, and Caddy restarts. Use a 30-minute idle window and a 5-learner burst.
- **Pass:** identical request outcomes and lifecycle event sequences. Resource numbers within the arms' run-to-run spread, or lower with the cause named (for example "instance 0 absent: −0.9 GB").
- **Fixer:** `scripts/fixer/box/build.sh` locally, then `bench.sh` (cold and cached `up`, `two-up-idle`, one repro plan), at base and at candidate.

## 5. Verdict and evidence

**NOT REQUIRED.** The ideal `lease` needs eve's sandbox to *accept* granted resources, not to lose the practice host. A split cannot make eve's sandbox lease-dependent, because the unpinned, two-sandbox fixer still runs it without `lease` (fact 2). It also cannot remove production's copy of mechanism; it only moves it (fact 1).

**As a whole-host split: NOT WORTH IT now.** Its measurable production gains, about −0.9 GB and $6-9 a month (inferred) and no Caddy-follow, come from two small changes inside Option 3 at a fraction of the risk. Revisit only if the practice host must run on a lease-less runtime other than Railway, or must deploy on its own cadence apart from eve's pin.

## 6. In-flight work to build on or avoid

- `fixer/sandbox-levers`, `fixer/hawk-box`, `fixer/repro-runner`, `fixer/dispatcher-*`: stale 20 Nov branches, already landed squashed on dev (#1222 spend gate and stalls, #1223 repro runner, #1225 and #1264 Railway runner). Build on dev, never on these branches.
- `t3/academy-railway-resource-audit`: no commits, report only. Its rec. 2 (`--idle=15m`) and the log fixes (#1707) landed. **Rec. 6 (park instance 0 in production) is open and is Option 3's follow-up 1:** take it over, don't duplicate it.
- `t3/academy-warm-pool-study`: landed as eve #1709 and the kit's `PRACTICE_POOL_HOURS`/`IDLE`. Its PR 3 (record the learner's press wait) is the metric that tells whether a pool change hurt. Keep the pool code untouched by `lease` work.
- `t3/daedalus-ovh-recording-trial`: concluded that OVH can't record takes. Irrelevant to production, but it confirms agents run sandboxes on OVH.
- 25-29 Nov practice PRs (#1625 to #1716, plus the unmerged `t3/academy-parity-date-masks-partial`): `practice/` changes almost daily (12 commits since the pin). Any seam PR must rebase on them and leave `host.json` and the pool files intact.

## For the architects

- Production must run eve's sandbox and practice host with **no `lease`**. Its process, port, Postgres and seed-store code (≈1.8k lines executed by the host, ≈3.9k by `academy up`) stays in production code under every option.
- The **cloud fixer is unpinned** (dev's head on `#hawk` requests) and runs **two sandboxes as two users** without `lease`. An eve change that makes `up` need `lease` breaks it on merge, so prove it with the local fixer `bench.sh` before merge.
- The Academy is pinned (`EVE_SHA` 5275c246b). Nothing reaches it until a pin bump, so every production-facing change rides a separate, harness-proven bump.
- The academy↔eve contract is the verbs and flags of `academy up/down`, `academy-env`, `practice lesson build`, `builds.ts#codeFingerprint`, `host.json` `ports.door`, `pgbouncer.ini` and the `amoreg-eve-sandbox/<sandbox>/logs` layout. Keep all of it at any pin.
- Design `lease` to hand resources *to* a project runtime through one explicit grant (ports, state root, memory budget). Production and the fixer use a trivial self-grant, and `lease` never reaches inside the runtime.
- Only the agent-only guards (`startSlots`, `memory`, `strayInstalls`, `owner`, `inventory`, `checkoutDrift`, `resume`: 637 lines) are `lease`'s to absorb. Check teammates' lease-less machines before deleting `memory` and `startSlots`.
- The practice host's copy pools, PgBouncer, broker and minter are product mechanism, not agent resources. They are out of `lease`'s scope.
- Edo's Mac review stack and agents' `academy up` are agent-machine users of the practice host. A long-lived, human-reviewed host must coexist with `lease`'s grants.
- `origin/main` lacks `practice/`, `memory.ts` and `startSlots.ts`, while the fixer's incident runs use main. Two sandbox generations are live outside agent machines.
- Optional production wins, proven locally first and shipped apart from `lease`: no instance 0 in production mode (−0.6 to 0.9 GB, $6-9 a month, inferred), and fixed container ports (drops the Caddy-follow loop).
