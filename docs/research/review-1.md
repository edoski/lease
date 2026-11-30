# Review 1 of `docs/design.md` (30 Nov 2026)

Goal: break the design of `lease` before anything is built. The reviewer read the design, `AGENTS.md`, the brief's rulings, the recipes, lane A, lane D, E1 to E6, and eve's `origin/dev` (`7727c9b3b`) and gtm's `origin/main`.

**VERIFIED** means confirmed in code, in the design's own text, or by a run on Edo's Mac (macOS 27, 30 Nov). **INFERRED** means reasoned from those facts. Findings are ordered hardest first within each severity.

Counts: 2 blockers, 14 majors, 10 minors.

## Blockers

### 1. A daemon restart deletes a database that a running test is still using (blocker, VERIFIED in the design text)

`State.Calls` holds "live connections only" (§2). `call:<id>` is Active only "while the `lease run` connection is open" (§2.3). Calls, `HeldByCall` holds, call ports and the quiet grant are not journaled, so I13 ("daemon restarts touch nothing") does not hold for any of them.

1. An agent runs `lease run test-db -- vitest …`. The recipe makes a lease owned by `call:X` (or held by `HeldByCall{X}`).
2. The daemon crashes, or restarts for an upgrade. The CLI's socket hits EOF.
3. The restarted daemon replays the journal. The call `X` is unknown, so `call:X` reads Ended and the hold is gone.
4. `want` gives Delete, so the lease sheds (Postgres stops), the second read is again Ended, and the lease is deleted. vitest is still running if the CLI did not kill it. If the CLI kills `cmd` on EOF instead, every agent's test run on the machine dies with the daemon.
5. The same restart frees the call's `--ports` claims, so a later `get` can be granted a port that the running command has bound. It also drops `QuietHeld`, so a second quiet request is granted while the first bench is still running.

**Fix:** journal each call with its command's `ProcHandle` (one record, no fsync). Answer `call:` like `pid:`, by whether that process is alive, not by the connection. Have the CLI reconnect and re-attach after EOF while `cmd` runs. On a real EOF, kill the call's marked processes first, then drop its holds.

### 2. Stage 1 deletes `resume.ts`, the file that makes a shed keep data (blocker, VERIFIED in code)

§5.4 and §9.1 list `resume.ts` as "agent coordination" to delete in stage 1, taking lane D's list of 637 lines as given. `resume.ts` is eve's stop and resume state, not coordination:

- `markStopped` and `wasStopped` (`stopped.json`) are the marker E5 measured: without it, `up` "starts clean" and deletes threads, sign-ins and blobs.
- `readLastPorts` and `writeLastPorts` (`ports.json`) are why E3 saw 0 of 30 port moves.
- `seededSoFar` (`seeded.json`) stops a resumed `up --seed` from reseeding.

Scenario: stage 1 lands. A thread settles, so its sandbox lease sheds and runs `pnpm -s sandbox stop`, which now writes no marker. The thread reopens, `get` resumes, and eve's `up` starts clean. The data that the graceful-stop hook exists to keep (§2.2, E5) is lost at every shed, and ports move at every resume (F4). The Academy runs the same path: `academy down` calls `cli stop` (`academyStack.ts:588`) and `academy up` resumes instance 0, so the next pin bump changes production behaviour.

`strayInstalls.ts` is misfiled the same way. It refuses an `up` with a stray pnpm install, after the 24 Nov "Malformed source PDF identity" incident. Nothing in `lease` replaces it.

**Fix:** move `resume.ts` and `strayInstalls.ts` to the "Keeps" column. Before deleting any other file, re-derive the agent-only list from what each file does, not from its name.

## Majors

### 3. Restarting a degraded launcher kills it without its stop hook, so eve wipes its data (major, VERIFIED from the design table and E5)

§2.2 has `Degraded`, `Failed` → `Starting{first not up}`, where "each step's leftovers are killed before it restarts". For a `leaves = true` job (eve's `up`, `practice up`, gtm's `up`), restarting the step means killing every service and rerunning the launcher.

