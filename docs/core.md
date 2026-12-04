# The core and its simulation (unit L1)

`core` is the pure reducer of `docs/design.md` §2 and §3. `dst` drives it with a seeded schedule against a fake world. This note is what the executor (L2), the drivers (L6) and the owner source (L7) must hold to; the design stays the source of every rule.

## Checks

| Check | Command |
|---|---|
| 2,000 seeds, the teardown-race and misread schedules, recipe tests | `go test ./core/... ./dst/...` (`DST_SEEDS`, `DST_FROM`; `DST_SEED=<n>` reruns one with its trace) |
| Each guard of I1 to I20 and L1 removed fails a run on its own invariant: a seed for the core's and the executor's, the daemon's in-process tests for its own | `go run ./scripts/guards` (`-only I5`) |
| `core` imports no I/O package | `TestCoreImportsNoIO` |
| No project's name (`daedalus`, `academy`, `amoreg`, `eve`, `gtm`, whole words, any case) in a new line of the non-test Go sources or `skill/SKILL.md`; the lines that named one on 4 Dec are counted per file and the count only shrinks | `go test ./core -run TestNoProjectNames` |
| Every switch over a sealed interface is exhaustive | `go tool go-sumtype ./core/ ./dst/` |

A guard is an `if` in `core/`, `world/` or `daemon/` tagged `// guard:I<n>` (or `L<n>`, a liveness rule); a new guard gets a tag and a run that fails without it: a seed for `core/` and `world/`, a daemon test that reports `violates I<n>: …` for `daemon/` (`daemon/invariants_test.go`). Outside the core: I1 in the executor (records before effects: the simulation counts the records the reducer emitted against those the journal took), I3 and I14 in the daemon's folder removal and creation, I8 in its listener check, I3 in the group kill.

## The executor's contract (L2)