1. eve's `fake-resend` dies. The lease becomes `Degraded`.
2. The agent's next `get` restarts step `up`. The daemon kills the 22 surviving processes without running `stop`, then reruns `up`.
3. `stopped.json` is missing, so eve starts clean and deletes `home/`, logs and blobs (E5, case b).

**Fix:** to restart a launcher step, rerun the launcher without killing its leftovers (eve's and gtm's `up` already converge on a running root). Kill leftovers only when the rerun fails. Where a recipe declares a `stop` hook, run it before any kill.

### 4. A change in a job's inputs restarts a server under another holder's running test (major, VERIFIED in the design table)

The row `Starting, Ready | a job's Inputs hash changed, seen at use | Starting{that job} | rerun it and every later step` fires on any use, including a holder's.

1. Holder A runs `lease run dev -- pnpm playwright test` with call hold `HeldByCall{A}`.
2. The owner edits `drizzle/0042.sql` and runs `lease get dev`.
3. The job's input hash changed, so the migration job reruns and every later step restarts, including `next`. A's Playwright run loses its server mid-test.

Rule 6 ("teardown yields to use") does not cover a restart that another use triggered.

**Fix:** rerun on an input change only when no other call or holder is live. Otherwise serve the lease as is and print `WARN=<job> inputs changed; rerun when free`.

### 5. One wrong `ended` answer refuses new leases for the owner forever, and the second read does little (major, VERIFIED in the design text, plus INFERRED)

- `State.Ended` stores "every URI ever read as Ended (I6)", and I6 refuses new leases for such a URI. A single transient misread journals `ended-seen` and blocks the active thread from making any new lease for good. That contradicts "a transient misread costs one shed and no data".
- For a lease that is already shed, which is the usual state of a settled thread, `Shed{0}` plus Ended goes to `Shed{Epoch}`, and the confirm is asked at once. The two reads are milliseconds apart, so any misread that lasts longer than a few milliseconds deletes data.
- Edo's decision 4 makes "settled with its worktree removed" Ended. `lease-owner/1` allows `ended` only when it is irreversible, and that state is not: a settled thread can be reopened, and a worktree can be handed off.

**Fix:** write `State.Ended` only when a delete commits, not on the first read. Have `lease-t3` answer `ended` only for archived or deleted threads. Keep the settled thread with its worktree removed at `dormant`, so it is shed and never deleted.

### 6. A start that never becomes ready blocks quiet, template waiters and the idle exit forever (major, INFERRED)

The design has no start deadline, because there are "no timers anywhere". A proc that stays alive but never passes `ready` (gtm `--dev` has run past 600 s twice, lane A F11) keeps its lease in `Starting` indefinitely. `Starting` counts as shared work (§4.4), so every `--quiet` request waits forever. The waiters of a template build stay in `Starting` behind a hung builder. The daemon never exits.

**Fix:** a per-step `ready_within` in the recipe, defaulting to the `--max` of the `get` that started it. When it expires, the step goes to `Failed`. That is a bound on one operation, not a lifecycle timer.

### 7. Leases of ended owners can leak for as long as the daemon runs (major, INFERRED)

An owner is re-asked only on a `changed` hint ("a hint only") or at the next activation. On a busy machine the daemon never idles, so activation rarely happens. A missed WAL hint (a checkpoint that resets the WAL, a restart of `lease-t3`, a source that died and reports Unknown) leaves a Ready lease of an archived thread running indefinitely. That is F3 again. L1 assumes "the sources answer", but nothing asks them.

**Fix:** re-ask the phases of all live leases' owners in one batch on every CLI connection and after every state change. That stays event-driven and costs one RPC.

### 8. On macOS a held port blocks no other binder and makes connections hang (major, VERIFIED by a run)

§6 holds a down step's port by binding `127.0.0.1`, `::1` and the wildcard with no reuse flags, so that "a connection to a shed lease is refused at once". Measured with Python sockets and `node` on this Mac:

- Binding `0.0.0.0:P` and then `127.0.0.1:P` in one process with no flags gives `EADDRINUSE`. The reverse order does the same for the wildcard, so the three-way hold cannot be made.
- With the wildcard or the loopback held, Node's `listen` succeeded on `127.0.0.1`, `::` and `::1`, because libuv sets `SO_REUSEADDR` and BSD allows the more specific bind.
- `connect` to a bound socket that is not listening **timed out after 2 s**. With nothing bound, it was refused in 0.00 s.

So the hold neither protects the port nor gives the fast refusal, and stage 1's check "a shed port refuses" will fail on the Mac.

**Fix:** drop the hold on macOS and keep I7 in the reducer, I8's listener check and the move with a `WARN` at resume. On Linux, keep the hold only if U2 shows it is worth having.

### 9. Killing Postgres in a delete path leaks SysV shared memory, and the Mac has 32 segments (major, VERIFIED by a run)

`kern.sysv.shmmni` is 32 on this Mac. `ipcs -m` shows 13 segments, 8 of them with `NATTCH 0`, against 5 live postmasters: leaks from clusters that were already killed. PostgreSQL keys its segment by the data directory, so a deleted cluster's segment is never reclaimed. Every SIGKILL path in the design leaks one more: `lease rm` ("kill the unit first"), a grace that expires, and L2's destruction after a crash. About 19 more such deletes and every new cluster on the Mac fails at start with `could not create shared memory segment`, including clusters that are not leased. Lane A listed "cleanup of its own semaphores" as required provider knowledge, and §5.1 drops it.

**Fix:** have `pg` delete send `INT` to the postmaster and wait. If that fails, read the segment key from `postmaster.pid` before `rm`, check that `NATTCH` is 0, and `ipcrm` that one id (identity verified, as I3 requires).

### 10. eve's `--launchd` heal job brings killed processes back after a shed or delete (major, VERIFIED in code)

The design says `lease` contains `academy up` "like any launcher's daemons" (§9.2). `academy up --launchd`, which Edo's review stack uses (lane D), registers a launchd job with `StartInterval` 120 (`academyStack.ts`, `healLabel`). It also leaves a marker that makes later `up` calls rerun under launchd. Those jobs are launchd's, not descendants of the lease.

1. The lease sheds and kills the stack.
2. Within 120 s, `academy heal` restarts it with the lease's `TMPDIR` (`LAUNCHD_ENV_KEYS` carries it).
3. After a delete, the restarted processes run against a removed folder, and the job stays loaded in launchd for good.

**Fix:** under `lease`, `--launchd` has no purpose, since lease's units already survive a T3 restart. Have eve's recipe path refuse `--launchd`, or have the stage-1 eve change drop it. Add launchd jobs whose environment names a lease folder to `lease doctor`.

### 11. `lease run <recipe>` does not say whether a database lease is per call or per owner (major, VERIFIED in the design text)

§4 says test databases are "made, used and deleted in one call". The table in §4.1 says only "a recipe with no long-lived step is made per call". `test-db` has a long-lived step (`postgres`), so it becomes the caller's named lease and is shared by every `lease run test-db` in the thread. Two runs in parallel in one thread (two background Bash calls, or the parent and a helper without the stamper) share one cluster. eve's `prepare.postgres.test.ts` runs `DROP DATABASE IF EXISTS … WITH (FORCE)` on fixed names (verified), so one run drops the other's database mid-test. That is the exact failure the per-lease cluster was chosen to prevent.

**Fix:** make `lease run <recipe>` create a lease owned by `call:` for every recipe unless `name=` is given, and say so in the table and the skill.

### 12. The client API cannot express eve's existing verbs or recover after a resume (major, VERIFIED in code and in the design text)