- `core.Reduce(s, in)` returns effects in order: call records, then per lease its record followed by its effects, then tombstones, `StopCall`s, replies, and at most one `AskOwners`. Append records in that order; when one says `Sync`, fsync before running anything after it.
- `core.QueueOf(e)` names where an effect runs: a lease's step queue, its client queue, or nowhere (run at once). Each queue runs in order, one effect at a time. A launcher's start waits on its own `spawn`, so client effects (`StartAdded`, a release's `StopAdded`) never wait behind a step.
- Each queued effect is answered by exactly one input: `StartStep` by `Started` or `StartFailed`, `StopStep` by `Stopped`, `DeleteStep` by `Deleted`, `RemoveLease` by `Removed`, `Lower` by `Lowered` (its `For`, a step or a client's need, as `Lower` named it), `CheckListeners` by `Checked`, `StartAdded` by `AddedUp` or `AddedFailed`, `StopAdded` by `AddedStopped`, `StartExec` by `ExecStarted`, `StopCall` by `CallStopped`.
- A get's `Reply` says `Reused` when its lease was ready as the get came (the waiter's `ReadyAt`, the lease's `Ready.At` then) and still is at the reply: nothing started for it, neither a job whose inputs changed nor a resume. The daemon prints `READY=reused` from it, else `READY=started <s>`.
- A `Reply` that fails carries `Refusal`: its `Class` (§4.1's exit code through `Class.Exit()`), the cause, and the lease, step or port its default next command names. A step's failure answers with the class its `Cause.Kind` maps to (`Cause.Class()`): `foreign`, `mismatch`, `unsatisfiable` and `stop-failed` keep theirs, every other kind is `start-failed`. A `Cause.Next` the kind or daemon set, such as `lease setup container` for a start with no engine, is the line's next command in place of the class's. `Lowered.Err` is the refusal the lowering gave, which a client's need is answered with as it is.
- `Stopped`, `Deleted`, `Removed`, `AddedStopped` and `CallStopped` carry `Err` (kind `core.KindStopFailed`) when something they stop may still run: a refused signal, processes that survive `KILL`, a stop hook's leftovers, a container the engine did not stop or destroy, a lease folder that does not go. Never answer success over a survivor, and never remove a lease's folder or `plan.json` while its processes may live: the core records success as nothing left.
- Every effect carries what running it needs, decided when the core emitted it; no effect running off the loop reads the state back, so it runs as decided even when the lease changed or went since. `StartStep` carries its expanded step, environment, working directory (`Cwd`: the step's cwd in the checkout, or the lease folder with no checkout), the checkout its job's inputs are hashed under, and `ReadyPort`, the port a tcp or http probe dials (0: it names no port). `StopStep` carries the step expanded as its start got it (as frozen when a template no longer expands: the stop must still run) with its hook's environment and `Cwd`; `StopAdded` the added proc and its environment; `StartAdded` its `ReadyPort`; `Lower` the needing lease's `Source`, `PATH` and `Login`. `DeleteStep` runs no hook and reads only its step's name, stop signal and run, so it carries nothing more. Effects are not journaled, so none of this is a stored format.
- Before starting an effect, ask `core.Stale(s, e)`; if true, don't run it and answer `Dropped{e}`. A started effect is never cut short.
- `StartStep` with `Restart` stops the step's members first (its stop hook first when `Hook`), except a converging launcher, which reruns over them. Without `Restart` the core vouches the step left nothing, so a proc or job start stops nothing; the simulation's fake does the same, and its oracle flags a start without `Restart` over live members of the step (`restart`). A template start always stops its step's members first. When that stop, or the kill after a failed start, fails, answer `StartFailed` (or `AddedFailed`) with kind `stop-failed` and spawn nothing over what survives: the core then records the step as one that may still run (`mayRun`, as `Recover` does for a start lost in a crash), so the cleanup or the next shed stops it and the next start is a restart, never a second copy. Every start is bounded by `Within` plus the hook; past it, stop the step's members and answer `StartFailed{not-ready}`. `StartExec` is idempotent by its mark. `StopStep` stops by mark, so it also covers what a start lost in a crash left.
- `RemoveLease` kills every member of the lease, destroys every object labelled with it, reclaims the SysV ids its runs recorded and removes `<root>/<key>` without following links. When the kill or an object's destroy fails it removes nothing more and answers `Removed{Err}`.
- A daemon start replays the last record per lease and call (tombstones remove) and calls `core.Recover(leases, calls, Observed{Alive, CLIs})`, then runs what it returns. A call's record lasts until its `CallStopped`.
- The CLI watch delivers `End` for any call whose CLI exits, including one already dead when its `Open` arrives.
- Requests carry `Now`; `--max` is the executor's timer, answered by `Expired`.

## For drivers and platforms (L3, L4, L6)

Destroy only through the core's identity rules: `ProcHandle.Same`, `DirMade.Same`, `core.Labelled` with `core.MarkLabel`. Marks are `core.TmpDir` and `core.CallTmpDir`. A kind's `Lower` (package `kind`) returns a `FrozenPlan` and the exact fields asked, as the kind names them (`kind.Asked`), in `Lowered`, or a `*core.Refusal` (bad params as `refused`, what the machine cannot give as `unsatisfiable` with the nearest request that works as its `Next`); the core refuses a mismatch: each asked field must equal the plan's `Resolved` field of that name (I9). The core knows no kind's field names.

## For owner sources (L7)

`AskOwners{Batch, Owners, Fresh, Outside}` is answered by `Answers{Batch, Got}`. An owner left out of `Got` is unknown. With `Fresh`, answer from the durable record, never a cache, and set `Answer.Fresh`. Answer `Ended` only when the durable record shows the owner closed. The record may reopen it, so the core deletes only on a second Ended read (I5), and a request from the owner voids an Ended read already held (below).

## Beyond the design's text

- A request from an owner voids an Ended read of it, stored or in a batch already in flight: a reopened owner's new lease would otherwise be shed before the batch its own request triggers (found by the teardown schedule, stage 12).
- `Checking` is the listener check (I8) in flight, `SheddingAdded` the added procs' stops, `Removing` the folder's removal. `Lost` is a run that may still run with no handle that names it: a start a crash cut, or a failed start whose kill failed. It is not up; a shed, a delete or the next start stops it first. `lease-journal/1` wrote these as `Starting{len(Steps)}`, `Shedding{len(Steps)}`, `Deleting{-1}` and runs with no key or handle (audit finding 12); its reader converts them.
- A shed and a failed start's cleanup walk the same way: the highest step that may still run stops next, added procs first. A step the core stopped is marked (`ExitInfo.ByLease`, a launcher back to `NotYet`), so the walk needs no cursor and also covers steps above one that was starting, as in an input rerun. `Shedding{Next}`, or `SheddingAdded`, names the stop in flight. `Failed` waits for its cleanup before a use or a shed goes on.
- A stop or delete can fail (audit finding 3). A failed stop marks nothing: the step reads as one that may run (a proc `ProcDown` with `ByLease` false, a job not live), the walk stops, and the lease is `Degraded{stop-failed}`, its waiters answered with the failure. A failed delete stays `Deleting{Next, Stuck}`: committed (I6), so never `Degraded`, as the audit sketched; nothing after it runs, so the folder, `plan.json` and ports stay. A failed call stop keeps the call's record, `Stuck`. `settle` never re-sheds a `stop-failed` lease, or each failure would issue the next stop at once with no timer between; `retryStuck` retries all three on an owner batch an outside event triggered, and `lease stop`, a use, the owner's `lease rm` and the next start (`Recover`) retry too. Outside events alone, since the daemon may never exit while other leases run.
- `Recover` records the step whose start was in flight as one that ran, so its leftovers are stopped, or restarted with the step's hook; a plain job's input rerun in flight keeps its old result, marked not current (found by L2's simulation).
- An input rerun is a restart of the job (its hook or convergence included); when its result changes, every later step restarts. A rerun dropped as stale leaves the lease as it was.
- `lease stop` is refused while anything holds the lease (§8, F12), like `lease rm`.
- The design's "`Shed{b}`, the epoch moved → `Shed{0}`" needs no code: every epoch move in `Shed` is a use, which resumes the lease, or a hold dropped, which only lowers want.
- A child of a need is the lease `<parent>.<alias>` of the same owner, held by the parent. The parent's delete commit deletes it when nothing else holds it, for a need step as for a client's need (found by E3: test-db's child stayed ready 39 minutes after its parent's `rm`).
- A client-spawned proc found dead at a daemon start marks the launchers stale, as its exit does, so the next use reruns them and they spawn it again (found by E3's review: the get answered ready without it).
- A daemon start holds every lease an open call's record uses: a crash may keep the call's record, written first, and lose the lease's hold, and the lease would shed under the call's command (found by the simulation, seed 7962).
- `stop` and `rm` are refused only while a holder still wants the lease: a hold by an owner read Ended, or by a call or lease that is gone, holds nothing.
- The exit of an added proc whose release waits on its stop is the one the release asked for: the lease stays as it is (found by E3: eve's `restart web` degraded the lease 1 time in 2, and the next `get` reran the launcher).

## Not built here

`pid:` owners (§2.3; today they read as unknown, so they never end); the port move with `WARN` when a foreign process took a shed lease's port (E3); template-build arbitration (L5, in its store). After a restart the admission queue holds the waiting quiet calls urgent first, then by their journaled `Opened`; grants, holds' lapses and their disturbed counts are journaled with their calls. L8 built the client API's `need`, `--for` and an owner's ancestors' rights (in the daemon, through the owner source), and `ls`, `why` and `logs`, which read state and need no reducer input (`docs/cli.md`).

## Added by L8

- `ClientNeed`: a client's need is lowered like a need step's (`Lower` and `Lowered` carry `Added` and the client's `Req`) on the lease's client queue, so a launcher waiting on its own `need` is not queued behind itself. Its child is `<lease>.<name>`, held by the lease. The client's `release`, and the lease's delete, delete the child when nothing else holds it: an explicit removal, like `rm`, the one other edge into `Deleting` beside I5's two reads.
- `Busy`: band ports a foreign process listens on; a claim skips them. Not journaled.
- `FrozenPlan.Env` (the recipe's env, for an exec's command) and `FrozenPlan.Login` (the caller's login variables at get, right after `PATH` in every step's environment).
- A failed listener check of a `Ready` lease marks its launchers down, so the next use reruns them (hook first when they do not converge).
- A call rebuilt from its mark takes up its owner and exec when its CLI re-attaches.