- `need` takes `{kind, params}` with no name, so it is not idempotent. After a shed, "the sandbox's own step restarts and asks again", which makes a second cluster and leaves the first one's data under a handle the sandbox no longer has. The only way to remember handles is the registry that stage 4 deletes.
- No method lists what was `Added`, so a sandbox's `status` cannot see its procs.
- No method stops or restarts a recipe `proc`. eve uses `restart web|server|api|fake-eve` (the fixer's `sandbox.sh`), `park server web` and `restart api` (`academy up`). In stage 4 those services are recipe steps that `spawn` cannot touch, and §12 rejects a `restart` verb.

**Fix:** make every method idempotent by `name` (`need` included). Have `hello` return the current `Added` set by name. Add one method, `step {name, action: stop|start|restart}`, limited to the caller's own lease. That makes six methods.

### 13. `lease exec` commands outlive the agent's call and escape the memory cap (major, INFERRED)

§6 has the daemon spawn `exec` into `lease.slice`. "What it leaves running joins the lease." When the Bash tool's limit kills the CLI, a `lease exec sandbox -- pnpm -s sandbox scenario …` keeps running in the lease, unseen. The agent retries, and two copies run (F2 and F9). On OVH it also runs outside T3's memory cap. That is the very reason §12 gives for keeping `lease run` in the caller's tree.

**Fix:** tie the exec's own process tree to the connection. On EOF, kill the exec's tree (its root and its descendants by stamp) and keep only what was spawned through the client API. Pass stdio by `SCM_RIGHTS` and say so in the design.

### 14. Stage 2 needs the same no-systemd backend that §9.2 rejects for production (major, VERIFIED in code)

The fixer box is `FROM node:24-bookworm` with `tini` as PID 1 (`scripts/fixer/box/Dockerfile`), so there is no systemd user manager and no socket activation. §9.2 rejects `lease` in production because "Railway containers have no systemd, so it would need a third platform backend". Stage 2 builds exactly that, and the design does not say what starts the daemon there. The box also runs two sandboxes as two users (`fixer-tests`, `fixer-judge`), so there are two daemons with the same port band. Every user switch starts from `env -i`, which drops `LEASE_OWNER`. `sandbox.sh read` refuses any path outside `$HOME/.local/state/amoreg-eve-sandbox/`, which breaks once the state home moves to `~/.lease/<key>/home`.

**Fix:** state stage 2's real scope (a Linux backend without systemd, an explicit `lease daemon` started by `run.sh`, one daemon per user with disjoint bands, the `sandbox.sh` and `guard.ts` changes) and size it. Or keep the fixer on its own mechanism until stage 3 separates it.

### 15. Stages 1 and 2 change code that the Academy runs before the parity harness exists (major, VERIFIED in lane D and in code)

Lane D measured that `academy up` executes `owner`, `inventory`, `resume`, `startSlots`, `memory`, `strayInstalls` and `checkoutDrift` (about 450 executed lines). Stages 1 and 2 delete them from shared code. The parity harness is a stage-3 deliverable. `practice/` changes almost daily (12 commits since the pin), so either the Academy pin freezes for the length of stages 1 to 3, or a bump ships without the harness. The fixer's `bench.sh`, the only pre-merge check in stages 1 and 2, measures timing. It does not cover `status`, `doctor`, `world` or stop-and-resume behaviour, which the fixer's judge and guard use.

**Fix:** reorder. Build the harness and separate production's runtime first (stage 3 as stage 1), then delete from the dev sandbox. That is subtract after separate, with every step proven.

### 16. Stage 4's gate depends on teammates installing Edo's private tool (major, INFERRED)

Stage 4's check requires that "every user of the dev sandboxes (agents, the fixer, teammates) has `lease`". `lease` is private (`edoski/lease`), and the brief's ruling says "agents only, no human surface". Teammates running `lease setup` and `lease get sandbox` by hand is a human surface. It also makes Amoreg's eve depend on a personal repo, and agents cannot verify the check.

**Fix:** either keep a lease-less self-grant path in eve's dev sandbox for humans (lane D's Option 3), or get Edo's explicit ruling that eve's dev sandbox requires `lease` for everyone.

## Minors

17. **macOS membership has blind spots, and closure can override a call mark (minor, INFERRED from E1).** An Apple binary (`sh`, `bash`, `sleep`, `tail`) left behind by a launcher that exits is invisible: its environment is unreadable, its parent becomes launchd, and its group leader is itself or dead. It leaks, and the daemon can exit idle while it runs. Rule 4's closure also makes a `lease run` command started inside a lease member resolve to that lease (its parent's mark), even though its own `TMPDIR` names the call. **Fix:** a readable `TMPDIR` mark always beats the closure. Remember every stamp seen while its parent was alive, and journal stamps at `Ready`.
18. **The mark captures shared daemons that a member happens to start (minor, INFERRED).** `watchman`, `git fsmonitor--daemon`, `gpg-agent` and `colima` inherit the lease's `TMPDIR` or cgroup when a member starts them on demand, so a shed kills a service other work is using. That is F1 and F5, caused by `lease` itself. **Fix:** a machine-config list of shared-daemon executables that membership skips, shown by `lease why`.
19. **A ready `get` will not fit 10 ms (minor, VERIFIED in part by a run).** I8 runs `ListenerOf` on every reuse. A libproc scan of every socket fd on this Mac (1,526 pids, 1,325 sockets) took 7.6 to 9.0 ms in Python at load 3.6. Add 3.6 ms of Go start and the content hash of job `Inputs` at every use (eve's seed sources). **Fix:** check only the members' own fds for the port, and cache input hashes by mtime and size.
20. **`get <recipe>` during `Deleting` contradicts I7 (minor, VERIFIED in the design text).** §2.2 says it makes a new lease. I7 says a deleting lease keeps its (owner, name) until the delete ends. **Fix:** give the new lease a fresh key and transfer the name at commit time.
21. **`Shedding{i, Resume}` leaves the stopped step's state undefined (minor, INFERRED).** If step i's `stop` hook ran but `Runs[i]` still reads `JobDone`, the resume skips it and reaches `Ready` with nothing listening. **Fix:** mark the step down as soon as its stop hook returns.
22. **Project names leak into the platform and the recipes (minor, VERIFIED in the design text).** `lease.slice` is defined as "a sibling of `app-t3code.slice` with the same `CPUWeight=10`", which puts T3 in the platform layer. Recipes are read only from a git top level. gtm's recipe points `IRIS_SEED_CACHE` outside the lease folder, which breaks rule 1, and five parallel leases then write one cache. **Fix:** put the weight in machine config, and add a `share` dir class or accept the stage-1 exception explicitly.
23. **`docker-api` is ahead of its evidence (minor, VERIFIED by grep).** No repo under `~/dev` uses Testcontainers, and pronta's recipe uses `container`, not Compose. The one real Docker API user, eve's `--inspector-docker`, is not mapped and still assumes Colima. **Fix:** drop `docker-api` and `socktainer` from stage 1, or justify them with `--inspector-docker` and map it.
24. **Owner identity can be copied (minor, INFERRED).** `LEASE_OWNER` is supplied by the caller. A parent agent that replays a helper's stamped command line acts as that helper, and `lease rm` takes it. The stamper keys on the word "lease", so a package script that calls `lease` gets the thread as owner instead of the agent. **Fix:** derive the owner from the peer's process ancestry where the platform allows. At least refuse `stop` and `rm` when `LEASE_OWNER` disagrees with `T3CODE_THREAD_ID`'s tree. Read the peer with `LOCAL_PEERTOKEN` or `SO_PEERPIDFD`, so a reused pid cannot match.
25. **Replaying a journal of inputs through a newer reducer gives a different state (minor, INFERRED).** "A journal replays through the reducer for free" holds only within one release. **Fix:** journal resulting states (a redo log), or snapshot at every upgrade.
26. **gtm's fixed port is only a mutex (minor, VERIFIED in the recipe).** `workos = { fixed = 5173 }` is never passed to gtm's argv or env, and nothing probes it. gtm binds 5173 itself. **Fix:** probe `tcp:workos` in the step and check I8 on it, or document that it is a mutex only.

## What holds up

The central idea survives this review: `lease` grants a folder, ports, a mark and a unit, and never wraps the runtime. So do the pure reducer with a fake platform, the `TMPDIR`-plus-closure mark (E1), scopes in a per-lease slice (E2), packaged Postgres with I9, and the separation of production.

The blockers are local. Finding 1 needs one journaled record per call. Finding 2 is a correction to the file list.

Verdict: **build after fixes.** Fix 1 and 2 before U1. Fold 3 to 13 into the reducer's and the platform's specs, so the DST and the real-OS suite check them. Re-plan stages 2 to 4 around 14 to 16.
